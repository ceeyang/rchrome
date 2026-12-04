# rchrome

一条命令，让本机的 Claude Code 直接操控远程主机上的 Chrome（或 Safari）。

**English TL;DR** — Drive a Chrome running on another machine from your local Claude Code with two commands: `rchrome serve` on the remote box, `rchrome connect <addr>` locally. No accounts, no public IP, no port forwarding, no root. Chrome's DevTools Protocol over [tailcat](https://github.com/tailscale/tailcat) (Tailscale's open-source data plane: WireGuard + NAT traversal + relay fallback) embedded in a single Go binary. Safari via Apple's `safaridriver --mcp`; a remote Mac's Xcode (build, simulators, device interaction) via Xcode's own `xcrun mcpbridge`; Android phones plugged into the remote box via adb. Design in [SPEC.md](SPEC.md).

## 安装（一行，不需要 Git / Go / 编译）

```bash
# macOS / Linux
curl -fsSL https://raw.githubusercontent.com/ceeyang/rchrome/main/scripts/install.sh | sh
```

```powershell
# Windows PowerShell
irm https://raw.githubusercontent.com/ceeyang/rchrome/main/scripts/install.ps1 | iex
```

远程主机想一行到底（装完直接开始服务）：

```bash
curl -fsSL https://raw.githubusercontent.com/ceeyang/rchrome/main/scripts/install.sh | sh -s -- serve
```
```powershell
$env:RCHROME_RUN='serve'; irm https://raw.githubusercontent.com/ceeyang/rchrome/main/scripts/install.ps1 | iex
```

带 `serve` 的写法装完立刻启动：Chrome、插着的手机（机器上有 adb 时）一起放进隧道，不用再加参数。脚本从 GitHub Releases 下载对应平台的单文件二进制，sha256 校验后放进 PATH。本机侧另需 Node.js 20+（官方 chrome-devtools-mcp 通过 npx 运行），远程主机不需要。

## 用法

远程主机（Windows / macOS / Linux）：

```
$ rchrome serve
🐈 已接管正在运行的 Chrome/158（已登录的现有 Chrome，profile …）   中继 Tokyo
   注意：隧道对端能以你当前登录的身份操作这个浏览器
🐈 地址（持久，重启不变）
   tcpGFwWCCw3PY83iIXXiEknBhGp-8nonNJz…
🐈 额外端口   5037 → adb server
🐈 额外端口   15555-15559 → 手机 adbd（设备直连）

在本机运行：
   rchrome connect tcpGFwWCCw3PY83iIXXiEknBhGp-8nonNJz…
   rchrome adb tcpGFwWCCw3PY83iIXXiEknBhGp-8nonNJz…        # 手机

Ctrl+C 结束（不会关闭你的 Chrome）
```

默认接管的是远程机器上**你正在用、已登录**的那个 Chrome，需要在它里面勾一次开关（见下一节）；没勾之前 serve 照样起来，横幅会提示。想要一个干净的独立 profile 就 `rchrome serve --new`。

本机：

```
$ rchrome connect tcpGFwWCCw3PY83iIXXiEknBhGp-8nonNJz… --name win-office --label "办公室的 Windows"
✓ 已连上远程浏览器   Chrome/142.0.7444.59   Windows
✓ 已注册到 Claude Code   名称 win-office（devtools）   备注 办公室的 Windows
本机身份 nodekey:8195…e43d   （远程可用 rchrome serve --allow <此值> 只放行这台机器）

新开一个 Claude Code 会话，对它说「用 办公室的 Windows 打开 example.com 并截图」试试。
```

之后不用再碰 rchrome。每次新开 Claude Code 会话，它自动拉起 `rchrome mcp`，后者自己建隧道、起官方 chrome-devtools-mcp，会话结束自动断开。远程只要 `rchrome serve` 还在跑即可。

## 默认直接操作远程已登录的 Chrome；`--new` 才新开 profile

`serve` 默认不新开 Chrome，而是接管远程机器上**正在用、已经登录**的那个：

1. 在远程 Chrome（144+）地址栏打开 `chrome://inspect/#remote-debugging`，勾选 **Allow remote debugging for this browser instance**。只需一次，Chrome 重启后仍有效；serve 已经在跑也不用重开，勾完立刻接上。
2. 远程运行 `rchrome serve`（不会动你的 Chrome，Ctrl+C 也不会关它）。Chrome 低于 144 没有这个开关，横幅会提示先升级，或改用 `--new`。
3. 本机照常 `rchrome connect`。

`rchrome serve --new` 则用独立 profile（`~/.rchrome/profile`）起一个干净的 Chrome，退出时一起关掉；`--headless`、`--no-launch`、`--keep-chrome`、`--chrome`、`--port` 都只对这种模式有意义，带了任意一个就等于 `--new`。

原理：Chrome 开了这个开关后会在 profile 目录写 `DevToolsActivePort`（端口 + 带随机令牌的 WebSocket 路径），并且对 `/json/version` 之类的发现接口回 404。rchrome 读这个文件，自己回答 `/json/version` 并把 WebSocket 握手原样转给 Chrome，所以本机的 chrome-devtools-mcp / Playwright 不用任何改动。Chrome 重启换了端口或令牌也不用重启 rchrome。Edge / Brave / Chromium 用 `--profile <user-data-dir>` 指定。

**注意**：这时隧道对端能以你当前登录的身份操作所有网站。请用 `--allow` 锁定本机身份，用完就关。

## 远程 adb：本机识别插在对方电脑上的 Android

```bash
# 远程（手机插在这台上，已开 USB 调试并授权过这台电脑；adb 已装）
rchrome serve                       # 默认就一起暴露手机（机器上装了 adb 即可）；只要手机加 --no-chrome，不要手机加 --no-adb
# 本机
rchrome adb <tc地址>                 # 常驻：手机接进本机自己的 adb server，然后在任意终端：
adb devices                          #   127.0.0.1:15555  device
adb -s 127.0.0.1:15555 shell
scrcpy -s 127.0.0.1:15555
rchrome adb <tc地址> -- shell getprop ro.product.model   # 单次
```

**设备模式（远程 serve 默认开，找不到 adb 自动跳过）怎么工作**：远程 serve 对每台 USB 手机执行一次 `adb tcpip 5555`（重启前一直有效），再 `adb forward tcp:15555 tcp:5555` 把手机自己的 adbd 经 USB 映射出来并放进隧道；本机 `rchrome adb` 查到这些端口后由**本机**的 adb server `adb connect 127.0.0.1:15555`。隧道里只有一条常驻连接，一条 adb 命令只付 1 次往返；本机和远程的 adb 版本不用一致；scrcpy 直接 `-s` 用，不需要额外通道。手机第一次会弹「允许 USB 调试」（这是本机的 adb 密钥第一次出现），勾选「总是允许」。多台手机依次用 15555、15556…，最多 5 台，热插拔每 10 秒扫一次。

注意 `adb tcpip` 会让手机的 adbd 同时监听它自己 Wi-Fi 上的 5555，手机在不可信网络时请注意；重启手机即恢复仅 USB。

**服务端模式（远程只有 `--tcp 5037`）**：把远程 adb server 搬到本机 15037，`export ADB_SERVER_SOCKET=tcp:127.0.0.1:15037` 后 adb 都走远程。一条 `adb shell` 要开 3 条连接、约 6 次隧道往返，所以慢；`rchrome adb` 会预拨 3 条空闲连接（`--prewarm`）省掉握手那一半。本机与远程 adb 版本要一致。scrcpy 还要一条数据通道：远程 `--tcp 27183`，本机 `rchrome adb --scrcpy`，按它打印的 `scrcpy --force-adb-forward …` 运行。`rchrome adb` 默认 `--mode auto`：远程暴露了手机就走设备模式，否则退回服务端模式。

要直连局域网里某台开了无线调试的 Android（远程电脑只做跳板）：远程 `rchrome serve --no-chrome --tcp 5555:192.168.1.50:5555`，本机 `rchrome forward <地址> --remote-port 5555 --local-port 5555` 后 `adb connect 127.0.0.1:5555`。

## 远程 Mac 的 Xcode 和模拟器

远程是装了 Xcode 26.3+ 的 Mac 时，`rchrome serve` 会自动把 Xcode 自带的 MCP（`xcrun mcpbridge`）放进隧道（端口 4446），本机 `rchrome connect <地址>` 连浏览器时会探测到它，顺带多注册一个 `remote-xcode`。新会话里 Claude 就能对那台 Mac 的 Xcode 下手：打开 / 新建工程、列 scheme 和运行目标、构建、运行到模拟器或真机、跑测试、渲染预览、在模拟器上点按滑动并截图、读构建日志和控制台、搜 Apple 文档（Xcode 27.1 实测 54 个工具）。

```bash
rchrome serve                                 # 远程 Mac，Xcode 保持打开
rchrome connect tc…                           # 本机：浏览器 + Xcode 一起注册
rchrome connect tc… --backend xcode           # 只要 Xcode
```

- Xcode 要在远程 Mac 上处于打开状态，mcpbridge 连的是正在运行的那个 Xcode；工程路径都是远程路径。
- 不想暴露 Xcode 加 `--no-xcode`；没装 Xcode 的 Mac 横幅会提示一行然后跳过。
- 这组工具能改工程文件、跑代码，拿到地址的人等于能操作那台 Mac 上的 Xcode，建议配 `--allow`。

## Claude 怎么认出它、怎么区分多台机器

- `--name` 是 MCP 名称，也是工具前缀：`win-office__take_screenshot`、`mac-home__navigate_page`。
- `--label` 是备注，连同远程系统和浏览器版本一起注入 MCP 握手说明。Claude 看到的是「这组工具操作的是远程主机『办公室的 Windows』（Windows, Chrome/142）上的浏览器，不是本机浏览器」，所以即使本机同时有 Claude in Chrome 扩展和本地 Playwright，它也能选对。
- 多台远程主机：各 `serve` 一次、各 `connect` 一次，用不同 `--name` 即可。`rchrome list` 查看。
- 远程 `serve` 没在跑时，工具仍在列表里；Claude 调用时会收到「远程主机的 rchrome serve 未运行」并原话转告你。

## 后端

| `connect --backend` | 本机跑的 MCP | 适用 |
|---|---|---|
| `devtools`（默认） | Google 官方 chrome-devtools-mcp | Chrome / Edge / Chromium |
| `playwright` | 微软 @playwright/mcp（`--cdp-endpoint`） | Chrome / Edge / Chromium |
| `both` | 两个都注册（`<name>` 与 `<name>-pw`） | 想两套工具集都要 |
| `safari` | 直通远程 Mac 的 `safaridriver --mcp` | 远程只有 Safari（27+） |
| `xcode` | 直通远程 Mac 的 `xcrun mcpbridge`（Xcode 26.3+ 自带 MCP） | 连浏览器时自动顺带注册，单独用时 `--backend xcode` |

Playwright 连不上真 Safari（它的 webkit 是自带内核），所以 Safari 走 Apple 自己的 MCP：

```bash
rchrome serve --safari                      # 远程 Mac；先在 Safari → 开发 里勾「允许远程自动化和外部代理」
rchrome connect tc… --backend safari        # 本机
```

## 子命令

```
rchrome serve     [--new] [--no-adb] [--no-xcode] [--tcp 5037] [--no-chrome] [--port 9222] [--headless] [--no-launch] [--keep-chrome] [--allow nodekey:…] [--safari] [--key new]
rchrome adb       [tc地址] [--mode auto|device|server] [-- adb参数]  本机 adb 识别远程手机（远程 serve 默认暴露的设备端口最快）
rchrome connect   <tc地址> [--name N] [--label 备注] [--backend devtools|playwright|both|safari|xcode] [--scope user|project|local] [--no-register]
rchrome list                                   已连接的远程主机
rchrome forward   [tc地址] [--local-port 9222]  纯端口转发，给 Playwright 脚本 connectOverCDP 用
rchrome doctor                                 检查 Chrome / Node / claude CLI / 各远程是否可达
rchrome keygen                                 打印本机身份，给远程 serve --allow 用
rchrome doctor [地址]                          检查本机环境；给地址时 ping 远程 serve 并探测 9222 / 5037 / 27183 端口是否放行
rchrome --stable-key <子命令> …               用 ~/.rchrome/client.key.json 的持久身份连（配合远程 serve --allow）
```

## 原理

```
远程 Chrome --remote-debugging-port (127.0.0.1)
    ▲
rchrome serve ── tailcat Server ══ WireGuard 隧道（打洞，失败走 DERP 中继）══ tailcat Client ── rchrome mcp
                                                                                            ├─ 127.0.0.1:9222 本地监听
                                                                                            └─ npx chrome-devtools-mcp --browserUrl http://127.0.0.1:9222
                                                                                                 ▲ stdio（握手时注入「这是远程浏览器」说明）
                                                                                            Claude Code
```

不自造浏览器协议：远程端是 Chrome 原生 CDP，本机端复用官方 MCP。rchrome 只负责把远程的调试端口安全地搬到本机的 127.0.0.1，并在 MCP 握手里告诉 Claude 这是哪台机器。

## 安全

- 地址串就是密钥，拿到的人可以完全操作远程浏览器。不要贴到公开群组。要更保险：本机 `rchrome keygen`，远程 `rchrome serve --allow nodekey:…`。本机连的时候要带全局参数 `--stable-key`（如 `rchrome --stable-key adb <地址>`）。
- 默认每个 rchrome 进程用一把随机身份：中继和 WireGuard 都按身份认人，两个进程共用一把 key 会互相抢会话（表现为一个通、另一个 12 秒超时「Connection reset」）。所以同一把 `--stable-key` 身份同时只能有一个进程在连。
- 连不上先跑 `rchrome doctor <地址>`：它会说明是远程 serve 没在跑、端口没加 `--tcp`、还是端口放行了但远程那个服务（如 adb server）没起。
- 调试端口只监听远程机的 127.0.0.1，不暴露到局域网；只有隧道对端能到达。
- `serve` 默认接管你正在用的 Chrome，隧道对端能以你当前登录的身份操作所有网站；`--new` 启动的 Chrome 使用独立 profile（`~/.rchrome/profile`），不碰日常 Chrome 的登录态，但你在这个 profile 里登录的网站，隧道对端同样能操作。
- 打洞失败时走 Tailscale 公共 DERP 中继，端到端 WireGuard 加密，中继只见密文。
- 不用时 Ctrl+C 结束 `serve`。

## 状态

v0.1 已实现并在 macOS 上实测：serve → connect → Claude Code 里 navigate + screenshot 全链路通过。Windows / Linux 二进制由 CI 交叉编译，欢迎反馈。设计文档 [SPEC.md](SPEC.md)。

## License

MIT
