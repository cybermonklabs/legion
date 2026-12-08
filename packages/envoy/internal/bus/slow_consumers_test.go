package bus_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// A client counts each slow consumer its connection reports: a core subscription narrowed to one
// pending message, its handler held, falls behind at the third message.
func TestClientCountsSlowConsumers(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	const topic = "notifications.team.slow"
	sub, err := client.SubscribeCore(topic, func(*natsgo.Msg) { <-release })
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := sub.SetPendingLimits(1, -1); err != nil {
		t.Fatalf("narrow the pending limits: %v", err)
	}
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	for range 3 {
		if err := publisher.Publish(topic, []byte("{}")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	if err := publisher.Flush(); err != nil {
		t.Fatalf("flush the publishes: %v", err)
	}
	waitFor(t, "the client to count the slow consumer", func() bool { return client.SlowConsumers() == 1 })
}
