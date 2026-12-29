package bus_test

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnotherSubscriptionOnOneTransportIsRefused(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	publisher, err := nats.Connect(uri)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)

	const held = "notifications.role.held"
	for _, refused := range []struct {
		name         string
		queue        string
		otherSubject string
		otherQueue   string
	}{
		{name: "another queue group", queue: "held-queue", otherSubject: held, otherQueue: "other-queue"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			client, err := bus.Connect([]string{uri})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			subscribe := func(subject, queue string, handler nats.MsgHandler) (*nats.Subscription, error) {
				if queue == "" {
					return client.SubscribeCore(subject, handler)
				}
				return client.SubscribeCore(subject, handler, queue)
			}

			received := make(chan string, 4)
			first, err := subscribe(held, refused.queue, func(msg *nats.Msg) { received <- string(msg.Data) })
			if err != nil {
				t.Fatalf("subscribe %s: %v", held, err)
			}
			if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the subscription: %v", err)
			}
			if _, err := subscribe(refused.otherSubject, refused.otherQueue, func(*nats.Msg) {}); !errors.Is(err, bus.ErrSubscriptionHeld) {
				t.Fatalf("subscribe %s (queue %q) beside %s (queue %q) = %v, want ErrSubscriptionHeld",
					refused.otherSubject, refused.otherQueue, held, refused.queue, err)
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

			replacement, err := subscribe(held, refused.queue, func(*nats.Msg) {})
			if err != nil {
				t.Fatalf("subscribe %s again: %v", held, err)
			}
			if first.IsValid() {
				t.Fatal("re-registering the held subject left the previous handle subscribed")
			}
			if !replacement.IsValid() {
				t.Fatal("re-registering the held subject did not install the replacement")
			}
		})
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
