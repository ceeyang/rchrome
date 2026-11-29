package tunnel

import (
	"context"
	"net"
	"os"
	"testing"
	"time"
)

// TestLoopbackPrewarm runs a real tunnel (server and client both on this
// machine, relayed through DERP) to prove that a pre-dialed tailcat conn can be
// interrupted out of its watcher read and handed over fully usable, with no
// extra round trip at hand-over time. Opt in with RCHROME_LOOPBACK=1 (needs
// internet; takes ~10-20 s).
func TestLoopbackPrewarm(t *testing.T) {
	if os.Getenv("RCHROME_LOOPBACK") == "" {
		t.Skip("set RCHROME_LOOPBACK=1 to run the relayed loopback test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	echoAddr, _, stop := echoServer(t)
	defer stop()
	const port = 7777
	srv, err := StartServer(ctx, ServerOptions{
		Ephemeral: true,
		Handlers: map[uint16]func(net.Conn, string){
			port: func(c net.Conn, peer string) {
				up, err := net.Dial("tcp", echoAddr)
				if err != nil {
					_ = c.Close()
					return
				}
				Pipe(c, up)
			},
		},
		Logf: testLogf(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	cl, err := NewClient(srv.Addr, "", testLogf(t))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()

	// reference: one plain dial = tunnel setup + one relayed TCP handshake
	t0 := time.Now()
	ref, err := cl.Dial(ctx, port)
	if err != nil {
		t.Fatalf("plain dial: %v", err)
	}
	plain := time.Since(t0)
	_ = ref.Close()
	t0 = time.Now()
	ref2, err := cl.Dial(ctx, port)
	if err != nil {
		t.Fatalf("second plain dial: %v", err)
	}
	warmDial := time.Since(t0)
	_ = ref2.Close()
	t.Logf("plain dial (cold) %s, plain dial (session up) %s", plain, warmDial)

	cl.Prewarm(ctx, port, 2)
	cl.mu.Lock()
	pool := cl.pools[port]
	cl.mu.Unlock()
	deadline := time.Now().Add(30 * time.Second)
	for pool.count() < 2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if pool.count() < 2 {
		t.Fatalf("pool never filled: %d", pool.count())
	}
	t0 = time.Now()
	c, err := cl.dialForward(ctx, port)
	handover := time.Since(t0)
	if err != nil {
		t.Fatal(err)
	}
	if handover > 500*time.Millisecond {
		t.Fatalf("hand-over of a pooled conn took %s: watcher interrupt is not working", handover)
	}
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
	if _, err := c.Read(buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo over pooled conn: %q %v", buf, err)
	}
	rt := time.Since(t0)
	_ = c.Close()
	t.Logf("pooled hand-over %s, hand-over+echo round trip %s (vs plain dial %s + a round trip)", handover, rt, warmDial)
}
