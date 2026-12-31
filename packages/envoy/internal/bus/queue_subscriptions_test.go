//go:build testhooks

package bus

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/goroutinetest"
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

func queueClient(t *testing.T, granted ...string) (*Client, *nats.Conn) {
	t.Helper()
	client := connectRefused(t, testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: append(granted, "_INBOX.>")},
	})
	return client, client.Connection()
}

func TestAQueueSubscriptionIsJudgedByItsOwnRefusalAlone(t *testing.T) {
	t.Parallel()
	const served = "envoy.queue.served"
	for _, row := range []struct {
		name    string
		granted []string
	}{
		{name: "granted before an error of another subject", granted: []string{served}},
		{name: "refused before an error of another subject"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, conn := queueClient(t, row.granted...)
			sends := 0
			client.beforeCoreSendFlush = func() {
				sends++
				if _, err := conn.SubscribeSync("envoy.queue.foreign"); err != nil {
					t.Errorf("send the other subscription: %v", err)
				}
			}
			subscriptions := client.QueueSubscriptions("test-queue", []string{served}, func(msg *nats.Msg) { _ = msg.Respond(nil) })

			err := subscriptions.Renew()
			require.Equal(t, 1, sends, "the sends of one Renew, which answered %v", err)
			if row.granted == nil {
				require.ErrorContains(t, err, `subscribe to "`+served+`"`)
				require.ErrorContains(t, err, `Permissions Violation for Subscription to "`+served+`"`, "the renewal does not name its own refusal")
				require.False(t, subscriptions.Stand())
				return
			}
			require.NoError(t, err)
			require.True(t, subscriptions.Stand())
			_, err = conn.RequestWithContext(testnats.Context(t), served, nil)
			require.NoError(t, err)
		})
	}
}

func TestAQueueSubscriptionEndsByItsOwnRefusalBeforeItIsKept(t *testing.T) {
	t.Parallel()
	const served = "envoy.queue.served"
	t.Run("its own right was revoked", func(t *testing.T) {
		t.Parallel()
		client, conn := queueClient(t, served)
		requireRevokedBeforeKept(t, client, conn, served)
	})
	t.Run("another met the limit", func(t *testing.T) {
		t.Parallel()
		client, conn := queueClient(t, served)
		subscriptions, err := renewWithALateError(t, client, conn, served, nats.ErrMaxSubscriptionsExceeded)
		require.NoError(t, err, "another subscription's limit ended a granted one")
		require.True(t, subscriptions.Stand(), "another subscription's limit ended a granted one")
	})
}

func renewWithALateError(t *testing.T, client *Client, conn *nats.Conn, served string, late error) (*QueueSubscriptions, error) {
	t.Helper()
	subscriptions := client.QueueSubscriptions("test-queue", []string{served}, func(*nats.Msg) {})
	judging := make(chan struct{})
	client.afterCoreSendFlush = func() {
		subscriptions.mu.Lock()
		close(judging)
	}
	ids, renewed := make(chan uint64, 1), make(chan error, 1)
	go func() {
		ids <- goroutinetest.ID()
		renewed <- subscriptions.Renew()
	}()
	renewing := testwait.Receive(t, "the renewal to start", ids)
	testwait.Receive(t, "the renewal to begin its judgement", judging)
	settle := sync.OnceFunc(subscriptions.mu.Unlock)
	t.Cleanup(settle)
	testwait.Until(t, "the renewal to wait for the subscriptions' lock behind its judgement", func() (string, bool) {
		trace, _ := goroutinetest.Trace(renewing)
		return trace, strings.Contains(trace, ".(*QueueSubscriptions).keep(")
	})
	client.heard.hear(conn, late)
	settle()
	return subscriptions, testwait.Receive(t, "the renewal to end", renewed)
}

func requireRevokedBeforeKept(t *testing.T, client *Client, conn *nats.Conn, served string) {
	t.Helper()
	subscriptions, err := renewWithALateError(t, client, conn, served, revokedSubscription(served))
	require.False(t, subscriptions.Stand(), "a subscription stands that the server ended before it was kept; the renewal answered %v", err)
	require.ErrorContains(t, err, `Permissions Violation for Subscription to "`+served+`"`)
}

func revokedSubscription(served string) error {
	return fmt.Errorf(`%w: Permissions Violation for Subscription to %q (sid "1")`, nats.ErrPermissionViolation, served)
}
