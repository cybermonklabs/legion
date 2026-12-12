package bus

import (
	"bytes"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/goroutinetest"
)

// withDialedConn is private to tests of this package. The option is fixed before the client starts;
// it is not a DialOption and cannot change a live connection's options or hooks.
func withDialedConn(wrap func(net.Conn) net.Conn) ConnectOption {
	return clientOption(func(o *connectOpts) { o.dialedConn = wrap })
}

// frozenWriteConns owns every connection the factory sees, including credential probes and losing
// replacement attempts. Selection never depends on this list's order: the row takes the wrapper
// from the actual client's severableConn. No factory or connection method refers to testing.T.
type frozenWriteConns struct {
	setupDeadline time.Time
	mu            sync.Mutex
	conns         []net.Conn
	closed        bool
}

func (f *frozenWriteConns) wrap(conn net.Conn) net.Conn {
	wrapped := &frozenWriteConn{Conn: conn, setupDeadline: f.setupDeadline}
	f.mu.Lock()
	f.conns = append(f.conns, conn)
	closed := f.closed
	f.mu.Unlock()
	if closed {
		_ = conn.Close()
	}
	return wrapped
}

func (f *frozenWriteConns) close() {
	f.mu.Lock()
	f.closed = true
	conns := f.conns
	f.conns = nil
	f.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

// frozenWriteOperation identifies one Publish, by its caller and its unique PUB frame, on the
// wrapper selected from that client's actual socket. The caller makes exactly one publish and
// never retries it. rawReturned is monotonic and brackets the kernel account in the stall proof.
type frozenWriteOperation struct {
	publisher   atomic.Uint64
	frame       []byte
	entered     chan struct{}
	rawResult   chan frozenWriteResult
	rawReturned atomic.Bool
}

type frozenWriteResult struct {
	n   int
	err error
}

// frozenWriteInstallation records both the underlying setter's invocation and its return, not an
// "installed" flag set before it runs. The raw write is allowed to return before the setter does.
type frozenWriteInstallation struct {
	called   bool
	returned bool
	deadline time.Time
	err      error
}

type frozenWriteObservation struct {
	requested   time.Time
	requestedBy uint64
	entered     bool
	clearErr    error
	install     frozenWriteInstallation
}

// frozenWriteConn changes deadlines, never Write's result or Close's behavior. Setup writes take
// the prebuilt shared give-up (zero in an unbounded run). The selected publisher's request is
// recorded, not installed. Its Write clears any setup deadline before entering the real socket,
// and signals entry even when no request reached SetWriteDeadline. Nothing here waits on a gate.
type frozenWriteConn struct {
	net.Conn
	setupDeadline time.Time
	mu            sync.Mutex
	operation     *frozenWriteOperation
	observation   frozenWriteObservation
}

func (c *frozenWriteConn) arm(operation *frozenWriteOperation) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.Conn.SetDeadline(time.Time{}); err != nil {
		return err
	}
	c.operation = operation
	return nil
}

func (c *frozenWriteConn) SetWriteDeadline(deadline time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if operation := c.operation; operation != nil && !deadline.IsZero() {
		if caller := goroutinetest.ID(); caller == operation.publisher.Load() && !c.observation.entered {
			c.observation.requested = deadline
			c.observation.requestedBy = caller
			return nil
		}
	}
	if !deadline.IsZero() {
		deadline = c.setupDeadline
	}
	return c.Conn.SetWriteDeadline(deadline)
}

func (c *frozenWriteConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	operation := c.operation
	target := operation != nil && !c.observation.entered &&
		goroutinetest.ID() == operation.publisher.Load() && bytes.Contains(p, operation.frame)
	if target {
		c.observation.entered = true
		// This succeeds before the underlying target Write begins. NATS holds its connection
		// lock throughout that write, so no other NATS writer can install a deadline over it.
		c.observation.clearErr = c.Conn.SetWriteDeadline(time.Time{})
	}
	c.mu.Unlock()
	if !target {
		return c.Conn.Write(p)
	}
	close(operation.entered)
	n, err := c.Conn.Write(p)
	operation.rawReturned.Store(true)
	operation.rawResult <- frozenWriteResult{n: n, err: err}
	return n, err
}

func (c *frozenWriteConn) observe() frozenWriteObservation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.observation
}

func (c *frozenWriteConn) install() frozenWriteInstallation {
	c.mu.Lock()
	c.observation.install = frozenWriteInstallation{called: true, deadline: c.observation.requested}
	deadline := c.observation.install.deadline
	c.mu.Unlock()

	err := c.Conn.SetWriteDeadline(deadline)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.observation.install.returned = true
	c.observation.install.err = err
	return c.observation.install
}
