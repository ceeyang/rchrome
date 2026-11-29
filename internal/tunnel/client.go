package tunnel

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

// Client dials ports on a remote rchrome serve. When the remote serve restarts,
// the WireGuard session underneath goes stale; after two consecutive dial
// failures the client rebuilds itself so long-running forwards recover on
// their own.
type Client struct {
	mu       sync.Mutex
	cl       *tailcat.Client
	addr     tailcat.Addr
	key      key.NodePrivate
	logf     Logf
	failures int
}

// NewClient prepares a client for addr. keyPath, if non-empty, loads or creates
// a persistent identity so the server can allow-list this machine. Nothing
// touches the network until the first Dial.
func NewClient(addr string, keyPath string, logf Logf) (*Client, error) {
	if _, err := tailcat.ParseAddr(tailcat.Addr(addr)); err != nil {
		return nil, fmt.Errorf("地址不合法，请完整复制 tc… 开头的那一串 / invalid address: %w", err)
	}
	c := &Client{addr: tailcat.Addr(addr), logf: logf}
	if c.logf == nil {
		c.logf = func(string, ...any) {}
	}
	if keyPath != "" {
		if k, err := LoadOrCreateClientKey(keyPath); err == nil {
			c.key = k
		}
	}
	c.cl = c.newInner()
	return c, nil
}

func (c *Client) newInner() *tailcat.Client {
	cl := tailcat.NewClient(c.addr)
	cl.Logf = func(f string, a ...any) { c.logf(f, a...) }
	if !c.key.IsZero() {
		cl.Key = c.key
	}
	return cl
}

func (c *Client) inner() *tailcat.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cl
}

// noteResult tracks consecutive dial failures and rebuilds the session after two.
func (c *Client) noteResult(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.failures = 0
		return
	}
	c.failures++
	if c.failures >= 2 {
		c.logf("tunnel: %d consecutive dial failures, rebuilding session (remote serve restarted?)", c.failures)
		old := c.cl
		c.cl = c.newInner()
		c.failures = 0
		go old.Close()
	}
}

// Dial opens a TCP connection to port on the remote machine.
func (c *Client) Dial(ctx context.Context, port uint16) (net.Conn, error) {
	conn, err := c.inner().DialTCPPort(ctx, port)
	c.noteResult(err)
	return conn, err
}

// PublicKey is this client's node key, for `serve --allow`.
func (c *Client) PublicKey() string { return c.inner().PublicKey().String() }

// Ping measures the relay round trip.
func (c *Client) Ping(ctx context.Context) (time.Duration, error) {
	r, err := c.inner().Ping(ctx)
	if err != nil {
		return 0, err
	}
	return r.Latency, nil
}

// Close tears the client down.
func (c *Client) Close() error { return c.inner().Close() }

// Forward accepts on ln and relays every connection to remotePort. When the
// remote dial fails, onDialError (if set) takes ownership of the local conn so
// it can answer with a readable error instead of a bare reset.
func (c *Client) Forward(ctx context.Context, ln net.Listener, remotePort uint16, onDialError func(net.Conn, error)) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			dctx, cancel := context.WithTimeout(ctx, 12*time.Second)
			remote, err := c.Dial(dctx, remotePort)
			cancel()
			if err != nil {
				if onDialError != nil {
					onDialError(conn, err)
				} else {
					_ = conn.Close()
				}
				return
			}
			Pipe(conn, remote)
		}()
	}
}
