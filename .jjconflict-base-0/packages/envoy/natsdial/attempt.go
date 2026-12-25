package natsdial

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

// errAbandoned is the attempt's answer to a dial nats.go asks for once the dial was abandoned.
var errAbandoned = errors.New("natsdial: the dial was abandoned")

// nats.go clears a socket's full deadline when processConnectInit ends, before it dispatches
// connection callbacks. The connected callback marks the initial pass complete before caller
// code can start a reconnect; the socket owns its handshake bound independently of that handoff.
type attempt struct {
	ctx       context.Context
	resolver  Resolver
	dialer    Dialer
	randomize bool
	clock     Clock
	bound     time.Duration

	mu    sync.Mutex
	state attemptState
	open  *handshakeConn
	// failed is the last error a dial of this attempt returned, which explains nats.go's
	// ErrNoServers (explained).
	failed error
}

// attemptState is where an attempt stands: dialling until the dial connects or is abandoned.
type attemptState int

const (
	dialling attemptState = iota
	kept
	abandoned
)

var _ nats.CustomDialer = (*attempt)(nil)

// Dial is the dial nats.go asks for each server it tries, address being the host and port the
// server's URL names (SkipHostLookup).
func (a *attempt) Dial(network, address string) (net.Conn, error) {
	a.mu.Lock()
	if a.state == abandoned {
		a.mu.Unlock()
		return nil, errAbandoned
	}
	initial := a.state == dialling
	previous := a.open
	a.open = nil
	a.mu.Unlock()
	// A later server replaces a failed handshake, including websocket failures nats.go leaves open.
	if previous != nil {
		_ = previous.Close()
	}
	ctx := a.ctx
	var cancel context.CancelFunc
	if !initial {
		ctx, cancel = a.clock.WithTimeout(context.Background(), a.bound)
	}
	conn, err := a.reach(ctx, network, address)
	if err != nil {
		ctxErr := ctx.Err()
		if cancel != nil {
			cancel()
		}
		a.mu.Lock()
		a.failed = err
		a.mu.Unlock()
		if !initial && errors.Is(ctxErr, context.DeadlineExceeded) {
			return nil, ErrBound
		}
		return nil, err
	}
	wrapped := &handshakeConn{Conn: conn, attempt: a, ctx: ctx, cancel: cancel, initial: initial}
	a.mu.Lock()
	if a.state == abandoned {
		a.mu.Unlock()
		_ = wrapped.Close()
		return nil, errAbandoned
	}
	if err := ctx.Err(); err != nil {
		a.mu.Unlock()
		_ = wrapped.Close()
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, ErrBound
		}
		return nil, err
	}
	wrapped.mu.Lock()
	wrapped.stop = context.AfterFunc(ctx, func() { _ = wrapped.Close() })
	wrapped.mu.Unlock()
	a.open = wrapped
	a.mu.Unlock()
	return wrapped, nil
}

// reach connects to address, a host and a port: the host itself when it is an IP address, else
// each address the resolver gives for it in turn, shuffled unless the caller's options say
// nats.DontRandomize, as nats.go shuffles the addresses it resolves itself (createConn), until one
// accepts or ctx ends. It returns the last dial's error.
func (a *attempt) reach(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addrs := []string{host}
	if net.ParseIP(host) == nil {
		resolved, err := a.resolver.LookupHost(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(resolved) == 0 {
			return nil, &net.DNSError{Err: "no address for the host", Name: host, IsNotFound: true}
		}
		addrs = resolved
		if a.randomize {
			// The resolver's slice stays as it gave it: the shuffle works on a copy.
			addrs = slices.Clone(resolved)
			rand.Shuffle(len(addrs), func(i, j int) { addrs[i], addrs[j] = addrs[j], addrs[i] })
		}
	}
	var last error
	for _, addr := range addrs {
		conn, err := a.dialer.DialContext(ctx, network, net.JoinHostPort(addr, port))
		if err == nil {
			return conn, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

func (a *attempt) keep() {
	a.mu.Lock()
	if a.state == dialling {
		a.state = kept
	}
	a.mu.Unlock()
}

func (a *attempt) clearOpen(conn *handshakeConn) {
	a.mu.Lock()
	if a.open == conn {
		a.open = nil
	}
	a.mu.Unlock()
}

func (a *attempt) connect(options nats.Options) (*nats.Conn, error) {
	callerConnected := options.ConnectedCB
	options.ConnectedCB = func(conn *nats.Conn) {
		a.keep()
		if callerConnected != nil {
			callerConnected(conn)
		}
	}
	return options.Connect()
}

// abandon ends the dial: it closes every socket the dial handed nats.go, which ends a handshake in
// progress, and refuses every later dial.
func (a *attempt) abandon() {
	a.mu.Lock()
	open := a.open
	a.open = nil
	a.state = abandoned
	a.mu.Unlock()
	if open != nil {
		_ = open.Close()
	}
}

// handshakeConn phases: handshaking suppresses nats.go's wall-clock deadlines; once
// processConnectInit clears the full deadline, an initial-dial socket promotes the attempt on its
// first post-handshake Read (covering a readLoop disconnect that races ConnectedCB), and steady
// state forwards all calls with a single atomic load.
const (
	connHandshaking uint32 = iota
	connPostHandshakeInitial
	connSteady
)

// The zero full deadline ends processConnectInit; wsInitHandshake clears only the read deadline.
// Keeping that distinction lets websocket TLS, HTTP and NATS handshakes share one injected bound.
type handshakeConn struct {
	net.Conn
	attempt *attempt
	ctx     context.Context
	cancel  context.CancelFunc
	initial bool
	phase   atomic.Uint32

	mu     sync.Mutex
	stop   func() bool
	closed bool
}

func (c *handshakeConn) Read(p []byte) (int, error) {
	phase := c.phase.Load()
	if phase == connSteady {
		return c.Conn.Read(p)
	}
	if phase == connPostHandshakeInitial {
		if c.phase.CompareAndSwap(connPostHandshakeInitial, connSteady) {
			c.attempt.keep()
		}
		return c.Conn.Read(p)
	}
	n, err := c.Conn.Read(p)
	return n, c.handshakeError(err)
}

func (c *handshakeConn) Write(p []byte) (int, error) {
	if c.phase.Load() != connHandshaking {
		return c.Conn.Write(p)
	}
	n, err := c.Conn.Write(p)
	return n, c.handshakeError(err)
}

func (c *handshakeConn) handshakeError(err error) error {
	if err != nil && c.phase.Load() == connHandshaking && errors.Is(c.ctx.Err(), context.DeadlineExceeded) {
		return ErrBound
	}
	return err
}

func (c *handshakeConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	stop, cancel := c.stop, c.cancel
	c.stop, c.cancel = nil, nil
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	c.attempt.clearOpen(c)
	if cancel != nil {
		cancel()
	}
	return c.Conn.Close()
}

func (c *handshakeConn) SetDeadline(at time.Time) error {
	if c.phase.Load() != connHandshaking {
		return c.Conn.SetDeadline(at)
	}
	if !at.IsZero() {
		return nil
	}
	c.mu.Lock()
	if c.phase.Load() != connHandshaking {
		c.mu.Unlock()
		return c.Conn.SetDeadline(at)
	}
	next := connSteady
	if c.initial {
		next = connPostHandshakeInitial
	}
	c.phase.Store(next)
	stop, cancel := c.stop, c.cancel
	c.stop, c.cancel = nil, nil
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	c.attempt.clearOpen(c)
	if cancel != nil {
		cancel()
	}
	return nil
}

func (c *handshakeConn) SetReadDeadline(at time.Time) error {
	if c.phase.Load() == connHandshaking {
		return nil
	}
	return c.Conn.SetReadDeadline(at)
}

func (c *handshakeConn) SetWriteDeadline(at time.Time) error {
	if c.phase.Load() == connHandshaking {
		return nil
	}
	return c.Conn.SetWriteDeadline(at)
}

// explained is err, a failed nats.Connect's error, joined with the last error this attempt's dials
// returned when err is nats.ErrNoServers: nats.go drops a refused TCP connection's error and
// reports a dial whose every server refused as that error alone (connect).
func (a *attempt) explained(err error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if errors.Is(err, nats.ErrNoServers) && a.failed != nil {
		return errors.Join(a.failed, err)
	}
	return err
}
