// Package tunnelconn holds the connection pieces of a CONNECT proxy that the secrets broker's
// airlock (internal/cipher/proxy) and the merge bot's fault proxy (cmd/merge-bot-fault-proxy)
// share: the listener that hands a hijacked connection to an inner http.Server, and the idle
// limit on a connection that carries a tunnel.
package tunnelconn

import (
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// Listener is how a connection the outer server hijacked reaches the inner one: a listener with
// no socket of its own, whose Accept answers whatever Hand gives it. The inner http.Server is an
// ordinary server on it, so every request on an opened tunnel is parsed, bounded and answered by
// net/http rather than by anything written here.
type Listener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

// NewListener answers a Listener that has handed no connection and is open.
func NewListener() *Listener {
	return &Listener{ch: make(chan net.Conn), closed: make(chan struct{})}
}

// Accept answers the next connection that Hand gives, or net.ErrClosed once the listener is
// closed.
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// Close ends the inner server's Accept loop. It is idempotent: the drain closes it, and a
// hand-over racing that close reads the same channel and closes its own connection instead.
func (l *Listener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// Addr is what the inner server logs and nothing else reads: these connections are hijacked
// from the outer listener and this one owns no address.
func (l *Listener) Addr() net.Addr { return &net.TCPAddr{} }

// Hand gives c to the inner server, and answers false when the drain has closed the listener,
// in which case the caller owns c and closes it.
func (l *Listener) Hand(c net.Conn) bool {
	select {
	case l.ch <- c:
		return true
	case <-l.closed:
		return false
	}
}

// Idle answers c closed once no byte has crossed it in either direction for idle, on cl; an
// idle of zero or less answers c unchanged. The answer has no CloseWrite: a caller that passes a
// half-close on calls it on c.
//
// A read takes the last byte's time as it returns, the first moment its bytes are known. A write
// takes it as it starts, before it hands its bytes on: they can reach the far end, and the far
// end can act on them, before the write returns, so a time taken at that return can come after a
// moment the far end has already reached. An upgrade's 101 is such a write: a time taken at its
// return would start a quiet joined connection's window after the far end had already read the
// 101. A write that never returns, to a far end that reads nothing, is still bounded by the time
// it started at.
//
// The last byte's time is an atomic store per read and per write, taken from cl - on the real
// clock no syscall and no lock, and no deadline reset - read by one timer on cl that re-arms
// itself for what is left of the window. So a connection moving bytes costs two atomic stores
// per buffer and at most two timer wakeups per idle window.
func Idle(c net.Conn, idle time.Duration, cl clock.Clock) net.Conn {
	if idle <= 0 {
		return c
	}
	ic := &idleConn{Conn: c, idle: idle, clock: cl}
	ic.last.Store(cl.Now().UnixNano())
	ic.mu.Lock()
	ic.timer = cl.AfterFunc(idle, ic.check)
	ic.mu.Unlock()
	return ic
}

type idleConn struct {
	net.Conn
	idle  time.Duration
	clock clock.Clock
	last  atomic.Int64 // the last byte's time, UnixNano

	// The timer and the closed flag are the one piece of shared state the timer's own
	// goroutine and the connection's touch. The lock is held over the timer's first arming
	// too, so the goroutine that fires it cannot read the field before it is written.
	mu     sync.Mutex
	timer  clock.Timer
	closed bool
}

// check ends the connection when the window has run out, and otherwise waits out what is left of
// it. Reading the clock rather than resetting the timer on every byte is what keeps the cost of
// a busy connection to an atomic store.
func (c *idleConn) check() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if since := c.clock.Now().Sub(time.Unix(0, c.last.Load())); since < c.idle {
		c.timer.Reset(c.idle - since)
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.Close()
}

func (c *idleConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.last.Store(c.clock.Now().UnixNano())
	}
	return n, err
}

func (c *idleConn) Write(b []byte) (int, error) {
	if len(b) > 0 {
		c.last.Store(c.clock.Now().UnixNano())
	}
	return c.Conn.Write(b)
}

func (c *idleConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.timer.Stop()
	c.mu.Unlock()
	return c.Conn.Close()
}
