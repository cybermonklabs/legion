package bus_test

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnotherQueueGroupOnAHeldSubjectIsRefused(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	const held, queue = "notifications.role.held", "held-queue"
	received := make(chan string, 4)
	first, err := client.SubscribeCore(held, func(msg *nats.Msg) { received <- string(msg.Data) }, queue)
	if err != nil {
		t.Fatalf("subscribe %s: %v", held, err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	if _, err := client.SubscribeCore(held, func(*nats.Msg) {}, "other-queue"); !errors.Is(err, bus.ErrSubscriptionHeld) {
		t.Fatalf("subscribe %s in another queue group = %v, want ErrSubscriptionHeld", held, err)
	}
	if !first.IsValid() {
		t.Fatal("the refused registration unsubscribed the held subscription")
	}
	if err := publisher.Publish(held, []byte("still held")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if got := testwait.Receive(t, "the held subscription to deliver after the refused registration", received); got != "still held" {
		t.Fatalf("received %q, want the held subscription's message", got)
	}

	replacement, err := client.SubscribeCore(held, func(*nats.Msg) {}, queue)
	if err != nil {
		t.Fatalf("subscribe %s again: %v", held, err)
	}
	if first.IsValid() {
		t.Fatal("re-registering the held subject left the previous handle subscribed")
	}
	if !replacement.IsValid() {
		t.Fatal("re-registering the held subject did not install the replacement")
	}
}

func TestCoreSubscriptionsToDifferentSubjectsEachDeliver(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	for _, subject := range []string{"roles.send", "roles.read"} {
		taken := make(chan string, 1)
		if _, err := client.SubscribeCore(subject, func(msg *nats.Msg) { taken <- msg.Subject }, "listeners"); err != nil {
			t.Fatalf("subscribe %s: %v", subject, err)
		}
		if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		if err := publisher.Publish(subject, nil); err != nil {
			t.Fatal(err)
		}
		if got := testwait.Receive(t, subject+" to deliver", taken); got != subject {
			t.Fatalf("received %q, want %q", got, subject)
		}
	}
}
