//go:build testhooks

package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func TestAnEndWithNoTimeLeftLeavesTheServerNoSubscriptionOfTheQueue(t *testing.T) {
	t.Parallel()
	subjects := []string{"envoy.queue.first", "envoy.queue.second", "envoy.queue.third"}
	over := make(chan struct{})
	close(over)
	for _, row := range []struct {
		name       string
		duringSend int
	}{
		{name: "once a Renew has subscribed each subject"},
		{name: "while a Renew subscribes the second subject", duringSend: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := testnats.Connect(t, testnats.URL(t))
			t.Cleanup(conn.Close)
			client := &Client{name: t.Name()}
			t.Cleanup(func() { forgetClient(client) })
			require.NoError(t, client.install(conn, false, true))
			subscriptions := client.QueueSubscriptions("test-queue", subjects, func(*nats.Msg) {})
			end := func() { testwait.Returns(t, "End to return", func() { subscriptions.End(over) }) }
			sends := 0
			client.beforeCoreSendFlush = func() {
				if sends++; sends == row.duringSend {
					end()
				}
			}
			require.NoError(t, subscriptions.Renew())
			if row.duringSend == 0 {
				for _, subject := range subjects {
					require.Len(t, testnats.Subscriptions(t, conn, subject), 1, "control: the subscriptions to %s before End", subject)
				}
				end()
			}
			require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
			for _, subject := range subjects {
				require.Empty(t, testnats.Subscriptions(t, conn, subject), "the subscriptions to %s after End", subject)
			}
		})
	}
}

func TestAQueueSubscriptionIsJudgedByItsOwnRefusalAlone(t *testing.T) {
	t.Parallel()
	const served, foreign = "envoy.queue.served", "envoy.queue.foreign"
	for _, row := range []struct {
		name           string
		granted        []string
		foreignErrors  int
		sends          int
		refusedSubject string
	}{
		{name: "granted, and one error of another subject", granted: []string{served}, foreignErrors: 1, sends: 2},
		{name: "refused, and an error of another subject hides it", foreignErrors: 1, sends: 2, refusedSubject: served},
		{name: "granted, and an error of another subject at each try", granted: []string{served}, foreignErrors: queueSendTries, sends: queueSendTries, refusedSubject: foreign},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := testnats.StartGrantedAnonymously(t, testnats.Grant{
				Publish:   testnats.GrantRules{Allow: []string{">"}},
				Subscribe: testnats.GrantRules{Allow: append(row.granted, "_INBOX.>")},
			})
			conn := testnats.Connect(t, server.URL())
			t.Cleanup(conn.Close)
			client := &Client{name: t.Name()}
			t.Cleanup(func() { forgetClient(client) })
			require.NoError(t, client.install(conn, false, true))
			sends := 0
			client.beforeCoreSendFlush = func() {
				if sends++; sends > row.foreignErrors {
					return
				}
				if _, err := conn.SubscribeSync(foreign); err != nil {
					t.Errorf("send the other subscription: %v", err)
				}
			}
			subscriptions := client.QueueSubscriptions("test-queue", []string{served}, func(msg *nats.Msg) { _ = msg.Respond(nil) })

			err := subscriptions.Renew()
			require.Equal(t, row.sends, sends, "the sends of one Renew, which answered %v", err)
			if row.refusedSubject != "" {
				require.ErrorContains(t, err, `subscribe to "`+served+`"`)
				require.ErrorContains(t, err, `Permissions Violation for Subscription to "`+row.refusedSubject+`"`)
				require.False(t, subscriptions.Stand())
				err = subscriptions.Renew()
			}
			if row.granted == nil {
				require.ErrorContains(t, err, `Permissions Violation for Subscription to "`+served+`"`)
				return
			}
			require.NoError(t, err)
			require.True(t, subscriptions.Stand())
			_, err = conn.RequestWithContext(testnats.Context(t), served, nil)
			require.NoError(t, err)
		})
	}
}
