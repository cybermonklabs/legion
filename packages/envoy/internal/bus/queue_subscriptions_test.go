package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestQueueSubscriptionsMoveToTheClientsReplacementConnection(t *testing.T) {
	t.Parallel()
	const first, second = "envoy.queue.first", "envoy.queue.second"
	uri := testnats.URL(t)
	old, replacement, requester := testnats.Connect(t, uri), testnats.Connect(t, uri), testnats.Connect(t, uri)
	for _, conn := range []*nats.Conn{old, replacement, requester} {
		t.Cleanup(conn.Close)
	}
	client := &Client{name: t.Name()}
	t.Cleanup(func() { forgetClient(client) })
	require.NoError(t, client.install(old, false, true))
	taken := make(chan *nats.Msg, 8)
	subscriptions := client.QueueSubscriptions("test-queue", []string{first, second}, func(msg *nats.Msg) {
		taken <- msg
		_ = msg.Respond(nil)
	})
	require.False(t, subscriptions.Stand(), "nothing is subscribed before the first Renew")
	require.NoError(t, subscriptions.Renew())
	require.True(t, subscriptions.Stand())

	require.NoError(t, client.install(replacement, false, true))
	require.False(t, subscriptions.Stand(), "the subscriptions stand on the replaced connection alone")
	require.NoError(t, subscriptions.Renew())
	require.True(t, subscriptions.Stand())
	require.NoError(t, old.FlushWithContext(testnats.Context(t)))
	for _, subject := range []string{first, second} {
		require.Len(t, testnats.Subscriptions(t, requester, subject), 1, "the subscriptions to %s", subject)
		_, err := requester.RequestWithContext(testnats.Context(t), subject, nil)
		require.NoError(t, err)
		require.Equal(t, subject, testwait.Receive(t, "the handler to take the request", taken).Subject)
	}

	subscriptions.End(nil)
	require.NoError(t, subscriptions.Renew())
	require.False(t, subscriptions.Stand(), "Renew subscribed again after End")
	_, err := requester.RequestWithContext(testnats.Context(t), first, nil)
	require.ErrorIs(t, err, nats.ErrNoResponders)
}
