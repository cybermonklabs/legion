package bus

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"
)

type countingDialer struct{ dialled, open, most atomic.Int32 }

type countedConn struct {
	net.Conn
	closed atomic.Bool
	open   *atomic.Int32
}

func (c *countedConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.open.Add(-1)
	}
	return c.Conn.Close()
}

func (d *countingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	d.dialled.Add(1)
	d.most.Store(max(d.most.Load(), d.open.Add(1)))
	return &countedConn{Conn: conn, open: &d.open}, nil
}

// nats.go sets no deadline of its own until the TLS handshake of a wss:// connection has ended.
func TestAConnectWhoseTLSHandshakeIsNeverAnsweredEndsAtItsTimeoutWithNoConnection(t *testing.T) {
	t.Parallel()
	silent := tlstimeouttest.Silent(t)
	dials := &countingDialer{}
	ended := make(chan error, 1)
	go func() {
		_, err := connectTrying(context.Background(), 2, 0, clock.Real(), newCallbackLines(slog.Default(), "mute-tls"), "mute-tls",
			[]string{"wss://" + silent}, nats.Timeout(time.Second), &socks5Dialer{proxy: dials, timeout: time.Second, lastErr: new(atomic.Pointer[error])}, connectCallbacks{}, nil)
		ended <- err
	}()
	require.ErrorIs(t, testwait.Receive(t, "the connect to end at its timeout", ended), os.ErrDeadlineExceeded)
	require.EqualValues(t, []int32{2, 1, 0}, []int32{dials.dialled.Load(), dials.most.Load(), dials.open.Load()}, "the dials, the connections at once and those left open")
}

func refuseEachLoginButTheFirst(t *testing.T) (address string, refused <-chan struct{}) {
	t.Helper()
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	refusals := make(chan struct{}, 1024)
	go func() {
		for logins := 1; ; logins++ {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.WriteString(conn, `INFO {"server_id":"refuses","version":"2.10.0","max_payload":1024}`+"\r\n")
				if line, _ := bufio.NewReader(conn).ReadString('\n'); line == "" {
					return
				}
				if logins == 1 {
					_, _ = io.WriteString(conn, "PONG\r\n")
					return
				}
				_, _ = io.WriteString(conn, "-ERR 'Authorization Violation'\r\n")
				refusals <- struct{}{}
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	return listener.Addr().String(), refusals
}

func TestAClientWhoseLoginIsRefusedAtEachReconnectHoldsOneConnection(t *testing.T) {
	t.Parallel()
	address, refused := refuseEachLoginButTheFirst(t)
	dials := &countingDialer{}
	conn, err := connectTrying(testwait.Context(t), 1, 0, clock.Real(), newCallbackLines(slog.Default(), "refused"), "refused", []string{"nats://" + address},
		allOf(nats.Timeout(time.Minute), nats.ReconnectWait(time.Millisecond), nats.MaxReconnects(-1), nats.IgnoreAuthErrorAbort()),
		&socks5Dialer{proxy: dials, timeout: time.Minute, lastErr: new(atomic.Pointer[error])}, connectCallbacks{}, nil)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	for range 5 {
		testwait.Receive(t, "the server to refuse a login", refused)
	}
	require.EqualValues(t, 1, dials.most.Load(), "the connections at once in %d dials", dials.dialled.Load())
	conn.Close()
	require.Zero(t, dials.open.Load(), "the connections open after the client was closed")
}

func TestAClientMadeFromTheOptionsOfAnotherLeavesItsConnection(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	reconnected := make(chan struct{}, 1)
	first, err := connectTrying(testwait.Context(t), 1, 0, clock.Real(), newCallbackLines(slog.Default(), "first"), "first", []string{url}, nil, nil,
		connectCallbacks{reconnected: func(*nats.Conn) { reconnected <- struct{}{} }}, nil)
	require.NoError(t, err)
	t.Cleanup(first.Close)
	second, err := natsconn.Connect("", func(o *nats.Options) error {
		o.Servers, o.Timeout, o.CustomDialer, o.SkipHostLookup = first.Opts.Servers, first.Opts.Timeout, first.Opts.CustomDialer, first.Opts.SkipHostLookup
		return nil
	})
	require.NoError(t, err)
	t.Cleanup(second.Close)
	require.NoError(t, first.FlushWithContext(testwait.Context(t)))
	require.NoError(t, second.FlushWithContext(testwait.Context(t)))
	require.Empty(t, reconnected, "the first client had to connect again")
}

type deadlineConn struct {
	net.Conn
	mu        sync.Mutex
	deadlines []time.Time
}

func (c *deadlineConn) SetDeadline(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadlines = append(c.deadlines, at)
	return c.Conn.SetDeadline(at)
}

func (c *deadlineConn) given() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.deadlines)
}

type deadlineDialer chan *deadlineConn

func (d deadlineDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	dial, _ := ctx.Deadline()
	dialed := &deadlineConn{Conn: conn, deadlines: []time.Time{dial}}
	d <- dialed
	return dialed, nil
}

func TestNoDeadlineOfAConnectIsBelowItsTimeoutAndAConnectedClientHasNone(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	dials, reconnected := make(deadlineDialer, 8), make(chan struct{}, 8)
	caller, cancel := context.WithTimeout(testwait.Context(t), 20*time.Second)
	defer cancel()
	asked := time.Now()
	conn, err := connectTrying(caller, 1, 0, clock.Real(), newCallbackLines(slog.Default(), "handshake"), "handshake", []string{url},
		allOf(nats.Timeout(time.Minute), nats.ReconnectWait(time.Millisecond)),
		&socks5Dialer{proxy: dials, timeout: time.Minute, lastErr: new(atomic.Pointer[error])},
		connectCallbacks{reconnected: func(*nats.Conn) { reconnected <- struct{}{} }}, nil)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	requireWhole := func(connect string, dialed *deadlineConn) {
		t.Helper()
		given := dialed.given()
		last := len(given) - 1
		for part, deadline := range given[:last] {
			require.GreaterOrEqual(t, deadline.Sub(asked), time.Minute, "the time of deadline %d of %d at %s", part+1, last, connect)
		}
		require.Zero(t, given[last], "the connected client's deadline after %s", connect)
	}
	first := testwait.Receive(t, "the first connect's dial", dials)
	requireWhole("the first connect", first)

	asked = time.Now()
	require.NoError(t, first.Close())
	testwait.Receive(t, "the client to reconnect", reconnected)
	requireWhole("the reconnect", testwait.Receive(t, "the reconnect's dial", dials))
}

// The connect timeout is longer than the test, so only the caller's end can end the connection.
func TestAConnectEndsItsConnectionWhenItsCallerGoes(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"nats", "wss"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			listener, err := testport.ListenLoopback()
			require.NoError(t, err)
			t.Cleanup(func() { _ = listener.Close() })
			caller, leave := context.WithCancel(t.Context())
			defer leave()
			answered := make(chan error, 1)
			go func() {
				_, err := connectTrying(caller, 1, 0, clock.Real(), newCallbackLines(slog.Default(), "caller-gone"), "caller-gone",
					[]string{scheme + "://" + listener.Addr().String()}, nats.Timeout(time.Hour), nil, connectCallbacks{}, nil)
				answered <- err
			}()
			conn, err := listener.Accept()
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.Close() })
			ended := make(chan struct{})
			go func() {
				_, _ = io.Copy(io.Discard, conn)
				close(ended)
			}()
			leave()
			require.ErrorIs(t, testwait.Receive(t, "the connect to end with its caller", answered), context.Canceled)
			testwait.Receive(t, "the connection to end with its caller", ended)
		})
	}
}
