package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A publish whose context has already ended sends nothing and says so: never a message on the wire
// behind an answer of failure. The core transport put it there before - its publish kept the
// caller's spent deadline, ensureConnWithContext returned at once on a healthy connection, and
// publishConfirmed published before it found the window gone - so a role lane's holder received a
// message its sender was told failed, and the sender's retry (the HTTP client retries every 5xx)
// delivered it again over a subject with no duplicate window. The route that reaches it is
// publishHandler, whose reads before the publish can spend the route's deadline before it begins.
//
// The JetStream transport is pinned beside it. It has no fix of its own: nats.go refuses an ended
// context before sending the publish request (publishJetStream says where), and this is what
// keeps an upgrade that stopped doing so from going unnoticed.
//
// Each case subscribes, and flushes the subscriber's connection so the server holds the
// subscription, before it publishes. A context ends two ways, and both are refused: a deadline
// already past, the case above, and a cancel with the deadline still ahead; publishConfirmed's check
// of the context before it publishes sees both. The control is the same call with a live context,
// which must publish and be received, and the stream retains it where it captures the topic.
//
// The control is the proof that the refused publishes sent nothing too, the effect of a later
// action: it is made after them on the client's one connection, with an envelope of its own, and
// the server hands one connection's messages to a subscriber in the order that connection sent
// them, so the first message the subscriber receives is the control's only if neither refused
// publish was sent. Where the stream captures the topic, the stream holds the control's message
// alone there: a refused publish the stream had taken would be stored before it. Each wait is the
// shared one's (testwait.Context), with no span of the case's own. The three cases run at once,
// each on an account and a client of its own.
//
// No bound of the bus's ends a publish here. Each client runs its own timers (WithClock), on which
// a core publish arms its bound (publishBound, 5 s), and its acknowledgement clock
// (WithPublishAcknowledgementClock), on which a stored publish arms that bound, on a fake the case
// never moves (clocktest.Held), which holds every client timer, while no retry of a constructor
// waits on it, whichever clock holds that retry (each client connects through
// ConnectLettingRetries). So a refused publish ends at its own context, which has ended, and the
// row waits for it through the shared wait (testwait.Returns), which names one that does not
// return; the control ends at the shared wait's end (testwait.Context) or at its answer. The
// stream's reads (StreamInfo, GetLastMsg) keep the request wait of the client's JetStream context
// (10 s, nats.go's MaxWait), since each must be answered and a shorter wait would end a request
// the row needs answered.
func TestAPublishWithAnEndedContextSendsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		topic string
		core  bool
	}{
		{"a role lane", contracts.RoleTopicPrefix + "ended-context", true},
		{"an uncaptured topic", "notifications.lxspec.ended-context", true},
		{"a topic the stream captures", contracts.LegacyAgentSubject("ses_ended_context"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			held := clocktest.Held()
			client, err := ConnectLettingRetries(t, ConnectOwningStream, []string{uri}, WithClock(held), WithPublishAcknowledgementClock(held))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			if got := client.UsesCoreTransport(tc.topic); got != tc.core {
				t.Fatalf("UsesCoreTransport(%q) = %t, want %t: the case would not exercise the transport it names", tc.topic, got, tc.core)
			}
			subscriber := testnats.Connect(t, uri)
			t.Cleanup(subscriber.Close)
			received, err := subscriber.SubscribeSync(tc.topic)
			if err != nil {
				t.Fatalf("subscribe: %v", err)
			}
			if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the subscription: %v", err)
			}
			envelope := contracts.Envelope{
				EventID:        "evt-ended-context",
				Source:         "agent",
				SourceEventID:  "source-ended-context",
				Topic:          tc.topic,
				DedupeKey:      "publish.ended-context",
				IssuedAt:       contracts.NowMillis(),
				PayloadSummary: "published after its window",
				TraceID:        "trace-ended-context",
			}

			past, cancelPast := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancelPast()
			cancelled, cancel := context.WithTimeout(context.Background(), time.Minute)
			cancel()
			for _, ended := range []struct {
				name  string
				ctx   context.Context
				err   error
				event string
			}{
				{"a deadline already past", past, context.DeadlineExceeded, "evt-ended-context-past"},
				{"a cancelled context", cancelled, context.Canceled, "evt-ended-context-cancelled"},
			} {
				refused := envelope
				refused.EventID = ended.event
				var publishErr error
				testwait.Returns(t, "the publish under "+ended.name+" to return, on clocks the case never moves", func() {
					publishErr = client.PublishWithin(ended.ctx, refused)
				})
				if publishErr == nil {
					t.Fatalf("publish under %s succeeded, want it refused", ended.name)
				}
				if !errors.Is(publishErr, ended.err) {
					t.Fatalf("publish under %s = %v, want an error naming %v", ended.name, publishErr, ended.err)
				}
			}

			// The control: a live context publishes, the subscriber receives it, and the stream
			// retains it where it captures the topic. It is the marker for the refused publishes as
			// well, so it carries an envelope of its own.
			// No span of its own: an answer can come late on a loaded machine with nothing wrong.
			live := testwait.Context(t)
			control := envelope
			control.EventID, control.DedupeKey, control.PayloadSummary = "evt-ended-context-live", "publish.ended-context.live", "published within its window"
			if err := client.PublishWithin(live, control); err != nil {
				t.Fatalf("publish under a live context: %v", err)
			}
			message, err := received.NextMsgWithContext(live)
			if err != nil {
				t.Fatalf("the subscriber received nothing from the live publish: %v", err)
			}
			if event := eventOf(t, message.Data); event != control.EventID {
				t.Fatalf("the subscriber received %s before the live publish made after the refused ones: a publish whose caller was told it failed reached it", string(message.Data))
			}
			if !tc.core {
				info, err := client.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: tc.topic})
				if err != nil {
					t.Fatalf("read the stream's messages on %s: %v", tc.topic, err)
				}
				if n := info.State.Subjects[tc.topic]; n != 1 {
					t.Fatalf("the stream holds %d message(s) on %s after the refused publishes and the live one, want the live one alone", n, tc.topic)
				}
				last, err := client.JS().GetLastMsg(Stream, tc.topic)
				if err != nil {
					t.Fatalf("the stream did not retain the live publish on %s: %v", tc.topic, err)
				}
				if event := eventOf(t, last.Data); event != control.EventID {
					t.Fatalf("the stream's message on %s is %s, want the live publish's", tc.topic, string(last.Data))
				}
			}
		})
	}
}

// eventOf is the EventID of the envelope data holds, failing t when data is no envelope.
func eventOf(t *testing.T, data []byte) string {
	t.Helper()
	var envelope contracts.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("read the envelope %s: %v", string(data), err)
	}
	return envelope.EventID
}

// publishConfirmed refuses an ended context before it calls publish, a deadline already spent or a
// cancel with the deadline still ahead, and answers it with the spent-window text wrapping the
// context's error, which is ErrWindowEndedBeforePublish as well. It is the only check of the
// context on the core path (PublishCoreContext reads it nowhere, and ensureConnWithContext returns
// on a healthy connection without consulting it), so it is pinned on its own, both causes driven
// directly: publish must not be called at all. The text is pinned because a deployed filter may
// match it. The control is the same call with a deadline ahead, which publishes, flushes and
// confirms.
//
// A window that ends after the publish was made is not one that ended before it. The row's client
// runs on a clocktest.Fake (WithClock), connected through ConnectLettingRetries, so no retry of
// its constructor waits on the row's fake, whichever clock holds that retry, while every client
// timer stays on it. The window is armed on the client's clock as PublishCoreContext arms its
// bound (windowOn): a deadline context of that clock, shown a deadline, which ends when the fake
// fires its timer at the window's end, passed to publishConfirmedWithin with the window that says
// it is on the client's clock, as PublishCoreContext passes it. The publish stand-in moves the fake
// to the window's end before it publishes, which fires that timer: so the window is open at
// publishConfirmedWithin's two checks and ends during the publish, exactly there, however slow the
// machine. The flush that follows finds the window's context ended (confirmFlushed) and answers the
// spent window's text, and not ErrWindowEndedBeforePublish, which would tell the listener the
// forward never left this process.
func TestAPublishConfirmedWithASpentDeadlinePublishesNothing(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	client, err := ConnectLettingRetries(t, ConnectOwningStream, []string{testnats.URL(t)}, WithClock(fake))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Conn
	const subject = "notifications.team.spent-window"
	published := 0
	publish := func(msg *nats.Msg) error {
		published++
		return conn.PublishMsg(msg)
	}

	past, cancelPast := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelPast()
	cancelled, cancel := context.WithTimeout(context.Background(), time.Minute)
	cancel()
	for _, ended := range []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{"a spent deadline", past, context.DeadlineExceeded},
		{"a cancelled context", cancelled, context.Canceled},
	} {
		err = client.publishConfirmed(ended.ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, publish)
		want := `bus: window elapsed before the publish to "` + subject + `" was flushed: ` + ended.err.Error()
		if err == nil || err.Error() != want || !errors.Is(err, ended.err) || !errors.Is(err, ErrWindowEndedBeforePublish) {
			t.Fatalf("publishConfirmed with %s = %v, want %q wrapping %v and ErrWindowEndedBeforePublish", ended.name, err, want, ended.err)
		}
		if published != 0 {
			t.Fatalf("publishConfirmed with %s called publish %d times, want none", ended.name, published)
		}
	}

	// A window that ends while the publish is being made: the stand-in moves the client's clock to
	// the window's end, which fires the timer that ends the window's ctx, and then publishes. The
	// window's length is the fake's alone, and nothing but the stand-in's move ends it.
	const lateWindow = 4 * time.Second
	windowEnds := fake.Now().Add(lateWindow)
	ends, window, cancelEnds := windowOn(client.ownClock(), context.Background(), windowEnds)
	defer cancelEnds()
	late := 0
	lateErr := client.publishConfirmedWithin(ends, window, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, func(msg *nats.Msg) error {
		fake.Set(windowEnds)
		late++
		return conn.PublishMsg(msg)
	})
	if late != 1 {
		t.Fatalf("publishConfirmedWithin with a window that ends during the publish called publish %d times, want 1", late)
	}
	if lateErr == nil || errors.Is(lateErr, ErrWindowEndedBeforePublish) || lateErr.Error() != errWindowElapsed(subject).Error() {
		t.Fatalf("publishConfirmedWithin whose window ended after its publish = %v, want the spent window's error from its flush, %q, not ErrWindowEndedBeforePublish", lateErr, errWindowElapsed(subject))
	}

	// No span of its own: an answer can come late on a loaded machine with nothing wrong. forgedWait,
	// since publishConfirmed reads a context with no deadline (-timeout 0) as a spent window.
	live := forgedWait(t)
	if err := client.publishConfirmed(live, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, publish); err != nil {
		t.Fatalf("publishConfirmed with a deadline ahead: %v", err)
	}
	if published != 1 {
		t.Fatalf("publishConfirmed with a deadline ahead called publish %d times, want 1", published)
	}
}

// A core publish's window on its client's clock (WithClock) ends when that clock fires its timer
// at the window's end, and publishConfirmedWithin reads it only through that end, the error of the
// window's context, before the publish (windowSpent) and before its flush (confirmFlushed), and
// never that clock's present. The row's client is given a clocktest.Fake through
// sharedRetryingClient (so no retry of its constructor waits on the row's fake, whichever clock
// holds that retry, while every client timer stays on it), and each window is armed on the
// client's clock as PublishCoreContext arms its bound (windowOn), an hour on: a context the fake
// ends as a move reaches the window's end (the move fires the timer before it returns), shown a
// deadline, a moment of the wall clock nowhere near, which is all the wall clock reads of it. Then:
//   - with the fake where it began, the window is open: publishConfirmedWithin publishes, and the
//     server confirms the publish;
//   - the check reads the window open while the fake stands just before its end, and spent once
//     the fake reaches it (windowSpent, given the window's context and the deadline it shows);
//   - with the fake at the window's end, publishConfirmedWithin answers the spent window's text
//     with context.DeadlineExceeded, which is ErrWindowEndedBeforePublish as well, and does not
//     publish;
//   - with the fake moved to the end of a later window while the publish is being made, the flush
//     finds that window's context ended and answers the spent window's text alone.
//
// The moves pass the period of the client's life check (lifeCheckEvery), whose check reads a live
// connection and changes nothing. A client without the option, or with nil, reads the real clock:
// TestWithClockSetsTheClockOfAClientsTimers reads that such a client's clock is clock.Real.
func TestAPublishsWindowCheckRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	const window = time.Hour
	start := time.Now()
	fake := clocktest.New(start)
	client := sharedRetryingClient(t, WithClock(fake))
	conn := client.Connection()
	const subject = "notifications.team.window-clock"
	published := 0
	publish := func(msg *nats.Msg) error {
		published++
		return conn.PublishMsg(msg)
	}
	message := func() *nats.Msg { return &nats.Msg{Subject: subject, Data: []byte("{}")} }

	end := start.Add(window)
	open, inWindow, cancelOpen := windowOn(client.ownClock(), context.Background(), end)
	defer cancelOpen()
	if err := client.publishConfirmedWithin(open, inWindow, conn, message(), publish); err != nil || published != 1 {
		t.Fatalf("publishConfirmedWithin with its window open by the client's clock answered %v and published %d time(s), want nil and once", err, published)
	}

	shown, _ := open.Deadline()
	fake.Set(end.Add(-time.Nanosecond))
	if err := windowSpent(open, shown); err != nil {
		t.Fatalf("the window read %v with the client's clock just before its end, want it open", err)
	}
	fake.Set(end)
	if err := windowSpent(open, shown); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the window read %v with the client's clock at its end, want it spent", err)
	}
	spent := `bus: window elapsed before the publish to "` + subject + `" was flushed: ` + context.DeadlineExceeded.Error()
	if err := client.publishConfirmedWithin(open, inWindow, conn, message(), publish); err == nil || err.Error() != spent || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrWindowEndedBeforePublish) || published != 1 {
		t.Fatalf("publishConfirmedWithin with the client's clock at its window's end answered %v and published %d time(s) in all, want %q wrapping context.DeadlineExceeded and ErrWindowEndedBeforePublish, and no second publish", err, published, spent)
	}

	later := end.Add(window)
	laterOpen, laterWindow, cancelLater := windowOn(client.ownClock(), context.Background(), later)
	defer cancelLater()
	err := client.publishConfirmedWithin(laterOpen, laterWindow, conn, message(), func(msg *nats.Msg) error {
		fake.Set(later)
		return publish(msg)
	})
	if err == nil || err.Error() != errWindowElapsed(subject).Error() || errors.Is(err, ErrWindowEndedBeforePublish) || published != 2 {
		t.Fatalf("publishConfirmedWithin whose window's end the client's clock reached during its publish answered %v and published %d time(s) in all, want the spent window's error from its flush, %q, and a second publish", err, published, errWindowElapsed(subject))
	}
}

// A core publish whose read of the connection's state has not answered when its ctx ends sends
// nothing. So its error is ErrWindowEndedBeforePublish, and it is still ErrReconnecting. The read
// waits for nats.go's connection lock, which nats.go holds through a reconnect's handshake, and
// publishConfirmed answers a read that ctx ended with reconnectWaitEnded. Its text stays
// `bus: NATS is reconnecting: context deadline exceeded`. The listener marks a role forward that
// fails so with "window_ended_before_publish":true (finishRoleForward), because the forward never
// left this process.
//
// The row holds a reconnect's handshake under a connect timeout of the test's own
// (HoldReconnectUntilEnded), so the attempt ends only when the row releases the hold, and makes the
// publish under a ctx bounded at 300 ms (atBound), the caller's bound under test. The publish
// answers that text, with ErrReconnecting, context.DeadlineExceeded and ErrWindowEndedBeforePublish,
// once its bound has passed and not before (its ctx has ended when it returns), within the
// handshake attempt held when it began (answerByName). Its publish is never called. The client
// redials shortReconnectWait apart (WithReconnectWait), so the hold takes its reconnect as soon as
// nats.go makes it, and no verdict reads how long that took.
//
// The controls: a publish with a live ctx before the hold and once the connection is back is
// confirmed, each under a ctx that ends only at the shared wait's give-up (testnats.Context). The
// negative control is publishConfirmed that returns reconnectWaitEnded alone: its answer is not
// ErrWindowEndedBeforePublish. A publishConfirmed whose read of the connection's state waits for
// nats.go's lock on the caller's goroutine gives no answer while the attempt is held, which only the
// row's release ends, and the wait for its answer gives up, naming it.
func TestAPublishWhoseStateReadItsContextEndedIsAWindowEndedBeforeThePublish(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithReconnectWait(shortReconnectWait))
	conn := client.Connection()
	subject := fmt.Sprintf("held-handshake.ended-read.%d", time.Now().UnixNano())
	var published atomic.Int64
	publish := func(msg *nats.Msg) error {
		published.Add(1)
		return conn.PublishMsg(msg)
	}
	confirmed := func(t *testing.T, when string) {
		t.Helper()
		if err := client.publishConfirmed(testnats.Context(t), conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, conn.PublishMsg); err != nil {
			t.Fatalf("control: a core publish %s answered %v, want nil", when, err)
		}
	}
	confirmed(t, "before the hold")

	hold.HoldReconnectUntilEnded(t, conn)
	answerByName(t, hold, conn, []heldRow{
		atBound("publishConfirmed", waitEnded, func(ctx context.Context) error {
			err := client.publishConfirmed(ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, publish)
			if !errors.Is(err, ErrWindowEndedBeforePublish) {
				return fmt.Errorf("%w, which is not ErrWindowEndedBeforePublish", err)
			}
			return err
		}),
	})
	if n := published.Load(); n != 0 {
		t.Fatalf("the core publish made during the held handshake was called %d time(s), want none", n)
	}

	releaseUntilConnected(t, hold, conn)
	confirmed(t, "once the hold was released")
	if n := published.Load(); n != 0 {
		t.Fatalf("the core publish made during the held handshake was called %d time(s) after the hold's release, want none", n)
	}
}
