package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ceeyang/rchrome/internal/config"
	"github.com/ceeyang/rchrome/internal/tunnel"
)

// Two ways to reach a phone plugged into the remote machine:
//
//   - server mode: forward the remote adb server (5037) to a local port and point
//     the local adb client at it. Every adb command opens three connections to the
//     server and each costs two tunnel round trips (TCP handshake + request), so
//     one `adb shell` is ~6 RTT. --prewarm pre-dials connections to save the
//     handshake half.
//   - device mode (remote `serve --adb`): the remote puts each USB phone's adbd
//     into tcpip mode and `adb forward`s it to 15555+i; the local machine runs its
//     own adb server and `adb connect`s through the tunnel. One persistent
//     connection, ~1 RTT per command, no adb version matching, plain scrcpy.
const (
	adbServerPort  = 5037
	adbLocalPort   = 15037
	adbDevPortBase = 15555
	adbDevPortMax  = 5
)

// ---------------------------------------------------------------- adb host protocol

// adbHostQuery sends one host service request on a fresh connection to an adb
// server and returns the length-prefixed payload.
func adbHostQuery(conn net.Conn, service string) (string, error) {
	_ = conn.SetDeadline(time.Now().Add(25 * time.Second))
	defer conn.SetDeadline(time.Time{})
	if _, err := fmt.Fprintf(conn, "%04x%s", len(service), service); err != nil {
		return "", err
	}
	status := make([]byte, 4)
	if _, err := io.ReadFull(conn, status); err != nil {
		return "", fmt.Errorf("adb server 没有应答 / no status: %w", err)
	}
	payload, perr := adbReadLenPrefixed(conn)
	if string(status) != "OKAY" {
		if perr != nil {
			return "", fmt.Errorf("adb server 返回 %q", status)
		}
		return "", fmt.Errorf("adb server: %s", strings.TrimSpace(payload))
	}
	return payload, perr
}

func adbReadLenPrefixed(r io.Reader) (string, error) {
	lb := make([]byte, 4)
	if _, err := io.ReadFull(r, lb); err != nil {
		return "", err
	}
	n, err := strconv.ParseUint(string(lb), 16, 32)
	if err != nil {
		return "", fmt.Errorf("bad length prefix %q", lb)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

// adbDevice is one phone the remote `serve --adb` exposed as a tunnel port.
type adbDevice struct {
	Serial string
	Port   int
}

// parseDevicePorts picks the 1555x device forwards out of `adb forward --list`.
func parseDevicePorts(listForward string) []adbDevice {
	var out []adbDevice
	for _, line := range strings.Split(listForward, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[2] != "tcp:5555" || !strings.HasPrefix(f[1], "tcp:") {
			continue
		}
		p, err := strconv.Atoi(strings.TrimPrefix(f[1], "tcp:"))
		if err != nil || p < adbDevPortBase || p >= adbDevPortBase+adbDevPortMax {
			continue
		}
		out = append(out, adbDevice{Serial: f[0], Port: p})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}

// adbRemoteDevices asks the remote adb server (through the tunnel) which phones
// it has exposed. It doubles as the reachability check.
func adbRemoteDevices(ctx context.Context, cl *tunnel.Client, port uint16) ([]adbDevice, error) {
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, err := cl.Dial(dctx, port)
	if err != nil {
		return nil, fmt.Errorf("拨不通远程端口 %d：远程 serve 没加 --adb / --tcp %d，或 serve 没在跑（rchrome doctor <地址> 可确认）: %w", port, port, err)
	}
	defer conn.Close()
	out, err := adbHostQuery(conn, "host:list-forward")
	if err != nil {
		return nil, fmt.Errorf("远程 adb server 没响应（远程 adb start-server 了吗？）: %w", err)
	}
	return parseDevicePorts(out), nil
}

// findADB locates platform-tools' adb, trying PATH then the usual SDK spots.
func findADB(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if p, err := exec.LookPath("adb"); err == nil {
		return p, nil
	}
	bin := "adb"
	if runtime.GOOS == "windows" {
		bin = "adb.exe"
	}
	var cands []string
	for _, env := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if v := os.Getenv(env); v != "" {
			cands = append(cands, filepath.Join(v, "platform-tools", bin))
		}
	}
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		if v := os.Getenv("LOCALAPPDATA"); v != "" {
			cands = append(cands, filepath.Join(v, "Android", "Sdk", "platform-tools", bin))
		}
		cands = append(cands, `C:\platform-tools\adb.exe`, filepath.Join(home, "scrcpy", bin), filepath.Join(home, "Downloads", "platform-tools", bin))
	case "darwin":
		cands = append(cands, filepath.Join(home, "Library", "Android", "sdk", "platform-tools", bin), "/opt/homebrew/bin/adb", "/usr/local/bin/adb")
	default:
		cands = append(cands, filepath.Join(home, "Android", "Sdk", "platform-tools", bin), "/usr/bin/adb")
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("找不到 adb：装 platform-tools 并加入 PATH，或用 --adb-path 指定 / adb not found")
}

// envWithoutServerSocket keeps a stale ADB_SERVER_SOCKET from a server-mode
// session from hijacking the local adb we drive in device mode.
func envWithoutServerSocket() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "ADB_SERVER_SOCKET=") {
			env = append(env, kv)
		}
	}
	return env
}

func adbRun(ctx context.Context, adb string, env []string, timeout time.Duration, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, adb, args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// adbStateOf reads one device's state out of `adb devices` (device / offline /
// unauthorized / "" when absent).
func adbStateOf(devicesOut, serial string) string {
	for _, line := range strings.Split(devicesOut, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == serial {
			return f[1]
		}
	}
	return ""
}

// ---------------------------------------------------------------- serve --adb (remote side)

// adbExposer runs on the remote machine: it keeps every USB phone's adbd in
// tcpip mode and forwarded to a 1555x port, so the local side can adb connect.
type adbExposer struct {
	adb   string
	logf  tunnel.Logf
	print func(format string, a ...any) // nil in --json mode
	known map[string]int
}

func (e *adbExposer) run(ctx context.Context) {
	e.known = map[string]int{}
	if out, err := e.cmd(ctx, "start-server"); err != nil {
		e.logf("adb: start-server: %v %s", err, out)
	}
	for {
		e.sync(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (e *adbExposer) cmd(ctx context.Context, args ...string) (string, error) {
	return adbRun(ctx, e.adb, os.Environ(), 40*time.Second, args...)
}

func (e *adbExposer) sync(ctx context.Context) {
	out, err := e.cmd(ctx, "devices")
	if err != nil {
		e.logf("adb: devices failed: %v %s", err, out)
		return
	}
	usb := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] == "device" && !strings.Contains(f[0], ":") {
			usb[f[0]] = true
		}
	}
	fl, _ := e.cmd(ctx, "forward", "--list")
	have := map[string]int{}
	used := map[int]bool{}
	for _, d := range parseDevicePorts(fl) {
		have[d.Serial] = d.Port
		used[d.Port] = true
	}
	for serial := range usb {
		if p, ok := have[serial]; ok {
			if e.known[serial] != p {
				e.known[serial] = p
				e.announce(serial, p)
			}
			continue
		}
		port := 0
		for p := adbDevPortBase; p < adbDevPortBase+adbDevPortMax; p++ {
			if !used[p] {
				port = p
				break
			}
		}
		if port == 0 {
			e.logf("adb: more than %d phones, %s not exposed", adbDevPortMax, serial)
			continue
		}
		if err := e.expose(ctx, serial, port); err != nil {
			e.logf("adb: expose %s failed: %v", serial, err)
			if e.print != nil {
				e.print("🐈 手机 %s 暴露失败：%v\n", serial, err)
			}
			continue
		}
		used[port] = true
		e.known[serial] = port
		e.announce(serial, port)
	}
	for serial := range e.known {
		if !usb[serial] {
			delete(e.known, serial)
			if e.print != nil {
				e.print("🐈 手机 %s 已拔出\n", serial)
			}
		}
	}
}

// expose switches one phone to tcpip (once; it survives until reboot) and
// forwards a tunnel port to its adbd listener over USB.
func (e *adbExposer) expose(ctx context.Context, serial string, port int) error {
	if out, _ := e.cmd(ctx, "-s", serial, "shell", "getprop", "service.adb.tcp.port"); strings.TrimSpace(out) != "5555" {
		if out, err := e.cmd(ctx, "-s", serial, "tcpip", "5555"); err != nil {
			return fmt.Errorf("adb tcpip: %v %s", err, out)
		}
		// adbd restarts: the USB transport drops and comes back within a few seconds
		time.Sleep(2 * time.Second)
		_, _ = e.cmd(ctx, "-s", serial, "wait-for-device")
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		out, err := e.cmd(ctx, "-s", serial, "forward", fmt.Sprintf("tcp:%d", port), "tcp:5555")
		if err == nil {
			return nil
		}
		lastErr = fmt.Errorf("adb forward: %v %s", err, out)
		select {
		case <-ctx.Done():
			return lastErr
		case <-time.After(2 * time.Second):
		}
	}
	return lastErr
}

func (e *adbExposer) announce(serial string, port int) {
	e.logf("adb: %s exposed on tunnel port %d", serial, port)
	if e.print != nil {
		e.print("🐈 手机 %s → 设备端口 %d（本机 rchrome adb <地址> 会自动 adb connect；手机第一次会弹「允许 USB 调试」，勾选总是允许）\n", serial, port)
	}
}

// ---------------------------------------------------------------- rchrome adb (local side)

func runADB(args []string, verbose bool) (int, error) {
	fs := flag.NewFlagSet("adb", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "用法: rchrome adb [tc地址] [flags] [-- adb参数...]\n让本机 adb 看到插在远程机器上的 Android。\n  远程 serve --adb（推荐）：本机用自己的 adb server 直连手机，每条命令只过一次隧道往返，不用对齐 adb 版本，scrcpy 直接 -s 用。\n  远程只有 --tcp 5037：退回服务端模式，把远程 adb server 搬到本机 15037，要设置 ADB_SERVER_SOCKET。\n不带 adb 参数时常驻前台；带 -- devices 之类参数时执行一次后退出。\n\n")
		fs.PrintDefaults()
	}
	localPort := fs.Int("local-port", adbLocalPort, "服务端模式的本机监听端口（别用 5037，会跟本机 adb server 冲突）")
	remotePort := fs.Int("remote-port", adbServerPort, "远程 adb server 端口")
	mode := fs.String("mode", "auto", "auto | device | server。device 需要远程 serve --adb；server 是把远程 adb server 搬过来的旧方式；auto 看远程有没有暴露手机")
	scrcpy := fs.Bool("scrcpy", false, "服务端模式：同时转发 scrcpy 数据通道（本机 37183 → 远程 27183，远程 serve 需带 --tcp 27183）。设备模式不需要，直接 scrcpy -s 127.0.0.1:15555")
	prewarm := fs.Int("prewarm", 3, "服务端模式预拨的空闲隧道连接数，省掉每条 adb 命令的隧道握手往返；0 关闭")
	adbPath := fs.String("adb-path", "", "本机 adb 路径（默认 PATH 或常见 SDK 目录）")
	fs.BoolVar(&verbose, "verbose", verbose, "隧道日志输出到 stderr")
	var adbArgs []string
	for i, a := range args {
		if a == "--" {
			adbArgs = args[i+1:]
			args = args[:i]
			break
		}
	}
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return codeGeneric, err
	}
	if *mode != "auto" && *mode != "device" && *mode != "server" {
		return codeGeneric, fmt.Errorf("--mode %q 应为 auto | device | server", *mode)
	}
	addr := ""
	if len(pos) > 0 {
		addr = strings.TrimSpace(pos[0])
	} else if saved, err := config.LoadConnect(); err == nil {
		addr = saved.Addr
	}
	if addr == "" {
		return codeGeneric, config.ErrNoConnect
	}
	logf, _, closeLog := newLogger(verbose, logPath("adb"))
	defer closeLog()
	ctx, cancel := signalContext()
	defer cancel()
	cl, err := tunnel.NewClient(addr, clientKeyPath(), logf)
	if err != nil {
		return codeTunnel, err
	}
	defer cl.Close()

	devs, err := adbRemoteDevices(ctx, cl, uint16(*remotePort))
	if err != nil {
		return codeTunnel, err
	}
	if *mode == "device" && len(devs) == 0 {
		return codeGeneric, errors.New("远程没有暴露任何手机：远程 serve 要带 --adb，且手机已插上并授权了远程电脑的 USB 调试")
	}
	if *mode == "auto" && len(devs) > 0 {
		*mode = "device"
	}
	if *mode == "device" {
		return runADBDevice(ctx, cl, devs, *adbPath, adbArgs)
	}
	return runADBServer(ctx, cl, *localPort, uint16(*remotePort), *prewarm, *scrcpy, adbArgs)
}

// runADBDevice: local adb server + adb connect to each exposed phone.
func runADBDevice(ctx context.Context, cl *tunnel.Client, devs []adbDevice, adbPath string, adbArgs []string) (int, error) {
	adb, err := findADB(adbPath)
	if err != nil {
		return codeGeneric, err
	}
	env := envWithoutServerSocket()
	if os.Getenv("ADB_SERVER_SOCKET") != "" {
		fmt.Printf("提示：当前 shell 里有 ADB_SERVER_SOCKET，设备模式用的是本机默认 adb server，记得 unset ADB_SERVER_SOCKET\n")
	}
	type target struct {
		adbDevice
		Local string
	}
	var targets []target
	for _, d := range devs {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", d.Port))
		if err != nil {
			if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
				return codeGeneric, err
			}
		}
		defer ln.Close()
		cl.Prewarm(ctx, uint16(d.Port), 1)
		go cl.Forward(ctx, ln, uint16(d.Port), nil)
		local := ln.Addr().String()
		out, _ := adbRun(ctx, adb, env, 60*time.Second, "connect", local)
		fmt.Printf("✓ %s → %s   %s\n", d.Serial, local, out)
		targets = append(targets, target{d, local})
	}
	defer func() {
		for _, t := range targets {
			_, _ = adbRun(context.Background(), adb, env, 10*time.Second, "disconnect", t.Local)
		}
	}()
	// wait for authorization: the phone sees the local machine's adb key for the first time
	warned := false
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		out, _ := adbRun(ctx, adb, env, 15*time.Second, "devices")
		pending := false
		for _, t := range targets {
			switch adbStateOf(out, t.Local) {
			case "device":
			case "unauthorized":
				pending = true
				if !warned {
					fmt.Printf("… 手机 %s 正在等你点「允许 USB 调试」（勾选「总是允许」下次就不用点）\n", t.Serial)
					warned = true
				}
			default:
				pending = true
			}
		}
		if !pending {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	out, _ := adbRun(ctx, adb, env, 15*time.Second, "devices", "-l")
	fmt.Printf("\n%s\n\n", out)

	if len(adbArgs) > 0 {
		args := adbArgs
		if len(targets) == 1 {
			args = append([]string{"-s", targets[0].Local}, adbArgs...)
		}
		cmd := exec.CommandContext(ctx, adb, args...)
		cmd.Env = env
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				return ee.ExitCode(), nil
			}
			return codeGeneric, err
		}
		return codeOK, nil
	}
	first := targets[0].Local
	fmt.Printf("✓ 设备模式：手机已接到本机自己的 adb server，直接用，不要设置 ADB_SERVER_SOCKET\n   adb devices\n   adb -s %s shell\n   scrcpy -s %s\n", first, first)
	if len(targets) > 1 {
		fmt.Printf("   （多台手机时 -s 选 127.0.0.1:端口）\n")
	}
	fmt.Printf("\nCtrl+C 结束（会 adb disconnect）\n")
	<-ctx.Done()
	fmt.Println()
	return codeOK, nil
}

// runADBServer: the original mode, remote adb server mapped to a local port.
func runADBServer(ctx context.Context, cl *tunnel.Client, localPort int, remotePort uint16, prewarm int, scrcpy bool, adbArgs []string) (int, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", localPort))
	if err != nil {
		return codeGeneric, fmt.Errorf("本机端口 %d 被占用 / local port busy: %w", localPort, err)
	}
	defer ln.Close()
	cl.Prewarm(ctx, remotePort, prewarm)
	go cl.Forward(ctx, ln, remotePort, nil)
	sock := fmt.Sprintf("tcp:127.0.0.1:%d", localPort)
	const scrcpyRemote, scrcpyLocal = 27183, 37183
	if scrcpy {
		ln2, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", scrcpyLocal))
		if err != nil {
			return codeGeneric, fmt.Errorf("本机端口 %d 被占用 / local port busy: %w", scrcpyLocal, err)
		}
		defer ln2.Close()
		go cl.Forward(ctx, ln2, scrcpyRemote, nil)
	}
	if len(adbArgs) > 0 {
		adb, err := findADB("")
		if err != nil {
			return codeGeneric, err
		}
		cmd := exec.CommandContext(ctx, adb, append([]string{"-H", "127.0.0.1", "-P", strconv.Itoa(localPort)}, adbArgs...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				return ee.ExitCode(), nil
			}
			return codeGeneric, err
		}
		return codeOK, nil
	}
	fmt.Printf("✓ 服务端模式：远程 adb server 已映射到本机 %s（预拨 %d 条连接）\n\n在要用 adb 的终端里执行（之后 adb 都会走远程设备）：\n   export ADB_SERVER_SOCKET=%s        # macOS / Linux\n   $env:ADB_SERVER_SOCKET='%s'       # Windows PowerShell\n或者单次：adb -H 127.0.0.1 -P %d devices\n", sock, prewarm, sock, sock, localPort)
	if scrcpy {
		fmt.Printf("\n✓ scrcpy 数据通道已映射：本机 %d → 远程 %d（远程 serve 必须带 --tcp %d）\n   ADB_SERVER_SOCKET=%s scrcpy --force-adb-forward --port %d --tunnel-port %d\n", scrcpyLocal, scrcpyRemote, scrcpyRemote, sock, scrcpyRemote, scrcpyLocal)
	} else {
		fmt.Printf("\nscrcpy 还需要一条数据通道：改用 rchrome adb --scrcpy，远程 serve 加 --tcp 27183\n")
	}
	fmt.Printf("\n更快：远程 serve 加 --adb 改用设备模式，每条命令只过一次隧道往返，也不用对齐 adb 版本。\n注意：服务端模式下本机与远程的 adb 版本要一致（platform-tools），否则 adb 会试图重启服务端而失败。\nCtrl+C 结束\n")
	<-ctx.Done()
	fmt.Println()
	return codeOK, nil
}
