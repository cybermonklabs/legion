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

var errOlderServer = fmt.Errorf("bus: a fast batch can still write on this connection, and the server is before 2.14 or gives no version in its first line: %w", ErrServerTakesNoBatch)

type severableDialer struct {
	*natsconn.ClientDialer
	dial     func(ctx context.Context, network, address string) (net.Conn, error)
	severing context.Context
	cancel   context.CancelFunc

	mu        sync.Mutex
	open      []weak.Pointer[severableConn]
	severed   bool
	closing   bool
	marks     uint64
	unwritten int
	marking   bool
	batches   int

	tails transportTails
}

func newSeverableDialer(dial func(ctx context.Context, network, address string) (net.Conn, error)) *severableDialer {
	severing, cancel := context.WithCancel(context.Background())
	d := &severableDialer{dial: dial, severing: severing, cancel: cancel}
	d.ClientDialer = natsconn.NewClientDialer(d.connect)
	return d
}

type socketSlot struct{}

type clientDialAdmissionKey struct{}

type clientDialAdmission struct {
	mu      sync.Mutex
	closing bool
	pending []weak.Pointer[severableDialer]
	closeIt func()
	release func()
	join    func()
}

func (a *clientDialAdmission) admit(dialer *severableDialer) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closing {
		dialer.refuseDials()
		return false
	}
	pending := a.pending[:0]
	for _, ref := range a.pending {
		if ref.Value() != nil {
			pending = append(pending, ref)
		}
	}
	a.pending = append(pending, weak.Make(dialer))
	return true
}

func (a *clientDialAdmission) closed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closing
}

func (a *clientDialAdmission) within(ctx context.Context) context.Context {
	return context.WithValue(ctx, clientDialAdmissionKey{}, a)
}

func (a *clientDialAdmission) capture() (release, join func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.release != nil {
		return a.release, a.join
	}
	a.closing = true
	var releases, joins []func()
	for _, ref := range a.pending {
		if dialer := ref.Value(); dialer != nil {
			dialer.tails.stop()
			releases = append(releases, dialer.captureClose())
			joins = append(joins, dialer.tails.join)
		}
	}
	a.pending = nil
	a.release, a.join = inTurn(releases), inTurn(joins)
	return a.release, a.join
}

func inTurn(calls []func()) func() {
	return func() {
		for _, call := range calls {
			call()
		}
	}
}

func (c *Client) dialAdmissionContext(ctx context.Context) context.Context {
	return c.dialAdmission.within(ctx)
}

func recordSocket(ctx context.Context, conn net.Conn) {
	if slot, ok := ctx.Value(socketSlot{}).(*net.Conn); ok && *slot == nil {
		*slot = conn
	}
}

func (d *severableDialer) connect(_ context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	closing := d.closing
	d.mu.Unlock()
	if closing {
		return nil, errStopped
	}
	var socket net.Conn
	conn, err := d.dial(context.WithValue(d.severing, socketSlot{}, &socket), network, address)
	if err != nil {
		return nil, err
	}
	if socket == nil {
		socket = conn
	}
	kept := &severableConn{Conn: conn, socket: socket, dialer: d}
	d.mu.Lock()
	kept.marked = d.marking
	if d.closing {
		d.mu.Unlock()
		_ = socket.Close()
		return nil, errStopped
	}
	if d.severed {
		d.mu.Unlock()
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
	d.mu.Unlock()
	return kept, nil
}

// ProbeDialer dials as Dial does but keeps no socket among the connection's
// transports, so a credential probe's socket is neither released nor reset
// with the connection whose dialer it borrows.
func (d *severableDialer) ProbeDialer() nats.CustomDialer {
	return probeDialer{d}
}

type probeDialer struct{ d *severableDialer }

func (p probeDialer) Dial(network, address string) (net.Conn, error) {
	p.d.mu.Lock()
	closing := p.d.closing
	p.d.mu.Unlock()
	if closing {
		return nil, errStopped
	}
	return p.d.dial(p.d.severing, network, address)
}

// Reconnect replaces nc's socket for a credential renewal only before capture or
// severing, and keeps the replacement on nc's transport owner until it returns.
func (d *severableDialer) Reconnect(nc *nats.Conn) error {
	d.mu.Lock()
	if d.closing || d.severed {
		d.mu.Unlock()
		return errStopped
	}
	tail := d.tails.admit(context.Background())
	d.mu.Unlock()
	if tail == nil {
		return errStopped
	}
	defer tail.release()
	return nc.ForceReconnect()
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

func (d *severableDialer) refuseDials() {
	d.mu.Lock()
	d.closing = true
	d.mu.Unlock()
	d.cancel()
}

func (d *severableDialer) captureClose() func() {
	d.mu.Lock()
	d.closing = true
	connections := make([]*severableConn, 0, len(d.open))
	for _, ref := range d.open {
		if conn := ref.Value(); conn != nil {
			connections = append(connections, conn)
		}
	}
	d.mu.Unlock()
	d.cancel()
	return sync.OnceFunc(func() {
		for _, conn := range connections {
			conn.mu.Lock()
			conn.plainClose = true
			conn.mu.Unlock()
			_ = conn.socket.Close()
		}
	})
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

	first firstLine
	info  atomic.Pointer[serverINFO]

	mu          sync.Mutex
	writeFailed bool
	marked      bool
	plainClose  bool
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
	resetting := !c.plainClose && (c.writeFailed || c.marked)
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

func (c *Client) severableConn() *nats.Conn {
	if current := c.severable.Load(); current != nil {
		return current.conn
	}
	return nil
}

// CaptureClose fences replacement and redial and stops new lower-call admission
// on the current connection. Only descendants carrying an open reservation of
// that exact connection's transport owner may enter after capture. It returns
// Client.Close bound to that connection, an idempotent release of its raw
// transports without resetting them, and joinTransport, which waits for every
// admitted lower call and its descendants to return. Release is permitted only
// after the caller's original Close observer expires. Release is not a join;
// the caller must still observe the actual Close and call joinTransport.
func (c *Client) CaptureClose() (closeIt, release, joinTransport func()) {
	c.dialAdmission.mu.Lock()
	if c.dialAdmission.release != nil {
		closeIt, release, joinTransport = c.dialAdmission.closeIt, c.dialAdmission.release, c.dialAdmission.join
		c.dialAdmission.mu.Unlock()
		return closeIt, release, joinTransport
	}
	c.fenceDialsLocked()
	current := c.severable.Load()
	if current == nil {
		current = &severableConnection{}
	}
	closeIt = func() { c.closeOn(current) }
	release, joinTransport = func() {}, func() {}
	if current.dialer != nil {
		current.dialer.tails.stop()
		release, joinTransport = current.dialer.captureClose(), current.dialer.tails.join
	}
	c.dialAdmission.closeIt = closeIt
	c.dialAdmission.release = release
	c.dialAdmission.join = joinTransport
	c.dialAdmission.mu.Unlock()
	return closeIt, release, joinTransport
}

func (c *Client) fenceDialsLocked() {
	c.dialAdmission.closing = true
	for _, ref := range c.dialAdmission.pending {
		if dialer := ref.Value(); dialer != nil {
			dialer.refuseDials()
		}
	}
	c.dialAdmission.pending = nil
}

// Sever terminally closes a connection from Dial, resetting its raw sockets before
// taking the NATS connection lock and refusing subsequent reconnect dials.
// It is an exit-only operation, not a graceful flush or a join of its callers.
func Sever(conn *nats.Conn) {
	if dialer, ok := conn.Opts.CustomDialer.(*severableDialer); ok {
		dialer.sever()
	}
	markClosing(conn)
	conn.Close()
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
