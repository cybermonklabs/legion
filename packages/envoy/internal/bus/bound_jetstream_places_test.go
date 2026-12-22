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

// Every watch counted here is registered by watchOwnedConnection or RequestOnConnection. A wrapper
// must not add one to an already watched request, the stream ensure, or the durable bind.
func TestAWatchedCallGetsNoSecondWatch(t *testing.T) {
	t.Parallel()
	var watches atomic.Int64
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour),
		clientOption(func(o *connectOpts) { o.jetStreamWatchTaken = func() { watches.Add(1) } }))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	if got := watches.Load(); got != 0 {
		t.Fatalf("the start's stream ensure took %d watches, want 0", got)
	}
	conn := client.Connection()
	js, err := JetStreamOn(conn, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	count := func(t *testing.T, want int64, call func() error) {
		t.Helper()
		before := watches.Load()
		if err := call(); err != nil {
			t.Fatal(err)
		}
		if want > 0 {
			testwait.Until(t, "the call's watches to be registered", func() (int64, bool) {
				got := watches.Load() - before
				return got, got >= want
			})
		}
		if got := watches.Load() - before; got != want {
			t.Fatalf("the call took %d watches, want %d", got, want)
		}
	}
	for _, row := range []struct {
		name string
		want int64
		call func() error
	}{
		{"a named request outside a helper", 1, func() error { _, err := js.StreamInfo(Stream); return err }},
		{"a refusal-reading request outside a helper", 1, func() error { _, err := client.JS().StreamInfo(Stream); return err }},
		{"RequestOnConnection's own read", 1, func() error {
			_, err := RequestOnConnection(ctx, client, func(bound context.Context) (*nats.StreamInfo, error) {
				return client.JS().StreamInfo(Stream, nats.Context(bound))
			})
			return err
		}},
		{"TakeoverRecords' own read", 1, func() error { _, err := client.TakeoverRecords(ctx, "watch-count"); return err }},
		{"HandoverSuccessors' own reads", 2, func() error { _, err := client.HandoverSuccessors(ctx, "ses_watch_count"); return err }},
		{"the start's ensure on an owned connection", 0, func() error {
			return client.ensureStreamReported(ctx, ctx, conn, unwatchedJetStream(js), atStart)
		}},
		{"the reconnect's ensure", 0, func() error { return client.ensureStreamOn(ctx, conn) }},
		{"Subscribe", 0, func() error {
			sub, err := js.Subscribe(contracts.LegacyAgentSubject("ses_watch_bind"), func(*nats.Msg) {}, nats.Durable("watch-free-bind"))
			if err == nil {
				err = sub.Unsubscribe()
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) { count(t, row.want, row.call) })
	}
	// Exercise the marker on both sides of contextRequests and refusalReads, including the
	// no-options calls the ensure makes, rather than relying on a marker only on ctx.
	for i, row := range []struct {
		name string
		js   nats.JetStreamContext
	}{
		{"marked before the context and refusal wrappers", client.readsOwnRefusals(conn, requestsUnder(ctx, unwatchedJetStream(js)))},
		{"marked after the context and refusal wrappers", unwatchedJetStream(client.readsOwnRefusals(conn, requestsUnder(ctx, js)))},
	} {
		t.Run(row.name, func(t *testing.T) {
			wrapped := namedJetStream(conn, row.js)
			if !jetStreamUnwatched(wrapped) {
				t.Fatal("the wrappers lost the unwatched marker")
			}
			cfg := &nats.StreamConfig{Name: fmt.Sprintf("WATCH_MARKER_%d", i), Subjects: []string{fmt.Sprintf("watch.marker.%d", i)}, Storage: nats.MemoryStorage}
			count(t, 0, func() error { _, err := wrapped.AddStream(cfg); return err })
			count(t, 0, func() error { _, err := wrapped.StreamInfo(cfg.Name); return err })
			cfg.Description = row.name
			count(t, 0, func() error { _, err := wrapped.UpdateStream(cfg); return err })
		})
	}
}

// A live context can end while the outer wrapper waits beside a handshake. That end must keep
// the inner request's reconnect name even when the outer wait answers first.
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

// Every row reaches the server while the proxy freezes its replies, and the cut loses the answer:
// the wrapper must answer ErrRequestLostWithConnection while nats.go has the connection down
// (requireJetStreamPlaceLoss). The ConsumerInfo rows pass no context, so the JetStream context's
// MaxWait is their own deadline; the others take the row's context. Both are the row's own
// deadline (ownWait), so a request that waits for it, or for the reconnect the cut refuses, fails.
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

// A connection's first watched request, a publish through a legacy JetStream context, is lost at a
// drop after its send even when the goroutine beside it reads the connection connected before the
// drop and takes the connection's own watch only after it: that watch's life began after the drop
// and never ends, so the request is waited for beside the life it took before its send (watchedBy).
// Each row reaches one of the two ways the publish takes that life, as the first watched call's
// rows in life_drop_test.go do: the client's install follows the connection (followStatus), so the
// publish takes that follow's life on the caller's goroutine (followedLife); or nothing follows the
// connection yet (forgetLife), so the publish's own goroutine follows it right before the send. The
// row holds the goroutine beside the publish once it has read the connection connected, as it is
// about to take the connection's watch (jetStreamWatchTaken), cuts the link once the publish has
// reached the server, and lets the goroutine go once the drop has done both things it does, which
// come in either order: the drain has ended the life the connection had at the hold
// (followedLife), and the client has heard of the drop (ConnectionChanged). The watch the goroutine
// then takes follows the life the drop began, which never ends while the link is cut, and sees no
// later event. The publish must answer ErrRequestLostWithConnection, with the connection still
// down, not the test's deadline.
//
// The control for both rows is a publish that takes no life before its send. In the first row it
// waits out the test's deadline (testwait.Context) and answers `bus: NATS is reconnecting`; in the
// second nothing follows the connection at the hold, which the row fails on at once. A publish whose
// own goroutine takes no life when nothing follows its connection fails only the second row.
func TestAFirstWatchedRequestWhoseWatchIsTakenAfterTheDropIsLostAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// forgotten forgets the life the client's install followed the connection with (forgetLife).
		forgotten bool
	}{
		{"the client's install follows the connection", false},
		{"nothing follows the connection yet", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reached, release := make(chan struct{}), make(chan struct{})
			var hold, let sync.Once
			held := func() {
				hold.Do(func() {
					close(reached)
					<-release
				})
			}
			letGo := func() { let.Do(func() { close(release) }) }
			subject := contracts.LegacyAgentSubject("ses_first_watched")
			proxy := testnats.StartProxy(t, testnats.URL(t))
			client, err := ConnectOwningStream([]string{proxy.URL()}, answered(t, WithReplicas(1),
				WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour),
				clientOption(func(o *connectOpts) { o.jetStreamWatchTaken = held }))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(proxy.Restore)
			// Runs first, so a row that fails while the goroutine is held lets it go before the close.
			t.Cleanup(letGo)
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
			answered := testnats.AnswerOn(t, conn, func(ctx context.Context) error {
				_, err := js.Publish(subject, []byte("stored"), nats.Context(ctx))
				return err
			}, nil)
			awaitJetStreamPlaceSend(t, answered, arrived, "the publish to reach the server while its reply is frozen")
			testwait.Receive(t, "the goroutine beside the publish to read the connection connected and reach its hold", reached)
			life := followedLife(conn)
			if life == nil {
				t.Fatal("control: nothing follows the connection at the hold, though the publish took its life before its send")
			}
			changed := client.ConnectionChanged()
			proxy.Cut()
			testwait.Receive(t, "the life the connection had at the hold to end at the drop", life)
			testwait.Receive(t, "the client's connection event for the drop", changed)
			letGo()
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

// The rows cover both a publish's pending flush and an already published forward's
// reply wait. At the base, the former can answer the flush's own error at the cut; the latter
// waits out its window. Neither base answer is ErrRequestLostWithConnection. Each forward's window
// is the row's own deadline (ownWait), so a forward that waits for it fails the row.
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
			// Every returned forward must be waited for, but its wait cannot stand in for
			// the publish's answer in this row.
			if forward != nil {
				_, _ = forward.Wait()
			}
		})
		awaitJetStreamPlaceSend(t, answers, held.Withheld(), "the PONG of the forward's pending flush to be withheld")
		requireJetStreamPlaceLoss(t, proxy, "the forward's publish", answers)
	})
	t.Run("wait", func(t *testing.T) {
		// The hold withholds the actual stream acknowledgement but lets the publish's flush
		// complete. The proxy cuts the connection only once that acknowledgement is withheld.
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

// jetStreamPlaceClient observes the request on a second connection directly to the server. That
// receipt proves the frozen proxy allowed the send through; no sleep guesses when to cut it.
func jetStreamPlaceClient(t *testing.T, subject string) (*Client, *testnats.Proxy, <-chan struct{}) {
	t.Helper()
	client, proxy := jetStreamPlaceProxied(t)
	return client, proxy, jetStreamPlaceArrivals(t, testnats.URL(t), subject)
}

// jetStreamPlaceProxied is a client owning the stream through a proxy of its own to the test's
// server, the proxy restored as the test ends.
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

// jetStreamPlaceArrivals reports each request on subject that reaches the server at uri from the
// moment it returns, as a second connection directly to that server receives it.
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

// answerOnOwnWait makes call on conn (testnats.AnswerOn) under the row's own deadline (ownWait), so
// a call that waits that deadline out answers its error 5 s before the row's wait for its answer
// gives up.
func answerOnOwnWait(t *testing.T, conn *nats.Conn, call func(context.Context) error) <-chan testnats.LostAnswer {
	t.Helper()
	own := ownWait(t)
	return testnats.AnswerOn(t, conn, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, own)
		defer cancel()
		return call(ctx)
	}, nil)
}

// requireJetStreamPlaceLoss cuts proxy, which refuses every reconnect until the test restores it,
// waits for the answer of the call what names, and requires it to be ErrRequestLostWithConnection,
// given while nats.go had the connection down (testnats.RequireLostAnswer). A call that answers
// only at the reconnect cannot answer, and one that answers only at its own deadline answers that
// deadline's error.
func requireJetStreamPlaceLoss(t *testing.T, proxy *testnats.Proxy, what string, answers <-chan testnats.LostAnswer) {
	t.Helper()
	proxy.Cut()
	answer := testwait.Receive(t, what+", whose connection was cut under it, to answer while the proxy refuses every reconnect", answers)
	testnats.RequireLostAnswer(t, what, answer, ErrRequestLostWithConnection)
}
