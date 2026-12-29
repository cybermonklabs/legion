// Package addressedtest proves what a reader with a delivery address of its own does with stored messages.
package addressedtest

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// Reader stores empty messages with the headers of the server's own requests for the reader
// that subscribe starts under grant. Each must reach the handler, stay unconfirmed until the handler
// confirms it, and make the reader publish nothing.
func Reader(t *testing.T, grant natsgrant.Permissions, consumer string, subscribe func(*bus.Client, nats.MsgHandler) (*nats.Subscription, error)) {
	t.Helper()
	const output, flow, fence = "example.addressed.output", "$JS.FC.example.addressed.token", "example.addressed.fence"
	seed, key := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: key, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: append(grant.Publish, output, flow), Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: nats.MemoryStorage})
	require.NoError(t, err)
	published := make(chan *nats.Msg, 16)
	for _, subject := range []string{output, flow, fence} {
		_, err := admin.ChanSubscribe(subject, published)
		require.NoError(t, err)
	}
	require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
	reader, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReplicas(1))
	require.NoError(t, err)
	t.Cleanup(func() { bustest.Close(t, reader) })
	handled := make(chan *nats.Msg, 16)
	sub, err := subscribe(reader, func(msg *nats.Msg) { handled <- msg })
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	store := func(header nats.Header, body string) {
		t.Helper()
		_, err := js.PublishMsg(&nats.Msg{Subject: "notifications.legion.example.state", Header: header, Data: []byte(body)})
		require.NoError(t, err)
	}
	store(nil, "waiting")
	waiting := testwait.Receive(t, "the message that waits for its confirmation", handled)
	for _, row := range []struct{ name, description, stalled string }{
		{"status", "", ""},
		{"stalled on a subject", "Idle Heartbeat", output},
		{"stalled on a waiting message's confirmation", "Idle Heartbeat", waiting.Reply},
		{"stalled on a flow control subject", "Idle Heartbeat", flow},
		{"flow control", "FlowControl Request", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := nats.Header{"Status": {"100"}, "Description": {row.description}, "Nats-Consumer-Stalled": {row.stalled}}
			store(header, "")
			store(nil, row.name)
			first := testwait.Receive(t, "the stored message", handled)
			through := make(chan struct{})
			require.NoError(t, reader.Connection().Barrier(func() { close(through) }))
			testwait.Receive(t, "the reader's callbacks so far", through)
			require.NoError(t, reader.Connection().FlushWithContext(testnats.Context(t)))
			require.NoError(t, admin.Publish(fence, nil))
			if seen := testwait.Receive(t, "the fence", published); seen.Subject != fence {
				t.Errorf("the reader published on %s, which only the stored message names", seen.Subject)
				testwait.Receive(t, "the fence behind it", published)
			}
			require.Equal(t, "100", first.Header.Get("Status"), "the handler got the next message, %q, instead of the stored one", first.Data)
			next := testwait.Receive(t, "the message after it", handled)
			require.Equal(t, row.name, string(next.Data))
			info, err := js.ConsumerInfo(bus.Stream, consumer)
			require.NoError(t, err)
			require.Equal(t, 3, info.NumAckPending, "no handler has confirmed the waiting message or these two")
			require.NoError(t, first.AckSync(nats.Context(testnats.Context(t))))
			require.NoError(t, next.AckSync(nats.Context(testnats.Context(t))))
			info, err = js.ConsumerInfo(bus.Stream, consumer)
			require.NoError(t, err)
			require.Equal(t, 1, info.NumAckPending, "only the waiting message is still unconfirmed")
		})
	}
}
