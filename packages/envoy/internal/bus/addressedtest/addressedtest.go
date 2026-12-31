// Package addressedtest proves what a reader with a delivery address of its own does with stored messages.
package addressedtest

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// Reader stores empty messages with the headers of the server's own requests for the reader
// that start starts under grant. Each must reach the handler, stay unconfirmed until the handler
// confirms it, and make the reader publish nothing. A message at the reader's address that its
// consumer did not deliver must not reach the handler or be answered. start returns once the reader reads.
func Reader(t *testing.T, grant natsgrant.Permissions, consumer string, start func(*bus.Client, nats.MsgHandler) (stop func(), err error)) {
	t.Helper()
	const output, flow, fence = "example.addressed.output", "$JS.FC.example.addressed.token", "example.addressed.fence"
	const another = "example-another"
	const answers = "$JS.ACK." + bus.Stream + "." + another + ".>"
	seed, key := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: key, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: append(grant.Publish, output, flow, answers), Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: nats.MemoryStorage})
	require.NoError(t, err)
	published := make(chan *nats.Msg, 16)
	for _, subject := range []string{output, flow, answers, fence} {
		_, err := admin.ChanSubscribe(subject, published)
		require.NoError(t, err)
	}
	require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
	reader, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReplicas(1))
	require.NoError(t, err)
	t.Cleanup(func() { bustest.Close(t, reader) })
	handled := make(chan *nats.Msg, 16)
	stop, err := start(reader, func(msg *nats.Msg) { handled <- msg })
	require.NoError(t, err)
	t.Cleanup(stop)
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
			require.NoError(t, waiting.InProgress())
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
	info, err := js.ConsumerInfo(bus.Stream, consumer)
	require.NoError(t, err)
	address := info.Config.DeliverSubject
	unanswered := func(t *testing.T) {
		t.Helper()
		require.NoError(t, waiting.InProgress())
		store(nil, "behind it")
		require.Equal(t, "behind it", string(testwait.Receive(t, "the message behind it", handled).Data), "the handler got a message that the reader's consumer did not deliver")
		require.NoError(t, reader.Connection().FlushWithContext(testnats.Context(t)))
		require.NoError(t, admin.Publish(fence, nil))
		require.Equal(t, fence, testwait.Receive(t, "the fence", published).Subject, "the reader answered a message that its consumer did not deliver")
	}
	t.Run("delivered by no consumer", func(t *testing.T) {
		require.NoError(t, admin.PublishMsg(&nats.Msg{Subject: address, Reply: output, Data: []byte("no consumer's")}))
		require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
		unanswered(t)
	})
	t.Run("delivered by another consumer", func(t *testing.T) {
		_, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: another, DeliverSubject: address, DeliverPolicy: nats.DeliverNewPolicy, AckPolicy: nats.AckExplicitPolicy})
		require.NoError(t, err)
		store(nil, "delivered by both")
		testwait.Until(t, "the other consumer to deliver its copy", func() (int, bool) {
			info, err := js.ConsumerInfo(bus.Stream, another)
			require.NoError(t, err)
			return info.NumAckPending, info.NumAckPending == 1
		})
		own, err := testwait.Receive(t, "the copy of the reader's own consumer", handled).Metadata()
		require.NoError(t, err)
		require.Equal(t, consumer, own.Consumer)
		require.NoError(t, js.DeleteConsumer(bus.Stream, another))
		unanswered(t)
	})
}
