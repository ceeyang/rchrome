package tunnel

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func testLogf(t *testing.T) Logf { return func(f string, a ...any) { t.Logf(f, a...) } }

// echoServer accepts connections, never speaks first, echoes what it gets.
func echoServer(t *testing.T) (addr string, accepted *atomic.Int32, stop func()) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			go func() {
				buf := make([]byte, 1024)
				for {
					k, err := c.Read(buf)
					if err != nil {
						_ = c.Close()
						return
					}
					_, _ = c.Write(buf[:k])
				}
			}()
		}
	}()
	return ln.Addr().String(), &n, func() { _ = ln.Close() }
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestPrewarmPoolHandsOutLiveConn(t *testing.T) {
	addr, accepted, stop := echoServer(t)
	defer stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dial := func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", addr) }
	p := newPrewarmPool(ctx, dial, 2, testLogf(t))
	waitFor(t, func() bool { return p.count() == 2 }, "pool to fill")
	if accepted.Load() != 2 {
		t.Fatalf("server accepted %d, want 2 pre-dials", accepted.Load())
	}
	c := p.take()
	if c == nil {
		t.Fatal("take returned nil with a full pool")
	}
	// the conn must be fully usable: no watcher left reading, no deadline left set
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Read(buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo through pooled conn: %q %v", buf, err)
	}
	_ = c.Close()
	waitFor(t, func() bool { return p.count() == 2 }, "pool to refill after take")
}

func TestPrewarmPoolRetiresDeadConn(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srvConns := make(chan net.Conn, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			srvConns <- c
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dial := func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
	}
	p := newPrewarmPool(ctx, dial, 1, testLogf(t))
	first := <-srvConns
	waitFor(t, func() bool { return p.count() == 1 }, "pool to fill")
	// remote hangs up while the conn is idle: the watcher must retire it and refill
	_ = first.Close()
	second := <-srvConns
	waitFor(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.idle) == 1 && p.idle[0].Conn.LocalAddr().String() == second.RemoteAddr().String()
	}, "dead conn retired and replaced")
	c := p.take()
	if c == nil || c.LocalAddr().String() != second.RemoteAddr().String() {
		t.Fatalf("take returned %v, want the replacement conn", c)
	}
	_ = c.Close()
}

func TestPrewarmPoolEmptyReturnsNil(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dial := func(ctx context.Context) (net.Conn, error) {
		return nil, context.DeadlineExceeded
	}
	p := newPrewarmPool(ctx, dial, 1, testLogf(t))
	if c := p.take(); c != nil {
		t.Fatal("take on an unfillable pool must return nil")
	}
}
