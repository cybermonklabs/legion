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
	dial      func(ctx context.Context, network, address string) (net.Conn, error)
	severing  context.Context
	cancel    context.CancelFunc
	handshake setWait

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

func (d *severableDialer) Dial(network, address string) (net.Conn, error) {
	var socket net.Conn
	conn, err := d.dial(context.WithValue(d.severing, socketSlot{}, &socket), network, address)
	if err != nil {
		return nil, err
	}
	if socket == nil {
		socket = conn
	}
	kept := &severableConn{Conn: conn, socket: socket, handshake: d.handshake}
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
	socket    net.Conn
	handshake setWait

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

func (c *severableConn) SetDeadline(t time.Time) error {
	if !t.IsZero() && !c.handshake.end.IsZero() {
		if end := time.Now().Add(c.handshake.left()); end.Before(t) {
			t = end
		}
	}
	return c.Conn.SetDeadline(t)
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

func (c *Client) MarkUnconfirmed() (written func()) {
	current := c.severable.Load()
	if current == nil || current.dialer == nil {
		return func() {}
	}
	return current.dialer.mark()
}

func (c *Client) ConfirmMarked(timeout time.Duration) bool {
	return c.ConfirmMarkedBy(func(conn *nats.Conn) error { return conn.FlushTimeout(timeout) })
}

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

func (c *Client) CarriesUnconfirmed() bool {
	current := c.severable.Load()
	return current != nil && current.dialer != nil && current.dialer.marked()
}
