package bus

import (
	"context"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deadlinePassedContext struct{ context.Context }

func (deadlinePassedContext) Deadline() (time.Time, bool) { return time.Now().Add(-time.Second), true }

func TestADialPastItsDeadlineReturnsAnError(t *testing.T) {
	t.Parallel()
	conn, err := connectWithContext(deadlinePassedContext{context.Background()}, newCallbackLines(slog.Default(), "deadline-test"), "deadline-test", []string{"nats://127.0.0.1:1"}, nil, nil, clock.Real(), connectCallbacks{}, nil)
	if err == nil {
		t.Fatalf("connectWithContext past its deadline returned conn=%v and no error", conn)
	}
	if conn != nil {
		t.Fatalf("connectWithContext past its deadline returned a connection with %v", err)
	}
}

// nats.go sets no deadline of its own until the TLS handshake of a wss:// connection has ended.
func TestAConnectWhoseTLSHandshakeIsNeverAnsweredEndsAtItsTimeout(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			accepted <- conn
		}
	}()
	ended := make(chan error, 1)
	go func() {
		_, err := connectTrying(context.Background(), 1, 0, clock.Real(), newCallbackLines(slog.Default(), "mute-tls"), "mute-tls",
			[]string{"wss://" + listener.Addr().String()}, nats.Timeout(time.Second), nil, connectCallbacks{}, nil)
		ended <- err
	}()
	mute := testwait.Receive(t, "the server to accept the connection it never answers", accepted)
	t.Cleanup(func() { _ = mute.Close() })
	require.ErrorIs(t, testwait.Receive(t, "the connect to end at its timeout", ended), os.ErrDeadlineExceeded)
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

func (c *deadlineConn) firstAndLast() (time.Time, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadlines[0], c.deadlines[len(c.deadlines)-1]
}

type deadlineDialer chan *deadlineConn

func (d deadlineDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	dialed := &deadlineConn{Conn: conn}
	d <- dialed
	return dialed, nil
}

// The handshake's deadline is the client's whole connect timeout at the first connect and at each
// reconnect, also when the first connect's caller had less time left. A connected client has none.
func TestAHandshakeHasTheWholeConnectTimeoutAndAConnectedClientNoDeadline(t *testing.T) {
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
		handshake, connected := dialed.firstAndLast()
		require.GreaterOrEqual(t, handshake.Sub(asked), time.Minute, "the handshake's time at %s", connect)
		require.Zero(t, connected, "the connected client's deadline after %s", connect)
	}
	first := testwait.Receive(t, "the first connect's dial", dials)
	requireWhole("the first connect", first)

	asked = time.Now()
	require.NoError(t, first.Close())
	testwait.Receive(t, "the client to reconnect", reconnected)
	requireWhole("the reconnect", testwait.Receive(t, "the reconnect's dial", dials))
}
