package bus

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestReleaseFailedCoreUnsubscribesWhatARestoreBound(t *testing.T) {
	t.Parallel()
	const subject = "envoy.test.release-failed-core"
	client, asker := testServerClient(t), testServerClient(t)
	client.subscriptionsMu.Lock()
	slot := client.slotLocked(coreSubscription, subject)
	slot.binding = make(chan struct{})
	client.subscriptionsMu.Unlock()
	endOther := sync.OnceFunc(func() { _ = client.endBind(slot, nil, errors.New("the bind in flight failed"), false) })
	t.Cleanup(endOther)
	answerWith := func(word string) nats.MsgHandler {
		return func(request *nats.Msg) { _ = request.Respond([]byte(word)) }
	}
	start := startHeldCall(func() error {
		_, err := client.SubscribeCore(subject, answerWith("failed"))
		return err
	})
	testwait.UntilBeforeAnswer(t, "the subscribe to wait for the bind in flight", "SubscribeCore", start.answer, func() (string, bool) {
		trace, _ := goroutinetest.Trace(start.id)
		return trace, strings.Contains(trace, "[chan receive") && strings.Contains(trace, ".(*Client).awaitBindLocked(")
	})
	closed := client.Connection()
	closed.Close()
	testwait.Eventually(t, "the client to replace its closed connection", func() bool { return client.Connection() != closed })
	endOther()
	require.ErrorIs(t, testwait.Receive(t, "the subscribe on the closed connection to fail", start.answer), nats.ErrConnectionClosed)

	_, err := client.restoreSubscriptions()
	require.NoError(t, err)
	testwait.Eventually(t, "a restore to bind the failed registration", client.subscriptionsHealthy)
	ask := func() (string, error) {
		require.NoError(t, client.Connection().Flush())
		answer, err := asker.Connection().RequestWithContext(testwait.Context(t), subject, nil)
		if err != nil {
			return "", err
		}
		return string(answer.Data), nil
	}
	answer, err := ask()
	require.NoError(t, err)
	require.Equal(t, "failed", answer)

	client.ReleaseFailedCore(subject)
	_, err = ask()
	require.ErrorIs(t, err, nats.ErrNoResponders, "the released registration holds no subscription")

	conn := client.Connection()
	before := conn.Stats().Reconnects
	require.NoError(t, conn.ForceReconnect())
	waitForReconnect(t, conn, before)
	testwait.Eventually(t, "the client to hold each subscription that it registered", client.subscriptionsHealthy)
	_, err = ask()
	require.ErrorIs(t, err, nats.ErrNoResponders, "a reconnect binds no released registration")

	_, err = client.SubscribeCore(subject, answerWith("fresh"))
	require.NoError(t, err)
	answer, err = ask()
	require.NoError(t, err)
	require.Equal(t, "fresh", answer)
}
