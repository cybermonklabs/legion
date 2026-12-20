package main

// relay_socket_transport_test.go holds the relay socket rows' transport stand-ins: a client
// connection that counts what it reads, and the replica's held writes, which keep a socket's
// writer inside a write for as long as a row takes.

import (
	"context"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countedConn is a client's connection that counts what it has read.
type countedConn struct {
	net.Conn
	read atomic.Int64
}

func (c *countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

// countingDialer is a client of the relay subprotocol whose upgrade may take handshake, and the
// connection it dialed last, which counts what the client reads (countedConn), for a row to read
// once its dial has returned.
func countingDialer(handshake time.Duration) (*websocket.Dialer, func() *countedConn) {
	var counted *countedConn
	dialer := &websocket.Dialer{
		Subprotocols:     []string{relaySubprotocol},
		HandshakeTimeout: handshake,
		NetDialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			counted = &countedConn{Conn: conn}
			return counted, nil
		},
	}
	return dialer, func() *countedConn { return counted }
}

// heldWrites wraps the socket replica's listener (withHeldWrites) so a row can hold a socket's
// writer inside a write, as a client that reads nothing holds it, and know that it stays held until
// the row lets it go, or, under deadlines, until the write's own deadline, whichever comes first:
// the shape of internal/dispatch/api's heldWrites. gorilla/websocket holds its
// connection's write lock for the whole of each write to the connection, so a writer held at the
// gate holds that lock, and a close or a ping (WriteControl) waits for it. Holding the writer with
// TCP backpressure instead (a client that reads nothing, through the least buffers the kernel
// allows) holds the lock only while the kernel blocks a write: between two fragments of a frame the
// writer holds no lock, and a close or a ping that comes then takes it at once.
type heldWrites struct {
	mu sync.Mutex
	// gate is open (nil) or, while the row holds writes, the channel release closes.
	gate chan struct{}
	// waiting counts the writes waiting at the gate.
	waiting atomic.Int32
	// deadlines ends a write waiting at the gate at its write deadline, as the kernel ends a write
	// that a client reading nothing has blocked, with the timeout a real connection's write returns.
	// Without it a write waits for the row's release alone.
	deadlines bool
}

// listen is newRelaySocketRig's: every connection the server accepts writes through the gate.
func (held *heldWrites) listen(listener net.Listener) net.Listener {
	return heldListener{Listener: listener, held: held}
}

// hold makes every write wait until release, however long the row takes, or, under deadlines,
// until each write's own deadline. Cleanup releases the gate ahead of the rig's cleanup, so no
// writer is left waiting.
func (held *heldWrites) hold(t *testing.T) {
	t.Helper()
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.gate == nil {
		held.gate = make(chan struct{})
	}
	t.Cleanup(held.release)
}

// release lets every waiting write through and opens the gate.
func (held *heldWrites) release() {
	held.mu.Lock()
	defer held.mu.Unlock()
	if held.gate != nil {
		close(held.gate)
		held.gate = nil
	}
}

// waitHeld returns once a write waits at the gate, bounded only by the test binary's deadline: from
// then on its writer holds the connection's write lock until release, or, under deadlines, until
// the write's own deadline.
func (held *heldWrites) waitHeld(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int32, bool) {
		waiting := held.waiting.Load()
		return waiting, waiting > 0
	})
}

func (held *heldWrites) current() chan struct{} {
	held.mu.Lock()
	defer held.mu.Unlock()
	return held.gate
}

type heldListener struct {
	net.Listener
	held *heldWrites
}

func (l heldListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return conn, err
	}
	return &heldConn{Conn: conn, held: l.held}, nil
}

// heldConn is one accepted connection whose writes wait at the gate. Without heldWrites.deadlines a
// write waits there for the row's release alone: the write deadline the writer set moves on by the
// time the write waited, so a release later than that deadline still lets the write through rather
// than failing it. With it, a write still at the gate at its deadline fails as a timeout.
type heldConn struct {
	net.Conn
	held     *heldWrites
	mu       sync.Mutex
	deadline time.Time
}

func (c *heldConn) SetDeadline(at time.Time) error {
	c.setWriteDeadline(at)
	return c.Conn.SetDeadline(at)
}

func (c *heldConn) SetWriteDeadline(at time.Time) error {
	c.setWriteDeadline(at)
	return c.Conn.SetWriteDeadline(at)
}

func (c *heldConn) setWriteDeadline(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = at
}

func (c *heldConn) Write(p []byte) (int, error) {
	if gate := c.held.current(); gate != nil {
		if c.held.deadlines {
			return c.writeByDeadline(gate, p)
		}
		reached := time.Now()
		c.held.waiting.Add(1)
		<-gate
		c.held.waiting.Add(-1)
		c.mu.Lock()
		deadline := c.deadline
		c.mu.Unlock()
		if !deadline.IsZero() {
			if err := c.Conn.SetWriteDeadline(deadline.Add(time.Since(reached))); err != nil {
				return 0, err
			}
		}
	}
	return c.Conn.Write(p)
}

// writeByDeadline is Write's wait at gate under heldWrites.deadlines: the write goes on at the
// row's release, or fails at the write deadline its writer set, with the timeout a real
// connection's blocked write fails with, whichever comes first. A write with no deadline waits for
// the release alone.
func (c *heldConn) writeByDeadline(gate chan struct{}, p []byte) (int, error) {
	c.mu.Lock()
	deadline := c.deadline
	c.mu.Unlock()
	var expired <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		expired = timer.C
	}
	c.held.waiting.Add(1)
	select {
	case <-gate:
		c.held.waiting.Add(-1)
		return c.Conn.Write(p)
	case <-expired:
		c.held.waiting.Add(-1)
		return 0, &net.OpError{Op: "write", Net: c.LocalAddr().Network(), Source: c.LocalAddr(), Addr: c.RemoteAddr(), Err: os.ErrDeadlineExceeded}
	}
}
