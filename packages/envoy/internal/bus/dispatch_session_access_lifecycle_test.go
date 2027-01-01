//go:build testhooks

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
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASessionAccessServiceWhoseStartFailedTakesNoRequestAfterAReconnect(t *testing.T) {
	t.Parallel()
	client, asker := testServerClient(t), testServerClient(t)
	client.subscriptionsMu.Lock()
	slot := client.slotLocked(coreSubscription, DispatchSessionAccessSubjects)
	slot.binding = make(chan struct{})
	client.subscriptionsMu.Unlock()
	release := sync.OnceFunc(func() { _ = client.endBind(slot, nil, errors.New("the bind in flight failed"), false) })
	t.Cleanup(release)
	releasing, cleanup := make(chan struct{}), make(chan struct{})
	continueCleanup := sync.OnceFunc(func() { close(cleanup) })
	t.Cleanup(continueCleanup)
	client.testHooks.beforeFailedRelease = func() {
		close(releasing)
		<-cleanup
	}
	entered, finish := make(chan context.Context, 1), make(chan struct{})
	cancelled := make(chan struct{})
	finishHandler := sync.OnceFunc(func() { close(finish) })
	t.Cleanup(finishHandler)

	var failed, fresh atomic.Int32
	var stop func()
	start := startHeldCall(func() (err error) {
		stop, err = ServeDispatchSessionAccess(t.Context(), client, func(ctx context.Context, _ DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error) {
			failed.Add(1)
			entered <- ctx
			<-ctx.Done()
			close(cancelled)
			<-finish
			return DispatchSessionAccessAnswer{Allowed: true}, nil
		})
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
	testwait.Receive(t, "the failed start to reach registration cleanup", releasing)
	pending, err := client.restoreSubscriptions(t.Context())
	require.NoError(t, err)
	require.False(t, pending)
	require.NoError(t, client.Connection().Flush())
	held := startHeldCall(func() error {
		_, err := askSessionAccess(t, asker)
		return err
	})
	call := testwait.Receive(t, "the restored failed start to handle a request before cleanup", entered)
	continueCleanup()
	testwait.Receive(t, "the failed start to cancel its running handler", call.Done())
	require.ErrorIs(t, call.Err(), context.Canceled)
	testwait.Receive(t, "the handler to observe cancellation before it finishes", cancelled)
	testwait.UntilBeforeAnswer(t, "the failed start to wait for its running handler", "the start", start.answer, func() (string, bool) {
		trace, live := goroutinetest.Trace(start.id)
		header, _, _ := strings.Cut(trace, "\n")
		return trace, live && strings.Contains(header, "[sync.WaitGroup.Wait") && strings.Contains(trace, "sync.(*WaitGroup).Wait(")
	})
	finishHandler()
	testwait.Receive(t, "the held request to finish", held.answer)
	require.ErrorIs(t, testwait.Receive(t, "the start on the closed connection to fail", start.answer), nats.ErrConnectionClosed)
	require.Nil(t, stop)

	conn := client.Connection()
	before := conn.Stats().Reconnects
	require.NoError(t, conn.ForceReconnect())
	waitForReconnect(t, conn, before)
	testwait.Eventually(t, "the client to hold each subscription that it registered", func() bool { return client.subscriptionsHealthy(t.Context()) })
	require.NoError(t, conn.Flush())
	_, err = askSessionAccess(t, asker)
	require.ErrorIs(t, err, nats.ErrNoResponders, "the service whose start failed took %d request(s)", failed.Load())
	require.EqualValues(t, 1, failed.Load())

	serveSessionAccess(t, t.Context(), client, &fresh)
	answer, err := askSessionAccess(t, asker)
	require.NoError(t, err)
	require.True(t, answer.Allowed)
	require.EqualValues(t, 1, fresh.Load())
	require.EqualValues(t, 1, failed.Load())
}

func TestASessionAccessServiceWhoseContextEndedLeavesEachRequestToAnother(t *testing.T) {
	t.Parallel()
	ending, serving, asker := testServerClient(t), testServerClient(t), testServerClient(t)
	ctx, end := context.WithCancel(t.Context())
	t.Cleanup(end)
	var ended, served atomic.Int32
	entered, finish := make(chan struct{}), make(chan struct{})
	finishHandler := sync.OnceFunc(func() { close(finish) })
	stop, err := ServeDispatchSessionAccess(ctx, ending, func(context.Context, DispatchSessionAccessRequest) (DispatchSessionAccessAnswer, error) {
		ended.Add(1)
		close(entered)
		<-finish
		return DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	require.NoError(t, err)
	t.Cleanup(stop)
	t.Cleanup(finishHandler)
	require.NoError(t, ending.Connection().Flush())
	held := startHeldCall(func() error {
		_, err := askSessionAccess(t, asker)
		return err
	})
	testwait.Receive(t, "the ending service to hold a request", entered)
	serveSessionAccess(t, t.Context(), serving, &served)
	ending.subscriptionsMu.Lock()
	registered := ending.coreSubscriptions[DispatchSessionAccessSubjects].active
	ending.subscriptionsMu.Unlock()
	require.True(t, registered.IsValid())

	end()
	testwait.Until(t, "the end of the context to remove the service's core subscription", func() (string, bool) {
		ending.subscriptionsMu.Lock()
		held := ending.coreSubscriptions[DispatchSessionAccessSubjects].handler != nil
		ending.subscriptionsMu.Unlock()
		subscribed := registered.IsValid()
		return fmt.Sprintf("registered with the client %t, subscribed %t", held, subscribed), !held && !subscribed
	})
	require.NoError(t, ending.Connection().Flush())
	stopping := startHeldCall(func() error {
		stop()
		return nil
	})
	testwait.UntilBeforeAnswer(t, "stop to wait for the running handler", "stop", stopping.answer, func() (string, bool) {
		trace, live := goroutinetest.Trace(stopping.id)
		header, _, _ := strings.Cut(trace, "\n")
		blocked := strings.Contains(header, "[sync.") || strings.Contains(header, "[semacquire")
		return trace, live && blocked && (strings.Contains(trace, "sync.(*Once).doSlow(") || strings.Contains(trace, "sync.(*WaitGroup).Wait("))
	})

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
	require.EqualValues(t, 1, ended.Load())

	finishHandler()
	require.NoError(t, testwait.Receive(t, "stop after the held handler finished", stopping.answer))
	testwait.Receive(t, "the held request to finish", held.answer)
	testwait.Returns(t, "a second stop", stop)
	ask()
	require.EqualValues(t, requests+1, served.Load())
	require.EqualValues(t, 1, ended.Load())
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
