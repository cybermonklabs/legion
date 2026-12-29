package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASessionAccessServiceWhoseStartFailedTakesNoRequestAfterAReconnect(t *testing.T) {
	t.Parallel()
	client, asker := sessionAccessClient(t), sessionAccessClient(t)
	client.subscriptionsMu.Lock()
	slot := &client.subscriptions[coreSubscription]
	slot.binding = make(chan struct{})
	client.subscriptionsMu.Unlock()
	release := sync.OnceFunc(func() { _ = client.endBind(slot, nil, errors.New("the bind in flight failed"), false) })
	t.Cleanup(release)

	var failed, fresh atomic.Int32
	var stop func()
	start := startHeldCall(func() (err error) {
		stop, err = ServeDispatchSessionAccess(t.Context(), client, allowSessions(&failed))
		return err
	})
	testwait.UntilBeforeAnswer(t, "the start to wait for the bind in flight", "the start", start.answer, func() (string, bool) {
		trace, _ := goroutinetest.Trace(start.id)
		return trace, strings.Contains(trace, "[chan receive") && strings.Contains(trace, ".(*Client).awaitBindLocked(")
	})
	closed := client.Connection()
	closed.Close()
	testwait.Eventually(t, "the client to replace its closed connection", func() bool { return client.Connection() != closed })
	release()
	require.ErrorIs(t, testwait.Receive(t, "the start on the closed connection to fail", start.answer), nats.ErrConnectionClosed)
	require.Nil(t, stop)

	conn := client.Connection()
	before := conn.Stats().Reconnects
	require.NoError(t, conn.ForceReconnect())
	waitForReconnect(t, conn, before)
	testwait.Eventually(t, "the client to hold each subscription that it registered", client.subscriptionsHealthy)
	require.NoError(t, conn.Flush())
	_, err := askSessionAccess(t, asker)
	require.ErrorIs(t, err, nats.ErrNoResponders, "the service whose start failed took %d request(s)", failed.Load())
	require.Zero(t, failed.Load())

	serveSessionAccess(t, t.Context(), client, &fresh)
	answer, err := askSessionAccess(t, asker)
	require.NoError(t, err)
	require.True(t, answer.Allowed)
	require.EqualValues(t, 1, fresh.Load())
	require.Zero(t, failed.Load())
}

func TestASessionAccessServiceWhoseContextEndedLeavesEachRequestToAnother(t *testing.T) {
	t.Parallel()
	ending, serving, asker := sessionAccessClient(t), sessionAccessClient(t), sessionAccessClient(t)
	ctx, end := context.WithCancel(t.Context())
	t.Cleanup(end)
	var ended, served atomic.Int32
	stop := serveSessionAccess(t, ctx, ending, &ended)
	serveSessionAccess(t, t.Context(), serving, &served)
	ending.subscriptionsMu.Lock()
	registered := ending.subscriptions[coreSubscription].active
	ending.subscriptionsMu.Unlock()
	require.True(t, registered.IsValid())

	end()
	testwait.Until(t, "the end of the context to remove the service's core subscription", func() (string, bool) {
		ending.subscriptionsMu.Lock()
		held := ending.subscriptions[coreSubscription].handler != nil
		ending.subscriptionsMu.Unlock()
		subscribed := registered.IsValid()
		return fmt.Sprintf("registered with the client %t, subscribed %t", held, subscribed), !held && !subscribed
	})
	require.NoError(t, ending.Connection().Flush())

	const requests = 8
	ask := func() {
		answer, err := askSessionAccess(t, asker)
		require.NoError(t, err)
		require.True(t, answer.Allowed)
	}
	for range requests {
		ask()
	}
	require.EqualValues(t, requests, served.Load())
	require.Zero(t, ended.Load())

	testwait.Returns(t, "a stop after the context ended", stop)
	testwait.Returns(t, "a second stop", stop)
	ask()
	require.EqualValues(t, requests+1, served.Load())
	require.Zero(t, ended.Load())
}

func sessionAccessClient(t *testing.T) *Client {
	t.Helper()
	client, err := Connect([]string{testnats.URL(t)})
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}

func allowSessions(calls *atomic.Int32) func(context.Context, DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error) {
	return func(context.Context, DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error) {
		calls.Add(1)
		return DispatchSessionAccessAnswer{Allowed: true}, nil
	}
}

func serveSessionAccess(t *testing.T, ctx context.Context, client *Client, calls *atomic.Int32) (stop func()) {
	t.Helper()
	stop, err := ServeDispatchSessionAccess(ctx, client, allowSessions(calls))
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, client.Connection().Flush())
	return stop
}

func askSessionAccess(t *testing.T, asker *Client) (DispatchSessionAccessAnswer, error) {
	t.Helper()
	return NewDispatchSessionAccess(asker).Request(testwait.Context(t), DispatchSessionAccessRequest{Session: "asking"})
}
