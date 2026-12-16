package bus_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A client's Drain stops the client first (its stop channel closes) and then lets the work still in
// hand finish over its connection, which stays connected until the drain's own close: a delivery
// still in its handler publishes its forward and makes its requests, since a live connection serves
// even a stopped client (ensureConnWithContext), and the drain hooks end the KV watchers with
// requests of their own while the connection still carries them (AddDrainHook). A request made in
// that span is answered over the live connection. Each form here is made from a drain hook, once the
// client has stopped and while its connection is connected: a legacy JetStream context's call (a
// generic watched call, watchedRequest, whose early signals include the client's stop), the same
// call through BoundedOnConnection, the same call through RequestOnConnection (a connection watch's
// bound), and a core request (RequestCore, the confirmed form's watch). Each must answer the
// server's reply: the stream's info, or the responder's message. A watch that ends at the client's
// stop channel ends each of them at once with nats.ErrConnectionClosed, while the connection is live
// and the server answers: the drain then ends its KV watchers' consumers and its deliveries'
// forwards with a failure where they had the server's answer.
func TestARequestMadeWhileTheClientDrainsIsAnsweredOverItsLiveConnection(t *testing.T) {
	t.Parallel()
	const subject = "drain.requests.core"
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), bus.WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	responder := testnats.Connect(t, uri)
	if _, err := responder.Subscribe(subject, func(m *natsgo.Msg) { _ = m.Respond([]byte("answered")) }); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder's subscription: %v", err)
	}
	type answer struct {
		form      string
		connected bool
		answered  bool
		err       error
	}
	answers := make(chan answer, 4)
	client.AddDrainHook(func(ctx context.Context) {
		streamInfo := func(ctx context.Context) (*natsgo.StreamInfo, error) {
			return client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
		}
		forms := []struct {
			name string
			call func() (bool, error)
		}{
			{"a legacy JetStream context's call", func() (bool, error) {
				info, err := streamInfo(ctx)
				return info != nil && info.Config.Name == bus.Stream, err
			}},
			{"a call BoundedOnConnection waits for", func() (bool, error) {
				info, answered, err := bus.BoundedOnConnection(ctx, client, func() (*natsgo.StreamInfo, error) { return streamInfo(ctx) })
				return answered && info != nil && info.Config.Name == bus.Stream, err
			}},
			{"a request RequestOnConnection makes", func() (bool, error) {
				info, err := bus.RequestOnConnection(ctx, client, streamInfo)
				return info != nil && info.Config.Name == bus.Stream, err
			}},
			{"a core request (RequestCore)", func() (bool, error) {
				msg, err := client.RequestCore(ctx, subject, client.Connection().NewInbox(), nil)
				return msg != nil && string(msg.Data) == "answered", err
			}},
		}
		for _, form := range forms {
			connected := client.Connection().IsConnected()
			answered, err := form.call()
			answers <- answer{form: form.name, connected: connected, answered: answered, err: err}
		}
	})
	if err := client.Drain(10 * time.Second); err != nil {
		t.Fatalf("drain: %v", err)
	}
	close(answers)
	made := 0
	for got := range answers {
		made++
		if !got.connected {
			t.Fatalf("control: %s was made while the client's connection was not connected; the hook must run while the drain still carries requests", got.form)
		}
		if got.err != nil || !got.answered {
			t.Errorf("%s made while the client drains answered %v (reply taken: %v); want the server's reply over the live connection, not an answer of the client's stop", got.form, got.err, got.answered)
		}
	}
	if made != 4 {
		t.Fatalf("the drain hook made %d requests, want 4", made)
	}
}
