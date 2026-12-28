package bus

import (
	"context"
	"log/slog"
	"net"
	"sync"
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
	require.Error(t, testwait.Receive(t, "the connect to end at its timeout", ended))
}

type deadlineConn struct {
	net.Conn
	mu       sync.Mutex
	deadline time.Time
	dialed   time.Time
}

func (c *deadlineConn) SetDeadline(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = at
	return c.Conn.SetDeadline(at)
}

func (c *deadlineConn) current() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadline
}

// The dial's deadline is on each connection as nats.go takes it, and off it once the client is
// connected, at the first connect and at a reconnect.
func TestAConnectedClientKeepsNoDeadlineOfItsDial(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	dials, reconnected := make(chan *deadlineConn, 8), make(chan struct{}, 8)
	bounded := withHandshakeDeadline(func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &deadlineConn{Conn: conn}, nil
	}, connectTimeout)
	conn, err := nats.Connect(url, nats.ReconnectWait(time.Millisecond), nats.MaxReconnects(-1),
		nats.ReconnectHandler(func(*nats.Conn) { reconnected <- struct{}{} }),
		nats.SetCustomDialer(newSeverableDialer(func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := bounded(ctx, network, address)
			if err != nil {
				return nil, err
			}
			dialed := conn.(*deadlineConn)
			dialed.dialed = dialed.current()
			dials <- dialed
			return conn, nil
		})))
	require.NoError(t, err)
	t.Cleanup(conn.Close)

	first := testwait.Receive(t, "the first connect's dial", dials)
	require.False(t, first.dialed.IsZero(), "the first connect's dial set no deadline")
	require.Zero(t, first.current(), "the connected client's deadline")

	require.NoError(t, first.Close())
	testwait.Receive(t, "the client to reconnect", reconnected)
	second := testwait.Receive(t, "the reconnect's dial", dials)
	require.False(t, second.dialed.IsZero(), "the reconnect's dial set no deadline")
	require.Zero(t, second.current(), "the reconnected client's deadline")
}
