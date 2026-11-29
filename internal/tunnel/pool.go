package tunnel

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// prewarmPool keeps up to size pre-dialed connections to one remote port so a
// local client can be served without paying the tunnel's TCP handshake round
// trip (on a relayed path that is often a second or more).
//
// It is only safe for protocols where the remote never speaks first (adb host
// protocol, adbd wire protocol, HTTP): an idle pooled conn is parked in a
// 1-byte read, so any byte or error from the remote retires it, and take()
// interrupts that read with a deadline before handing the conn out.
type prewarmPool struct {
	dial func(ctx context.Context) (net.Conn, error)
	size int
	logf Logf

	mu       sync.Mutex
	idle     []*pooledConn
	disabled bool
	wake     chan struct{}
}

type pooledConn struct {
	net.Conn
	claimed atomic.Bool
	done    chan struct{} // closed when the watcher goroutine exits
}

func newPrewarmPool(ctx context.Context, dial func(context.Context) (net.Conn, error), size int, logf Logf) *prewarmPool {
	p := &prewarmPool{dial: dial, size: size, logf: logf, wake: make(chan struct{}, 1)}
	go p.fill(ctx)
	return p
}

func (p *prewarmPool) kick() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *prewarmPool) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.idle)
}

// fill tops the pool up, backing off when the remote is unreachable.
func (p *prewarmPool) fill(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		p.mu.Lock()
		full := p.disabled || len(p.idle) >= p.size
		p.mu.Unlock()
		if full {
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			}
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		c, err := p.dial(dctx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			p.logf("prewarm: dial failed: %v (retry in %s)", err, backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		pc := &pooledConn{Conn: c, done: make(chan struct{})}
		p.mu.Lock()
		p.idle = append(p.idle, pc)
		p.mu.Unlock()
		go p.watch(pc)
	}
	p.mu.Lock()
	idle := p.idle
	p.idle = nil
	p.mu.Unlock()
	for _, pc := range idle {
		_ = pc.Conn.Close()
	}
}

// watch parks an idle conn in a read; if the remote hangs up (or talks) while
// idle the conn is retired, unless take() claimed it first.
func (p *prewarmPool) watch(pc *pooledConn) {
	defer close(pc.done)
	var b [1]byte
	n, err := pc.Conn.Read(b[:])
	if pc.claimed.Load() {
		return
	}
	p.mu.Lock()
	for i, x := range p.idle {
		if x == pc {
			p.idle = append(p.idle[:i], p.idle[i+1:]...)
			break
		}
	}
	p.mu.Unlock()
	_ = pc.Conn.Close()
	if err == nil && n > 0 {
		p.logf("prewarm: idle conn received unexpected data, dropped")
	}
	p.kick()
}

// take returns a pre-dialed conn or nil when none is ready.
func (p *prewarmPool) take() net.Conn {
	p.mu.Lock()
	if p.disabled || len(p.idle) == 0 {
		p.mu.Unlock()
		return nil
	}
	pc := p.idle[0]
	p.idle = p.idle[1:]
	p.mu.Unlock()
	pc.claimed.Store(true)
	if err := pc.Conn.SetReadDeadline(time.Now()); err != nil {
		// cannot interrupt the watcher safely: give up on pooling entirely
		p.logf("prewarm: conn does not support deadlines (%v), pool disabled", err)
		p.mu.Lock()
		p.disabled = true
		idle := p.idle
		p.idle = nil
		p.mu.Unlock()
		for _, x := range idle {
			_ = x.Conn.Close()
		}
		_ = pc.Conn.Close()
		return nil
	}
	<-pc.done
	_ = pc.Conn.SetReadDeadline(time.Time{})
	p.kick()
	return pc.Conn
}
