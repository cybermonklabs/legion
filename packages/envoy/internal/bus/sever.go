package bus

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/nats-io/nats.go"
)

var errSevered = errors.New("bus: the connection was severed")

type severableDialer struct {
	dial     func(ctx context.Context, network, address string) (net.Conn, error)
	severing context.Context
	cancel   context.CancelFunc

	mu        sync.Mutex
	open      []weak.Pointer[severableConn]
	severed   bool
	marks     uint64
	unwritten int
	marking   bool
}

func newSeverableDialer(dial func(ctx context.Context, network, address string) (net.Conn, error)) *severableDialer {
	severing, cancel := context.WithCancel(context.Background())
	return &severableDialer{dial: dial, severing: severing, cancel: cancel}
}

type socketSlot struct{}

// Dial dials address and keeps the socket of the net.Conn it returns, unless the connection has
// been severed, which it answers errSevered. It drops the references whose sockets are gone.
func (d *severableDialer) Dial(network, address string) (net.Conn, error) {
	var socket net.Conn
	conn, err := d.dial(context.WithValue(d.severing, socketSlot{}, &socket), network, address)
	if err != nil {
		return nil, err
	}
	if socket == nil {
		socket = conn
	}
	kept := &severableConn{Conn: conn, socket: socket}
	d.mu.Lock()
	defer d.mu.Unlock()
	kept.marked = d.marking
	if d.severed {
		reset(socket)
		return nil, errSevered
	}
	live := d.open[:0]
	for _, ref := range d.open {
		if ref.Value() != nil {
			live = append(live, ref)
		}
	}
	d.open = append(live, weak.Make(kept))
	return kept, nil
}

func (d *severableDialer) sever() {
	d.mu.Lock()
	d.severed = true
	open := d.open
	d.open = nil
	d.mu.Unlock()
	d.cancel()
	for _, ref := range open {
		if conn := ref.Value(); conn != nil {
			reset(conn.socket)
		}
	}
}

func (d *severableDialer) mark() (written func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.marks++
	d.unwritten++
	d.marking = true
	for _, ref := range d.open {
		if conn := ref.Value(); conn != nil {
			conn.setMarked(true)
		}
	}
	return sync.OnceFunc(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.unwritten--
	})
}

type markState struct {
	marks     uint64
	unwritten int
}

func (d *severableDialer) markState() markState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return markState{marks: d.marks, unwritten: d.unwritten}
}

func (d *severableDialer) confirmMarks(before markState) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if before.unwritten != 0 || d.marks != before.marks {
		return false
	}
	d.marking = false
	for _, ref := range d.open {
		if conn := ref.Value(); conn != nil {
			conn.setMarked(false)
		}
	}
	return true
}

func (d *severableDialer) marked() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.marking
}

type severableConn struct {
	net.Conn
	socket net.Conn

	// first is read only by Read, which nats.go calls from one goroutine at a time; info is
	// written once, from first, and read by a HubGate.
	first firstLine
	info  atomic.Pointer[serverINFO]

	mu          sync.Mutex
	writeFailed bool
	marked      bool
}

func (c *severableConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if !c.first.done && n > 0 {
		if info := c.first.add(b[:n]); info != nil {
			c.info.Store(info)
		}
	}
	return n, err
}

func (c *severableConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if err != nil {
		c.mu.Lock()
		c.writeFailed = true
		c.mu.Unlock()
	}
	return n, err
}

func (c *severableConn) setMarked(marked bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.marked = marked
}

func (c *severableConn) Close() error {
	c.mu.Lock()
	resetting := c.writeFailed || c.marked
	c.mu.Unlock()
	if resetting {
		reset(c.socket)
	}
	return c.Conn.Close()
}

func reset(socket net.Conn) {
	if lingering, ok := socket.(interface{ SetLinger(sec int) error }); ok {
		_ = lingering.SetLinger(0)
	}
	_ = socket.Close()
}

type severableConnection struct {
	conn   *nats.Conn
	dialer *severableDialer
}

func (c *Client) noteSeverable(nc *nats.Conn) {
	dialer, _ := nc.Opts.CustomDialer.(*severableDialer)
	c.severable.Store(&severableConnection{conn: nc, dialer: dialer})
}

// Sever ends the client's connection at once, for a caller that must know that nothing it has
// handed nats.go on that connection reaches the server any more, and cannot wait for nats.go's
// connection lock, which a write to a stalled socket holds until its write deadline (a minute,
// nats.go's FlusherTimeout), nor for the client's own lock, which a caller holds while it waits for
// nats.go's (ResendRefusedCore, Close). It reads the connection without either (severable). It
// resets every socket of the connection (severableDialer), so a write holding nats.go's lock fails
// at once and what the kernel holds unsent is discarded; it refuses the connection every later
// dial, so no reconnect of it sends anything; and then it closes it, which the reset socket lets
// nats.go do at once. A publish that was waiting for the lock then either fails or lands in a
// buffer nats.go never writes again: the reset socket's writer fails, and the close drops the
// rest. The client replaces the closed connection as after any close (onClosed), re-subscribing
// what it holds. A socket through the SOCKS5 proxy is reset too; what the proxy had already read
// from it is beyond the client's reach.
func (c *Client) Sever() {
	current := c.severable.Load()
	if current == nil {
		return
	}
	if current.dialer != nil {
		current.dialer.sever()
	}
	if reset := severResetHook.Load(); reset != nil {
		(*reset)()
	}
	markClosing(current.conn)
	current.conn.Close()
}

// MarkUnconfirmed marks the client's connection as about to carry a write whose arrival the caller
// must know of before it lets another process act, for a caller that calls it before the write and
// written once nats.go has taken the write or refused it. Until a flush confirms the write
// (ConfirmMarked), each socket of the connection -- the one it has, and each one nats.go dials to
// reconnect -- is reset rather than closed (severableConn): at Close, and when nats.go declares the
// connection stale and reconnects. So the write is either confirmed, or discarded with the socket that
// still held it in its kernel send queue, and never sent after the caller went on. A socket dialed
// to reconnect needs the mark too: a bus connection refuses a publish made while it reconnects
// (ReconnectBufSize -1), and nats.go drops what it had buffered for the old socket as it binds the
// new one, but a publish that waits for nats.go's lock while a reconnect attempt holds it is written
// on the new socket once that attempt succeeds. Marked, that socket is reset in its turn unless a
// flush confirms the write. A client with no connection marks nothing.
func (c *Client) MarkUnconfirmed() (written func()) {
	current := c.severable.Load()
	if current == nil || current.dialer == nil {
		return func() {}
	}
	return current.dialer.mark()
}

// ConfirmMarked reports whether no write marked on the client's connection (MarkUnconfirmed) can
// reach the server later: the connection is closed, which reset every marked socket, or a flush of it
// answered within timeout and cleared every mark. A flush answers on the socket its PING went out on
// and on no other, since nats.go fails every flush pending as it gives a socket up (processOpErr),
// and each marked write went out ahead of that PING on the same socket, or on an older one its mark
// reset as it closed. So a flush on a newer socket confirms nothing an older one can still send. A
// flush clears the marks, and ConfirmMarked reports true, only when every marked write had been
// taken by nats.go as it began and none was marked since (severableDialer.confirmMarks): a write
// still to be taken, or one taken behind the PING, is not confirmed. It reads the connection without
// the client's lock (severable).
func (c *Client) ConfirmMarked(timeout time.Duration) bool {
	return c.ConfirmMarkedBy(func(conn *nats.Conn) error { return conn.FlushTimeout(timeout) })
}

// ConfirmMarkedBy is ConfirmMarked with the caller's flush of the connection in place of
// FlushTimeout, under the caller's own bound: a caller whose bound runs on a clock of its own (a
// stop's, which a test moves) flushes with a context on that clock. flush must flush conn through nats.go
// and return nil only once the server has answered that flush: a nil clears every mark the flush
// confirms (severableDialer.confirmMarks), so a marked socket then closes normally rather than
// being reset, and a nil with no round trip would confirm writes that never arrived.
func (c *Client) ConfirmMarkedBy(flush func(*nats.Conn) error) bool {
	current := c.severable.Load()
	if current == nil {
		return true
	}
	var before markState
	if current.dialer != nil {
		before = current.dialer.markState()
	}
	if current.conn.IsClosed() {
		return true
	}
	if flush(current.conn) != nil {
		return false
	}
	return current.dialer == nil || current.dialer.confirmMarks(before)
}

// CarriesUnconfirmed reports whether the client's connection carries a write marked
// (MarkUnconfirmed) that no flush has confirmed (ConfirmMarked). It reads the connection without the
// client's lock (severable).
func (c *Client) CarriesUnconfirmed() bool {
	current := c.severable.Load()
	return current != nil && current.dialer != nil && current.dialer.marked()
}
