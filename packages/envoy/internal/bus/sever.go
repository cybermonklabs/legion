package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"weak"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
)

var errSevered = errors.New("bus: the connection was severed")

type dialError struct{ error }

func (e dialError) Unwrap() error { return e.error }

var errOlderServer = fmt.Errorf("bus: a fast batch can still write on this connection, and the server is before 2.14 or gives no version in its first line: %w", ErrServerTakesNoBatch)

type severableDialer struct {
	*natsconn.ClientDialer
	dial     func(ctx context.Context, network, address string) (net.Conn, error)
	severing context.Context
	cancel   context.CancelFunc

	mu        sync.Mutex
	open      []weak.Pointer[severableConn]
	severed   bool
	marks     uint64
	unwritten int
	marking   bool
	batches   int
}

func newSeverableDialer(dial func(ctx context.Context, network, address string) (net.Conn, error)) *severableDialer {
	severing, cancel := context.WithCancel(context.Background())
	d := &severableDialer{dial: dial, severing: severing, cancel: cancel}
	d.ClientDialer = natsconn.NewClientDialer(d.connect)
	return d
}

type socketSlot struct{}

func recordSocket(ctx context.Context, conn net.Conn) {
	if slot, ok := ctx.Value(socketSlot{}).(*net.Conn); ok && *slot == nil {
		*slot = conn
	}
}

func (d *severableDialer) connect(_ context.Context, network, address string) (net.Conn, error) {
	var socket net.Conn
	conn, err := d.dial(context.WithValue(d.severing, socketSlot{}, &socket), network, address)
	if err != nil {
		return nil, dialError{err}
	}
	if socket == nil {
		socket = conn
	}
	kept := &severableConn{Conn: conn, socket: socket, dialer: d}
	d.mu.Lock()
	defer d.mu.Unlock()
	kept.marked = d.marking
	if d.severed {
		reset(socket)
		return nil, dialError{errSevered}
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

func (d *severableDialer) holdForBatch() (release func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.batches++
	return sync.OnceFunc(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.batches--
	})
}

func (d *severableDialer) admits(server *serverINFO) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.batches > 0 && (server == nil || !takesFastBatch(server.Version)) {
		return errOlderServer
	}
	return nil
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
	dialer *severableDialer

	// first is read only by Read, which nats.go calls from one goroutine at a time; info is
	// written once, from first, and read by a HubGate.
	first firstLine
	info  atomic.Pointer[serverINFO]

	mu          sync.Mutex
	writeFailed bool
	marked      bool
	connected   bool
}

// Read gives nats.go what the socket holds. Where a fast batch can still write on the connection
// (holdForBatch), it answers an error in place of the first line of a server before 2.14, and of a
// server whose version that line does not give, since it sends TLS before its INFO or is reached by
// WebSocket. nats.go then counts a failed connect and lets its lock go: a publish of the batch that
// waits for that lock finds no connection, where an older server would store its message as a plain
// one, past the ones the batch lost. The batch ends with the connection it lost, so a later attempt
// takes either server.
func (c *severableConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if !c.first.done && n > 0 {
		info := c.first.add(b[:n])
		if c.first.done {
			if refused := c.dialer.admits(info); refused != nil {
				return 0, refused
			}
		}
		if info != nil {
			c.info.Store(info)
		}
	}
	return n, err
}

// SetDeadline passes t on. nats.go sets a deadline for the connect's handshake and clears it, with
// a zero t, as the handshake ends (processConnectInit): from that clear the socket is connected.
func (c *severableConn) SetDeadline(t time.Time) error {
	if t.IsZero() {
		c.mu.Lock()
		c.connected = true
		c.mu.Unlock()
	}
	return c.Conn.SetDeadline(t)
}

// handshakeOps begin the writes of a plaintext connect's handshake a server's close can refuse
// before nats.go reads its -ERR: the CONNECT and the PING after it (sendConnect). A PONG to a
// server's PING before its own PONG is not one: nats.go reads past a refused PONG itself
// (readConnectReply), and a PONG reported written would let a PONG the server sent before its
// close finish the connect on a closed socket.
var handshakeOps = [][]byte{[]byte("CONNECT "), []byte("PING\r\n")}

// Write passes b on. A CONNECT or PING of a plaintext connect's handshake (handshakeOps) that the peer's
// close refused (EPIPE or ECONNRESET) is reported written: a server that ends the handshake sends
// why first, as nats-server at its own connection limit sends -ERR 'maximum connections exceeded'
// and closes before it reads the CONNECT, and nats.go writes CONNECT and PING apart (sendConnect),
// so the close can refuse the PING. nats.go then reads on and returns the server's -ERR, or the
// read's own error once nothing is left to read, rather than the broken pipe. Every other failed
// write, a TLS record's among them, and every failed write once the socket is connected, is
// returned as it failed.
func (c *severableConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if err == nil {
		return n, nil
	}
	c.mu.Lock()
	c.writeFailed = true
	connected := c.connected
	c.mu.Unlock()
	refusedByClose := errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
	if !connected && refusedByClose && slices.ContainsFunc(handshakeOps, func(op []byte) bool { return bytes.HasPrefix(b, op) }) {
		return len(b), nil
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
	afterSeverReset()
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
