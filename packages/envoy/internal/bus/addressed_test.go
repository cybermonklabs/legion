package bus_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnAddressedReaderKeepsServerFlowing(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	const consumer, subject, count = "addressed-flow", "notifications.legion.example.state", 80
	config := nats.ConsumerConfig{Durable: consumer, DeliverSubject: client.Connection().NewInbox(), FilterSubject: subject, AckPolicy: nats.AckExplicitPolicy, FlowControl: true, Heartbeat: 100 * time.Millisecond, MaxAckPending: 256}
	_, err = client.JS().AddConsumer(bus.Stream, &config)
	require.NoError(t, err)
	body := bytes.Repeat([]byte("x"), 64<<10)
	for index := range count {
		body[0] = byte(index)
		_, err := client.JS().Publish(subject, body)
		require.NoError(t, err)
	}
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	responses, err := admin.SubscribeSync("$JS.FC.>")
	require.NoError(t, err)
	require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
	handled := make(chan *nats.Msg, count)
	_, err = client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer, FilterSubject: subject}, func(msg *nats.Msg) { handled <- msg; _ = msg.Ack() })
	require.NoError(t, err)
	for index := range count {
		msg := testwait.Receive(t, fmt.Sprintf("stored message %d beyond the flow window", index+1), handled)
		require.Equal(t, byte(index), msg.Data[0])
	}
	response, err := responses.NextMsgWithContext(testnats.Context(t))
	require.NoError(t, err)
	require.Empty(t, response.Data)
	t.Logf("handled %d messages (%d bytes), including beyond the server's first flow window", count, count*len(body))
}

func TestAnAddressedReaderAnswersNoMessageButTheServersRequests(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	const consumer, subject, output = "addressed-control", "notifications.legion.example.state", "example.addressed.output"
	const another, foreign = "addressed-another", "notifications.legion.another.state"
	config := nats.ConsumerConfig{Durable: consumer, DeliverSubject: client.Connection().NewInbox(), FilterSubject: subject, AckPolicy: nats.AckExplicitPolicy}
	_, err = client.JS().AddConsumer(bus.Stream, &config)
	require.NoError(t, err)
	handled := make(chan *nats.Msg, 8)
	_, err = client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer, FilterSubject: subject}, func(msg *nats.Msg) { handled <- msg })
	require.NoError(t, err)
	require.NoError(t, client.Connection().FlushWithContext(testnats.Context(t)))
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	const flow = "$JS.FC.example.other.token"
	owns := []string{"$JS.FC." + bus.Stream + "." + consumer + ".token", "$JS.FC._.accounthash." + bus.Stream + "." + consumer + ".token"}
	observed := make(chan *nats.Msg, 8)
	for _, subject := range []string{output, "$JS.FC.>"} {
		_, err := admin.ChanSubscribe(subject, observed)
		require.NoError(t, err)
	}
	require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
	for _, row := range []struct{ description, reply, stalled string }{
		{"Idle Heartbeat", "", output},
		{"FlowControl Request", output, ""},
		{"Idle Heartbeat", "", flow},
		{"", "", owns[0]},
		{"FlowControl Request", "", owns[0]},
		{"Idle Heartbeat", "", "$JS.FC." + bus.Stream + "." + consumer + ".two words"},
		{"Idle Heartbeat", "", "$JS.FC.KV_envoy_webhook_redelivery.accounthash." + bus.Stream + "." + consumer + ".token"},
		{"Idle Heartbeat", "", "$JS.FC." + bus.Stream + "." + consumer + "." + strings.Repeat("t", 8<<10)},
	} {
		require.NoError(t, admin.PublishMsg(&nats.Msg{Subject: config.DeliverSubject, Reply: row.reply, Header: nats.Header{"Status": {"100"}, "Description": {row.description}, "Nats-Consumer-Stalled": {row.stalled}}}))
	}
	require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
	config.Durable, config.FilterSubject = another, foreign
	_, err = client.JS().AddConsumer(bus.Stream, &config)
	require.NoError(t, err)
	_, err = client.JS().PublishMsg(&nats.Msg{Subject: foreign, Header: nats.Header{"Status": {"100"}, "Description": {"Idle Heartbeat"}, "Nats-Consumer-Stalled": {flow}}})
	require.NoError(t, err)
	testwait.Until(t, "the other consumer to deliver its message to the reader's address", func() (string, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, another)
		return fmt.Sprintf("%+v %v", info, err), err == nil && info.Delivered.Consumer == 1
	})
	_, err = client.JS().Publish(subject, []byte("next"))
	require.NoError(t, err)
	next := testwait.Receive(t, "the reader's own message", handled)
	require.Equal(t, "next", string(next.Data), "the first message that the handler got")
	require.NoError(t, client.Connection().FlushWithContext(testnats.Context(t)))
	require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
	var published []string
	for len(observed) > 0 {
		published = append(published, (<-observed).Subject)
	}
	require.Empty(t, published, "what the reader published for messages that the server did not send for itself")
	info, err := client.JS().ConsumerInfo(bus.Stream, another)
	require.NoError(t, err)
	require.Equal(t, 1, info.NumAckPending, "the other consumer's message stays unconfirmed")

	for _, own := range owns {
		require.NoError(t, admin.PublishMsg(&nats.Msg{Subject: config.DeliverSubject, Header: nats.Header{"Status": {"100"}, "Description": {"Idle Heartbeat"}, "Nats-Consumer-Stalled": {own}}}))
		require.Equal(t, own, testwait.Receive(t, "the answer to a heartbeat that says the consumer waits", observed).Subject)
	}
}
