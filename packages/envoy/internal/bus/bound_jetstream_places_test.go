package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the answer must fit within heldBound and heldMargin while the lock is held.
func TestALegacyJetStreamReadNamesItsContextEndDuringAHeldHandshake(t *testing.T) {
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	js, err := JetStreamOn(conn)
	if err != nil {
		t.Fatal(err)
	}
	named := "bus: " + ErrReconnecting.Error()
	rows := []heldRow{
		atBound("named request", named, func(ctx context.Context) error {
			_, err := js.StreamInfo(Stream, nats.Context(ctx))
			return err
		}),
		atBound("refusal-reading request", named, func(ctx context.Context) error {
			_, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
			return err
		}),
	}
	hold.HoldReconnect(t, conn)
	answerByName(t, hold, conn, rows)
	releaseUntilConnected(t, hold, conn)
}

// If this test fails because it is brittle, delete it.
func TestALegacyJetStreamWrapperRequestEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		call          func(context.Context, nats.JetStreamContext) error
	}{
		{"StreamInfo", jsAPI("STREAM.INFO", Stream), func(ctx context.Context, js nats.JetStreamContext) error {
			_, err := js.StreamInfo(Stream, nats.Context(ctx))
			return err
		}},
		{"ConsumerInfo", jsAPI("CONSUMER.INFO", Stream, "withheld"), func(_ context.Context, js nats.JetStreamContext) error {
			_, err := js.ConsumerInfo(Stream, "withheld")
			return err
		}},
		{"Publish", contracts.LegacyAgentSubject("ses_wrapper_publish"), func(ctx context.Context, js nats.JetStreamContext) error {
			_, err := js.Publish(contracts.LegacyAgentSubject("ses_wrapper_publish"), []byte("stored"), nats.Context(ctx))
			return err
		}},
	} {
		for _, refusals := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refusals=%t", row.name, refusals), func(t *testing.T) {
				client, proxy, arrived := jetStreamPlaceClient(t, row.subject)
				js, err := JetStreamOn(client.Connection(), nats.MaxWait(ownWait(t)))
				if err != nil {
					t.Fatal(err)
				}
				if refusals {
					js = client.readsOwnRefusals(client.Connection(), js)
				}
				proxy.FreezeServerReplies()
				answers := answerOnOwnWait(t, client.Connection(), func(ctx context.Context) error { return row.call(ctx, js) })
				awaitJetStreamPlaceSend(t, answers, arrived, "the request to reach the server while its reply is frozen")
				requireJetStreamPlaceLoss(t, proxy, "the request", answers)
			})
		}
	}
}

type watchHold struct {
	armed            atomic.Bool
	reached, release chan struct{}
	hold, let        sync.Once
}

func newWatchHold() *watchHold {
	return &watchHold{reached: make(chan struct{}), release: make(chan struct{})}
}

func (h *watchHold) option() ConnectOption {
	return clientOption(func(o *connectOpts) { o.jetStreamWatchTaken = h.held })
}

func (h *watchHold) held() {
	if !h.armed.Load() {
		return
	}
	h.hold.Do(func() {
		close(h.reached)
		<-h.release
	})
}

func (h *watchHold) letGo() { h.let.Do(func() { close(h.release) }) }

func watchHeldClient(t *testing.T, hold *watchHold) (*Client, *testnats.Proxy) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, answered(t, WithReplicas(1),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour), hold.option())...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(proxy.Restore)
	t.Cleanup(hold.letGo)
	return client, proxy
}

func dropUnderTheHold(t *testing.T, client *Client, proxy *testnats.Proxy, hold *watchHold) {
	t.Helper()
	testwait.Receive(t, "the goroutine beside the call to read the connection connected and reach its hold", hold.reached)
	life := followedLife(client.Connection())
	if life == nil {
		t.Fatal("control: nothing follows the connection at the hold, though the call took its life before it began")
	}
	changed := client.ConnectionChanged()
	proxy.Cut()
	testwait.Receive(t, "the life the connection had at the hold to end at the drop", life)
	testwait.Receive(t, "the client's connection event for the drop", changed)
	hold.letGo()
}

func TestAFirstWatchedRequestWhoseWatchIsTakenAfterTheDropIsLostAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		forgotten bool
	}{
		{"the client's install follows the connection", false},
		{"nothing follows the connection yet", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := newWatchHold()
			subject := contracts.LegacyAgentSubject("ses_first_watched")
			client, proxy := watchHeldClient(t, hold)
			arrived := jetStreamPlaceArrivals(t, testnats.URL(t), subject)
			conn := client.Connection()
			if follows := followsOf(conn); follows != 1 {
				t.Fatalf("control: the client's install followed its connection %d times before its first watched request, want 1", follows)
			}
			if row.forgotten {
				forgetLife(conn)
			}
			js, err := JetStreamOn(conn)
			if err != nil {
				t.Fatal(err)
			}
			proxy.FreezeServerReplies()
			hold.armed.Store(true)
			answered := testnats.AnswerOn(t, conn, func(ctx context.Context) error {
				_, err := js.Publish(subject, []byte("stored"), nats.Context(ctx))
				return err
			}, nil)
			awaitJetStreamPlaceSend(t, answered, arrived, "the publish to reach the server while its reply is frozen")
			dropUnderTheHold(t, client, proxy, hold)
			got := testwait.Receive(t, "the publish's answer", answered)
			if !errors.Is(got.Err, ErrRequestLostWithConnection) {
				t.Fatalf("the connection's first watched request answered %v, want ErrRequestLostWithConnection", got.Err)
			}
			if conn.IsConnected() {
				t.Error("the loss answered only after the connection was back, want it still down")
			}
		})
	}
}

type boundedOnAnswer struct {
	answered bool
	err      error
}

// A call BoundedOn or BoundedOnConnection waits for is lost at a drop after its send even when the
// goroutine beside it takes the connection's watch only after the drop: that watch's life began
// after the drop and never ends while the link is cut, so the call is waited for beside the life
// its caller took before the call began (boundedBeside, watchBefore). The row holds the goroutine
// beside the call as it is about to take the watch, once the call's request has reached the server,
// which never answers it, and cuts the link (dropUnderTheHold). The call must answer
// ErrRequestLostWithConnection, unanswered, with the connection still down, not the test's
// deadline.
//
// The control for each row is a wait that takes no life before the call: the watch it takes
// follows the life the drop began, and the call waits out the test's deadline (testwait.Context).
func TestACallBoundedOnWhoseWatchIsTakenAfterTheDropIsLostAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		wait func(ctx context.Context, client *Client, kv KeyValue, call func() (*nats.Msg, error)) (*nats.Msg, bool, error)
	}{
		{"BoundedOn", func(ctx context.Context, _ *Client, kv KeyValue, call func() (*nats.Msg, error)) (*nats.Msg, bool, error) {
			return BoundedOn(ctx, kv, call)
		}},
		{"BoundedOnConnection", func(ctx context.Context, client *Client, _ KeyValue, call func() (*nats.Msg, error)) (*nats.Msg, bool, error) {
			return BoundedOnConnection(ctx, client, call)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := newWatchHold()
			subject := "test.bounded_beside.unanswered." + row.name
			client, proxy := watchHeldClient(t, hold)
			kv, err := EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &nats.KeyValueConfig{Bucket: "envoy_bounded_beside_drop_" + row.name, Storage: nats.MemoryStorage})
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			arrived := jetStreamPlaceArrivals(t, testnats.URL(t), subject)
			conn := client.Connection()
			ctx := testwait.Context(t)
			answers := make(chan boundedOnAnswer, 1)
			hold.armed.Store(true)
			go func() {
				_, answered, err := row.wait(ctx, client, kv, func() (*nats.Msg, error) { return conn.RequestWithContext(ctx, subject, nil) })
				answers <- boundedOnAnswer{answered, err}
			}()
			testwait.Receive(t, "the call's request to reach the server", arrived)
			dropUnderTheHold(t, client, proxy, hold)
			got := testwait.Receive(t, "the call's answer", answers)
			if got.answered || !errors.Is(got.err, ErrRequestLostWithConnection) {
				t.Fatalf("the call answered %v, answered %t, want ErrRequestLostWithConnection, unanswered", got.err, got.answered)
			}
			if conn.IsConnected() {
				t.Error("the loss answered only after the connection was back, want it still down")
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARoleLaneForwardEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	forwardClient := func(t *testing.T) (*Client, *testnats.Proxy, *testnats.ReplyHold) {
		t.Helper()
		hold := testnats.StartReplyHold(t, testnats.URL(t))
		proxy := testnats.StartProxy(t, hold.URL())
		client, err := ConnectOwningStream([]string{proxy.URL()}, answered(t, WithReplicas(1),
			WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		t.Cleanup(proxy.Restore)
		return client, proxy, hold
	}
	t.Run("publish", func(t *testing.T) {
		subject := contracts.LegacyAgentSubject("ses_forward_publish")
		client, proxy, hold := forwardClient(t)
		held := hold.HoldFlush(subject)
		proxy.FreezeServerReplies()
		window := ownWait(t)
		var forward *PendingForward
		answers := testnats.AnswerOn(t, client.Connection(), func(context.Context) error {
			var err error
			forward, err = client.StartRequestStoredTo(subject, contracts.Envelope{Topic: subject}, "held-forward-publish", window, Keep{})
			return err
		}, func() {
			if forward != nil {
				_, _ = forward.Wait()
			}
		})
		awaitJetStreamPlaceSend(t, answers, held.Withheld(), "the PONG of the forward's pending flush to be withheld")
		requireJetStreamPlaceLoss(t, proxy, "the forward's publish", answers)
	})
	t.Run("wait", func(t *testing.T) {
		subject := contracts.LegacyAgentSubject("ses_forward_wait")
		client, proxy, hold := forwardClient(t)
		held := hold.Hold(subject)
		forward, err := client.StartRequestStoredTo(subject, contracts.Envelope{Topic: subject}, "held-forward-wait", ownWait(t), Keep{})
		if err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the stream acknowledgement to be withheld", held.Withheld())
		proxy.FreezeServerReplies()
		answers := testnats.AnswerOn(t, client.Connection(), func(context.Context) error {
			_, err := forward.Wait()
			return err
		}, nil)
		requireJetStreamPlaceLoss(t, proxy, "the forward's wait", answers)
	})
}

func jetStreamPlaceClient(t *testing.T, subject string) (*Client, *testnats.Proxy, <-chan struct{}) {
	t.Helper()
	client, proxy := jetStreamPlaceProxied(t)
	return client, proxy, jetStreamPlaceArrivals(t, testnats.URL(t), subject)
}

func jetStreamPlaceProxied(t *testing.T) (*Client, *testnats.Proxy) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, answeredOnTheWallClock(t, WithReplicas(1),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(proxy.Restore)
	return client, proxy
}

func jetStreamPlaceArrivals(t *testing.T, uri, subject string) <-chan struct{} {
	t.Helper()
	observer := testnats.Connect(t, uri)
	arrived := make(chan struct{}, 1)
	if _, err := observer.Subscribe(subject, func(*nats.Msg) {
		select {
		case arrived <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return arrived
}

func awaitJetStreamPlaceSend(t *testing.T, answers <-chan testnats.LostAnswer, arrived <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-arrived:
	case got := <-answers:
		t.Fatalf("the call answered %v before %s", got.Err, what)
	case <-testwait.Context(t).Done():
		t.Fatalf("gave up waiting for %s", what)
	}
}

func answerOnOwnWait(t *testing.T, conn *nats.Conn, call func(context.Context) error) <-chan testnats.LostAnswer {
	t.Helper()
	own := ownWait(t)
	return testnats.AnswerOn(t, conn, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, own)
		defer cancel()
		return call(ctx)
	}, nil)
}

func requireJetStreamPlaceLoss(t *testing.T, proxy *testnats.Proxy, what string, answers <-chan testnats.LostAnswer) {
	t.Helper()
	proxy.Cut()
	answer := testwait.Receive(t, what+", whose connection was cut under it, to answer while the proxy refuses every reconnect", answers)
	testnats.RequireLostAnswer(t, what, answer, ErrRequestLostWithConnection)
}
