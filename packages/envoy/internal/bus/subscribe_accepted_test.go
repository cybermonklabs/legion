package bus_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASubscriptionIsAcceptedOnlyOnceTheServerHasTakenIt(t *testing.T) {
	t.Parallel()
	const granted, refused = "accepted.deliver", "refused.deliver"
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, granted, "_INBOX.>"), []string{"-js"}, false)
	client, err := bus.Connect([]string{uri}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	received := make(chan string, 1)
	accept := func(subject string) (*natsgo.Subscription, error) {
		return client.SubscribeAccepted(testnats.Context(t), client.Connection, subject, func() (*natsgo.Subscription, error) {
			return conn.Subscribe(subject, func(msg *natsgo.Msg) { received <- msg.Subject })
		})
	}

	for _, try := range []string{"the first try", "a second try, whose refusal reads the same"} {
		sub, err := accept(refused)
		if !errors.Is(err, bus.ErrSubscriptionRefused) || !errors.Is(err, natsgo.ErrPermissionViolation) ||
			!strings.Contains(err.Error(), `Permissions Violation for Subscription to "`+refused+`"`) {
			t.Fatalf("%s at a subject the grant refuses = %v, want ErrSubscriptionRefused with the server's words", try, err)
		}
		if sub == nil || !sub.IsValid() {
			t.Fatalf("%s: nats.go dropped the refused subscription; the row proves nothing about a refusal it keeps valid", try)
		}
		if err := sub.Unsubscribe(); err != nil {
			t.Fatalf("%s: end the refused subscription: %v", try, err)
		}
	}

	if _, err := accept(granted); err != nil {
		t.Fatalf("a granted subject after the refusals = %v, want it accepted: the connection's last error is an older one", err)
	}
	if err := conn.Publish(granted, nil); err != nil {
		t.Fatalf("publish the granted subject: %v", err)
	}
	if got := testwait.Receive(t, "the granted subscription to deliver", received); got != granted {
		t.Fatalf("the granted subscription delivered %q, want %q", got, granted)
	}

	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.SubscribeAccepted(ended, client.Connection, granted, func() (*natsgo.Subscription, error) {
		return conn.SubscribeSync(granted)
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a subscription whose caller has ended = %v, want the caller's context.Canceled and no proof", err)
	}
}

func TestSubscribeRepliesNamesTheServersRefusal(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>"), []string{"-js"}, false)
	consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	if err := consumers.SubscribeReplies("replies.outside.the.grant.>", func(*natsgo.Msg) {}); !errors.Is(err, bus.ErrSubscriptionRefused) {
		t.Fatalf("SubscribeReplies outside the grant = %v, want ErrSubscriptionRefused", err)
	}
}
