//go:build testhooks

package bus

import (
	"io"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDialOnceKeepsTheINFOOfItsServerAndNeverConnectsAgain(t *testing.T) {
	t.Parallel()
	address, served, drop := fakeHub(t, listed)
	closed := make(chan struct{})
	conn, err := DialOnce(t.Context(), []string{"nats://" + address}, nats.ReconnectWait(time.Millisecond), nats.ClosedHandler(func(*nats.Conn) { close(closed) }))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	testwait.Receive(t, "the login", served)
	build, server, err := connectedHubBuild(testwait.Context(t), conn)
	require.NoError(t, err)
	require.Equal(t, listed, build)
	require.Equal(t, "hub-1", server)

	drop()
	select {
	case <-closed:
	case <-served:
		t.Fatal("the connection was made again after its loss")
	case <-testwait.Context(t).Done():
		t.Fatal("the connection did not end at its loss")
	}
	require.ErrorIs(t, conn.Publish("late", nil), nats.ErrConnectionClosed)
}

func TestDialOnceEndsATLSHandshakeThatNobodyAnswersAndLeavesNoConnection(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	left := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			defer conn.Close()
			_, err = io.Copy(io.Discard, conn)
		}
		left <- err
	}()
	ended := make(chan error, 1)
	go func() {
		_, err := DialOnce(t.Context(), []string{"wss://" + listener.Addr().String()}, nats.Timeout(time.Second))
		ended <- err
	}()
	require.ErrorIs(t, testwait.Receive(t, "the connect to end at its timeout", ended), os.ErrDeadlineExceeded)
	require.NoError(t, testwait.Receive(t, "the client to close its connection", left))
}
