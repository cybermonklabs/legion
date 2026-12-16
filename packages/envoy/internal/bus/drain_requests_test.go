package bus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A client's Drain stops the client first (its stop channel closes) and then lets the work still in
// hand finish over its connection, which stays connected until the drain's own close: a delivery
// still in its handler publishes its forward and makes its requests, since a live connection serves
// even a stopped client (ensureConnWithContext), and the drain hooks end the KV watchers with
// requests of their own while the connection still carries them (AddDrainHook). A request made in
// that span is answered over the live connection. Each form here is made from a drain hook, once the
// client has stopped and while its connection is connected: a call BoundedOnConnection waits for
// (its early signals, boundedBeside), a request RequestOnConnection makes (a connection watch's
// bound), and a core request (RequestCore, the confirmed form's watch), each of which follows the
// client it is handed, and a legacy JetStream context's call, which the drain makes with no watch
// (the stop took the client out of the registry of live clients, so nothing owns the connection for
// watchedRequest). Each must answer the server's reply: the stream's info, or the responder's
// message. A watch that ends at the client's stop channel, which Drain closes before it lets that
// work run, ends the first three at once with nats.ErrConnectionClosed, while the connection is live
// and the server answers: the drain would then end its KV watchers' consumers and its deliveries'
// forwards with a failure where they had the server's answer. The watches end at the owner's close
// of the connection instead (Client.connClosing).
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

// The other side of the row above: a request made from a drain hook over the live connection, whose
// reply the server's answer never brings back (the hold withholds it), and whose connection then
// drops with every reconnect refused, ends at the drop with the answer of a stopped client
// (lostOrClosed: nats.ErrConnectionClosed), while its own context still runs and the connection is
// still down. The request runs under a context of its own, as a delivery's forward does: the hooks'
// shared context ends at the drop itself (runDrainHooks, ErrConnectionLost), which would end a
// request made under it with ctx's error whatever its watch did, so only a context the drop does not
// end shows that the watch ends the request. A watch that followed nothing once the client stopped,
// the reverse of the defect above, would leave each request waiting out that context's deadline.
// Each form is one drain of its own client, since the cut leaves the connection down for the rest of
// its drain.
func TestARequestADrainHookMakesWhoseConnectionThenDropsEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	const subject = "drain.requests.withheld"
	for _, form := range []struct {
		name    string
		prefix  string
		flushes bool
		call    func(ctx context.Context, client *bus.Client) error
	}{
		{"a call BoundedOnConnection waits for", "$JS.API.STREAM.INFO.", false, func(ctx context.Context, client *bus.Client) error {
			// A raw JetStream context of the connection's own, which no bus watch follows, so the wait
			// that ends the call is BoundedOnConnection's.
			js, err := client.Connection().JetStream()
			if err != nil {
				return err
			}
			_, _, err = bus.BoundedOnConnection(ctx, client, func() (*natsgo.StreamInfo, error) {
				return js.StreamInfo(bus.Stream, natsgo.Context(ctx))
			})
			return err
		}},
		{"a request RequestOnConnection makes", "$JS.API.STREAM.INFO.", false, func(ctx context.Context, client *bus.Client) error {
			_, err := bus.RequestOnConnection(ctx, client, func(ctx context.Context) (*natsgo.StreamInfo, error) {
				return client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
			})
			return err
		}},
		{"a core request (RequestCore)", subject, true, func(ctx context.Context, client *bus.Client) error {
			_, err := client.RequestCore(ctx, subject, client.Connection().NewInbox(), nil)
			return err
		}},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			hold := testnats.StartReplyHold(t, uri)
			// No keeper pass or subjects read sends a stream read the hold would withhold in the row's
			// place.
			client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1),
				bus.WithKeepInterval(time.Hour), bus.WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(hold.Restore)
			responder := testnats.Connect(t, uri)
			if _, err := responder.Subscribe(subject, func(m *natsgo.Msg) { _ = m.Respond([]byte("answered")) }); err != nil {
				t.Fatalf("subscribe the responder: %v", err)
			}
			if err := responder.Flush(); err != nil {
				t.Fatalf("flush the responder's subscription: %v", err)
			}
			type answer struct {
				err       error
				ctxErr    error
				connected bool
			}
			answers := make(chan answer, 1)
			// The drain's deadline, and the deadline of the request's own context: half of what the test
			// has left, so a request that waits it out answers ctx's end before the row's own wait gives up.
			drainFor := time.Minute
			if end, bounded := testwait.GiveUpAt(t); bounded {
				drainFor = time.Until(end) / 2
			}
			client.AddDrainHook(func(context.Context) {
				ctx, cancel := context.WithTimeout(context.Background(), drainFor)
				defer cancel()
				held := hold.Hold(form.prefix)
				answered := make(chan error, 1)
				go func() { answered <- form.call(ctx, client) }()
				wait := held.Withheld()
				if form.flushes {
					// A confirmed request waits for its reply only once its publish's flush is answered,
					// and a cut before that fails the flush itself: the PONG of the first flush after the
					// withheld request, forwarded, comes after the request was withheld.
					wait = held.Flushed()
				}
				select {
				case <-wait:
				case err := <-answered:
					answers <- answer{err: err, ctxErr: ctx.Err(), connected: true}
					return
				}
				hold.Cut()
				err := <-answered
				answers <- answer{err: err, ctxErr: ctx.Err(), connected: client.Connection().IsConnected()}
			})
			_ = client.Drain(drainFor)
			got := testwait.Receive(t, "the drain hook's request to answer", answers)
			if !errors.Is(got.err, natsgo.ErrConnectionClosed) || got.ctxErr != nil || got.connected {
				t.Fatalf("%s made while the client drains, its connection then dropped, answered %v with its context ended %v and the connection connected %v; want nats.ErrConnectionClosed at the drop, its context still running and the connection still down",
					form.name, got.err, got.ctxErr, got.connected)
			}
		})
	}
}
