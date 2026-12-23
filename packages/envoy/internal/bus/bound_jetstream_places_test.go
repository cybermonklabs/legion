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

const jetStreamPlaceWait = 10 * time.Second

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the rows bound the bus's answer to 100 ms after nats.go reports the drop.
func TestALegacyJetStreamWrapperRequestEndsAtTheDrop(t *testing.T) {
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
				js, err := JetStreamOn(client.Connection(), nats.MaxWait(jetStreamPlaceWait))
				if err != nil {
					t.Fatal(err)
				}
				if refusals {
					js = client.readsOwnRefusals(client.Connection(), js)
				}
				ctx, cancel := context.WithTimeout(context.Background(), jetStreamPlaceWait)
				defer cancel()
				proxy.FreezeServerReplies()
				answered := make(chan jetStreamPlaceAnswer, 1)
				go func() {
					err := row.call(ctx, js)
					answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
				}()
				awaitJetStreamPlaceSend(t, answered, arrived, "the request to reach the server while its reply is frozen")
				requireJetStreamPlaceLoss(t, client, proxy, answered)
			})
		}
	}
}

// watchHold holds the first watch a call takes of its connection once armed, as the call is about
// to take it (jetStreamWatchTaken), until letGo.
type watchHold struct {
	armed            atomic.Bool
	reached, release chan struct{}
	hold, let        sync.Once
}

func newWatchHold() *watchHold {
	return &watchHold{reached: make(chan struct{}), release: make(chan struct{})}
}

// option has a client run the hold as each call takes its connection's watch.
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

// watchHeldClient is a client through a proxy of its own whose calls' watches hold holds.
func watchHeldClient(t *testing.T, hold *watchHold) (*Client, *testnats.Proxy) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour), hold.option())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(proxy.Restore)
	// Runs first, so a row that fails while the goroutine is held lets it go before the close.
	t.Cleanup(hold.letGo)
	return client, proxy
}

// dropUnderTheHold waits for the goroutine beside a call to reach the hold, cuts the link, and lets
// the goroutine go once the drop has done both things it does, which come in either order: the
// drain has ended the life the connection had at the hold (followedLife), and the client has heard
// of the drop (ConnectionChanged). The watch the goroutine then takes follows the life the drop
// began, which never ends while the link is cut, and sees no later event.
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
			arrived := jetStreamPlaceArrivals(t, subject)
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
			ctx := testwait.Context(t)
			proxy.FreezeServerReplies()
			answered := make(chan jetStreamPlaceAnswer, 1)
			hold.armed.Store(true)
			go func() {
				_, err := js.Publish(subject, []byte("stored"), nats.Context(ctx))
				answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
			}()
			awaitJetStreamPlaceSend(t, answered, arrived, "the publish to reach the server while its reply is frozen")
			dropUnderTheHold(t, client, proxy, hold)
			got := testwait.Receive(t, "the publish's answer", answered)
			if !errors.Is(got.err, ErrRequestLostWithConnection) {
				t.Fatalf("the connection's first watched request answered %v, want ErrRequestLostWithConnection", got.err)
			}
			if conn.IsConnected() {
				t.Error("the loss answered only after the connection was back, want it still down")
			}
		})
	}
}

// boundedOnAnswer is the answer of a BoundedOn or BoundedOnConnection call.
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
			arrived := jetStreamPlaceArrivals(t, subject)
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
//
//nolint:paralleltest // each row bounds the bus's answer to 100 ms after nats.go reports the drop.
func TestARoleLaneForwardEndsAtTheDrop(t *testing.T) {
	forwardClient := func(t *testing.T) (*Client, *testnats.Proxy, *testnats.ReplyHold) {
		t.Helper()
		hold := testnats.StartReplyHold(t, testnats.URL(t))
		proxy := testnats.StartProxy(t, hold.URL())
		client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1),
			WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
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
		answered := make(chan jetStreamPlaceAnswer, 1)
		go func() {
			forward, err := client.StartRequestStoredTo(subject, contracts.Envelope{Topic: subject}, "held-forward-publish", jetStreamPlaceWait, Keep{})
			if forward != nil {
				defer func() { _, _ = forward.Wait() }()
			}
			answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
		}()
		awaitJetStreamPlaceSend(t, answered, held.Withheld(), "the PONG of the forward's pending flush to be withheld")
		requireJetStreamPlaceLoss(t, client, proxy, answered)
	})
	t.Run("wait", func(t *testing.T) {
		subject := contracts.LegacyAgentSubject("ses_forward_wait")
		client, proxy, hold := forwardClient(t)
		held := hold.Hold(subject)
		forward, err := client.StartRequestStoredTo(subject, contracts.Envelope{Topic: subject}, "held-forward-wait", jetStreamPlaceWait, Keep{})
		if err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the stream acknowledgement to be withheld", held.Withheld())
		proxy.FreezeServerReplies()
		answered := make(chan jetStreamPlaceAnswer, 1)
		go func() {
			_, err := forward.Wait()
			answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
		}()
		requireJetStreamPlaceLoss(t, client, proxy, answered)
	})
}

type jetStreamPlaceAnswer struct {
	err error
	at  time.Time
}

func jetStreamPlaceClient(t *testing.T, subject string) (*Client, *testnats.Proxy, <-chan struct{}) {
	t.Helper()
	client, proxy := jetStreamPlaceProxied(t)
	return client, proxy, jetStreamPlaceArrivals(t, subject)
}

func jetStreamPlaceProxied(t *testing.T) (*Client, *testnats.Proxy) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(proxy.Restore)
	return client, proxy
}

func jetStreamPlaceArrivals(t *testing.T, subject string) <-chan struct{} {
	t.Helper()
	observer := testnats.Connect(t, testnats.URL(t))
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

func awaitJetStreamPlaceSend(t *testing.T, answers <-chan jetStreamPlaceAnswer, arrived <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-arrived:
	case got := <-answers:
		t.Fatalf("the call answered %v before %s", got.err, what)
	case <-testwait.Context(t).Done():
		t.Fatalf("gave up waiting for %s", what)
	}
}

func requireJetStreamPlaceLoss(t *testing.T, client *Client, proxy *testnats.Proxy, answered <-chan jetStreamPlaceAnswer) {
	t.Helper()
	report := watchDropReport(t, client.Connection())
	cut := time.Now()
	proxy.Cut()
	got := testwait.Receive(t, "the request's answer after the cut", answered)
	afterReport := report.since(t, got.at)
	t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
	if !errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the request answered %v, want ErrRequestLostWithConnection", got.err)
	}
	if afterReport > 100*time.Millisecond {
		t.Errorf("the loss answered %s after nats.go reported the drop, want within 100 ms", afterReport)
	}
	if client.Connection().IsConnected() {
		t.Error("the loss answered only after the connection was back, want it still down")
	}
}
