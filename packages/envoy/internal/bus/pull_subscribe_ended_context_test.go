package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pull subscription whose context has ended by the moment its call would start is not made:
// namedRequests.PullSubscribe answers that end with nothing sent and no subscription. nats.go's own
// PullSubscribe makes its lookup on no context of the caller's and subscribes all the same, then
// unsubscribes only on a goroutine of its own (nats.go@v1.55.0 js.go:1834, :1946, :2072-2077), so
// the call would send the lookup and answer a subscription being closed. Each row is one way the
// call is made, both on the caller's goroutine: on a connection a bus client owns (Client.JS),
// where watchedRequest makes a call whose context has ended at once, and on one no client owns
// (JetStreamOn), where watchedBy makes every call so. The check inside the call refuses it on both.
//
// A monitor subscribes to every subject before the call. Once the call has answered, the reader's
// connection publishes a marker and flushes, and the monitor must reach the marker with no lookup
// of the durable before it: the server hands one connection's messages on in the order it read
// them, so a lookup the call sent would come first. nats.go subscribes only once its lookup has
// answered, so no lookup is no subscription too; on the connection no client owns, where nothing
// else subscribes, the connection's count of subscriptions is read as well.
//
// The control is the same call with a live context, which binds. The negative control,
// PullSubscribe's call without its check of the context, fails at "answered a subscription".
func TestAPullSubscribeWithAnEndedContextSendsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		owned bool
	}{
		{"a connection a bus client owns", true},
		{"a connection no bus client owns", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const stream, durable, subject, marker = "PULL_ENDED", "pull-ended", "pull.ended.events", "pull.ended.marker"
			_, url := testnats.Start(t)
			admin := testnats.Connect(t, url)
			t.Cleanup(admin.Close)
			adminJS, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := adminJS.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{subject}}); err != nil {
				t.Fatalf("create the stream: %v", err)
			}
			if _, err := adminJS.AddConsumer(stream, &nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy}); err != nil {
				t.Fatalf("create the durable: %v", err)
			}
			var conn *nats.Conn
			var js nats.JetStreamContext
			if row.owned {
				client, err := Connect([]string{url}, answered(t)...)
				if err != nil {
					t.Fatalf("connect the reader's bus client: %v", err)
				}
				t.Cleanup(client.Close)
				conn, js = client.Connection(), client.JS()
			} else {
				conn = testnats.Connect(t, url)
				t.Cleanup(conn.Close)
				if js, err = JetStreamOn(conn, testnats.MaxWait(t)); err != nil {
					t.Fatal(err)
				}
			}
			monitor := testnats.Connect(t, url)
			t.Cleanup(monitor.Close)
			seen, err := monitor.SubscribeSync(">")
			if err != nil {
				t.Fatalf("subscribe the monitor: %v", err)
			}
			if err := monitor.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the monitor's subscription: %v", err)
			}
			before := conn.NumSubscriptions()

			ended, cancel := context.WithCancel(context.Background())
			cancel()
			type answer struct {
				sub *nats.Subscription
				err error
			}
			answers := make(chan answer, 1)
			go func() {
				sub, err := js.PullSubscribe(subject, "", nats.Bind(stream, durable), nats.Context(ended))
				answers <- answer{sub, err}
			}()
			got := testwait.Receive(t, "PullSubscribe under an ended context to answer", answers)
			if got.sub != nil {
				_ = got.sub.Unsubscribe()
				t.Fatalf("PullSubscribe under an ended context answered a subscription and %v, want the context's end and none", got.err)
			}
			if !errors.Is(got.err, context.Canceled) {
				t.Fatalf("PullSubscribe under an ended context answered %v, want %v", got.err, context.Canceled)
			}

			if err := conn.Publish(marker, nil); err != nil {
				t.Fatalf("publish the marker: %v", err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the marker: %v", err)
			}
			lookup := "$JS.API.CONSUMER.INFO." + stream + "." + durable
			for {
				msg, err := seen.NextMsgWithContext(testnats.Context(t))
				if err != nil {
					t.Fatalf("the monitor read no marker: %v", err)
				}
				if msg.Subject == lookup {
					t.Fatalf("the reader's connection sent %s under an ended context", lookup)
				}
				if msg.Subject == marker {
					break
				}
			}
			if !row.owned {
				if got := conn.NumSubscriptions(); got != before {
					t.Fatalf("the reader's connection holds %d subscriptions after the call, want the %d it held before", got, before)
				}
			}

			live, err := js.PullSubscribe(subject, "", nats.Bind(stream, durable), nats.Context(testnats.Context(t)))
			if err != nil {
				t.Fatalf("control: PullSubscribe under a live context: %v", err)
			}
			if err := live.Unsubscribe(); err != nil {
				t.Fatalf("control: unsubscribe the live subscription: %v", err)
			}
		})
	}
}
