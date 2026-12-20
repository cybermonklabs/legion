package bus_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requestClient starts a NATS server of the test's own and connects a client that owns the
// notification stream, which captures every agent subject, under options of the test's own. While
// the test's give-up is still ahead, its request wait (bus.WithRequestWait) and start hang guard
// are the time left to that give-up (bus.Answered), unless options set a wait of their own.
func requestClient(t *testing.T, options ...bus.ConnectOption) (*testnats.Server, string, *bus.Client) {
	t.Helper()
	server, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.Answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return server, url, client
}

// forwardEnvelope is a role forward as Dispatch sends one to a holder: its topic is the role's,
// whatever subject it is sent to.
func forwardEnvelope(name string) contracts.Envelope {
	return contracts.Envelope{
		EventID:       "evt-" + name,
		Source:        "dispatch",
		SourceEventID: "src-" + name,
		Topic:         "notifications.role.request-test",
		DedupeKey:     "envoy.role.forward.dispatch-" + name,
		IssuedAt:      contracts.NowMillis(),
	}
}

// responder subscribes subject on a connection of its own and answers each message with an empty
// receipt, which answers no Request: nothing but the stream does.
func responder(t *testing.T, url, subject string) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe(subject, func(message *natsgo.Msg) { _ = message.Respond(nil) }); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the responder's subscription: %v", err)
	}
}

// answerOf is outcome's answer.
func answerOf(t *testing.T, outcome <-chan error) error {
	t.Helper()
	return testwait.Receive(t, "the answer to the window's send", outcome)
}

// answeredTimeout is the Timeout of a Request whose answer the row needs: the time left to the
// test's give-up (testwait.GiveUpAt), read once, at the call. The Request sets its deadline that
// span after it has pinned the window to a connection and subscribed its inbox (window.request), so
// an acknowledgement a loaded machine delays still answers it, and a Request made later, or one
// whose pin waits for a connection, sets a deadline past the give-up by as long. At that deadline a
// Request nobody answered can still wait for its flush's answer before it returns (timedOut), which
// is the connection's wait and not this one. A span of the row's own, or the bus's five seconds
// that a zero Timeout takes (publishAcknowledgementTimeout), is a margin a loaded runner can pass.
// Under -timeout 0, whose waits have no end, it is a day, because Timeout has no unbounded value:
// window.request sets its deadline as time.Now().Add(timeout), and a zero Timeout takes
// publishAcknowledgementTimeout's 5 s (async.go). A publish-acknowledgement clock
// (WithPublishAcknowledgementClock) can leave the acknowledgement wait itself unbounded, but that
// deadline still bounds the read before the send and the flush, so the Requests that take this
// span keep that day. A run with a deadline gets the time left to the give-up. The Probes the probe
// row needs answered take it on a window clock that arms their waits at the give-up, which arms no
// day (probeClock).
func answeredTimeout(t *testing.T) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return time.Until(end)
	}
	return 24 * time.Hour
}

// A Request is answered by the stream's acknowledgement of the copy it stored, and by nothing
// else. An empty receipt is passed over, so a Request to a subject the stream does not capture
// runs out of time though a subscriber of that subject answered it at once.
func TestARequestIsAnsweredByTheStreamsAcknowledgementAlone(t *testing.T) {
	t.Parallel()
	_, url, client := requestClient(t)
	window := client.WindowUntil(nil)

	stored := contracts.LegacyAgentSubject("ses_request_stored")
	if err := answerOf(t, window.Request(stored, forwardEnvelope("stored"), bus.RequestOptions{MsgID: bus.ForwardMsgID("stored", stored), Timeout: answeredTimeout(t)})); err != nil {
		t.Fatalf("a Request the stream acknowledged, with nobody subscribed to its subject, returned %v, want nil", err)
	}

	// No stream subject captures a role lane (bus.StreamSubjects), so the receipt below is the
	// only reply this Request gets.
	const uncaptured = "notifications.role.request-receipt"
	responder(t, url, uncaptured)
	// No shared wait: the row proves this Request runs out of its own 300 ms, the receipt passed over.
	err := answerOf(t, window.Request(uncaptured, forwardEnvelope("receipt"), bus.RequestOptions{MsgID: bus.ForwardMsgID("receipt", uncaptured), Timeout: 300 * time.Millisecond}))
	if !errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("a Request its receiver answered with an empty receipt returned %v, want ErrNotAcknowledged: the stream stored nothing of it", err)
	}
}

// A Request nobody answers ends when its timeout runs out, as not acknowledged, never as a lost
// connection: the server's no-responders answer is no acknowledgement and does not end the wait.
// The Request's timeout keeps its real timer, and the row reads the deadline that timer was armed
// for as the Request hands it over (WithRequestExpiry, which keeps the timer when it returns no
// channel): it lies its own timeout after the send, between the moments read before the send and
// after the timer was armed. The answer comes no sooner than that timeout after the send, and the
// row waits for it through the shared wait, so how long after the deadline the answer comes is the
// machine's load and no verdict of the row's.
func TestARequestNobodyAnswersIsNotAcknowledgedWithinItsTimeout(t *testing.T) {
	t.Parallel()
	const timeout = 300 * time.Millisecond
	armed := make(chan time.Time, 1)
	_, _, client := requestClient(t, bus.WithRequestExpiry(func(deadline time.Time) (<-chan time.Time, func()) {
		armed <- deadline
		return nil, nil
	}))

	started := time.Now()
	outcome := client.WindowUntil(nil).Request("notifications.role.request-nobody", forwardEnvelope("nobody"), bus.RequestOptions{MsgID: bus.ForwardMsgID("nobody", "notifications.role.request-nobody"), Timeout: timeout})
	deadline := testwait.Receive(t, "the Request to arm its timeout", armed)
	armedBy := time.Now()
	if deadline.Before(started.Add(timeout)) || deadline.After(armedBy.Add(timeout)) {
		t.Fatalf("the Request armed its timeout for %s, want its own %s after the send: between %s and %s", deadline, timeout, started.Add(timeout), armedBy.Add(timeout))
	}
	err := answerOf(t, outcome)
	elapsed := time.Since(started)
	if !errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("an unanswered Request returned %v, want ErrNotAcknowledged, not ErrUnavailable", err)
	}
	if elapsed < timeout {
		t.Fatalf("an unanswered Request returned after %s, before its %s timeout", elapsed, timeout)
	}
}

// A Request that ran out of time says whether its publish was confirmed: one whose flush confirmed
// the publish is not acknowledged alone, a request the server took and the stream stored nothing
// of, and one whose flush could not confirm it wraps ErrPublishUnconfirmed with the flush's own
// reason. A caller counts the two apart - Dispatch's outbox counts a role forward the stream did
// not acknowledge under `unanswered` and a forward that may never have left this process under
// `failed` - and both wrap ErrNotAcknowledged, so a caller that only backs the send off is
// unaffected.
//
// The confirmed Request's flush runs on a goroutine of its own, bounded by the request's deadline,
// and a timeout that came before that goroutine ran would end the flush unconfirmed, the verdict
// the scheduler's rather than the flush's. So both confirmed Requests have an hour to their
// deadline, and the test sets which of the two each settles first (WithRequestExpiry). The first
// runs out of time at once: its timeout waits for its flush, which the hour bounds, so the answer
// carries the flush's verdict however late the flush runs. The second runs out of time only once
// it has settled its flush, so it settles a flush that beat its timeout, every time. The frozen
// Request below keeps its timer.
func TestAnUnansweredRequestSaysWhetherItsPublishWasConfirmed(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server, _, client := requestClient(t, bus.WithRequestExpiry(func(time.Time) (<-chan time.Time, func()) {
		switch requests.Add(1) {
		case 1:
			expired := make(chan time.Time, 1)
			expired <- time.Now()
			return expired, nil
		case 2:
			expired := make(chan time.Time, 1)
			return expired, func() { expired <- time.Now() }
		}
		return nil, nil
	}))
	window := client.WindowUntil(nil)

	for _, name := range []string{"confirmed", "confirmed-flushed-first"} {
		subject := "notifications.role.request-" + name
		err := answerOf(t, window.Request(subject, forwardEnvelope(name),
			bus.RequestOptions{MsgID: bus.ForwardMsgID(name, subject), Timeout: time.Hour}))
		if !errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrPublishUnconfirmed) {
			t.Fatalf("an unanswered Request (%s) whose publish was confirmed returned %v, want ErrNotAcknowledged and not ErrPublishUnconfirmed", name, err)
		}
	}

	// A frozen server answers the flush's PING with nothing, so the flush runs out of the
	// request's own window while the connection stays connected: the publish is not known to have
	// been accepted.
	thaw := server.Freeze(t)
	// No shared wait: the row proves the flush runs out of this Request's own 500 ms window.
	err := answerOf(t, window.Request("notifications.role.request-unconfirmed", forwardEnvelope("unconfirmed"),
		bus.RequestOptions{MsgID: bus.ForwardMsgID("unconfirmed", "notifications.role.request-unconfirmed"), Timeout: 500 * time.Millisecond}))
	connected := client.Connected()
	thaw()
	if !connected {
		t.Fatal("the client lost its connection while the server was frozen; the Request says nothing about an unconfirmed flush")
	}
	if !errors.Is(err, bus.ErrPublishUnconfirmed) || !errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("an unanswered Request whose flush ran out of time returned %v, want ErrNotAcknowledged wrapping ErrPublishUnconfirmed", err)
	}
}

// Requests of one envelope to one subject under its ForwardMsgID leave the stream one copy however
// often they are sent, the repeat's duplicate acknowledgement still answering it; the same envelope
// to another subject is a copy of its own there.
func TestRequestsUnderOneMsgIDLeaveTheStreamOneCopy(t *testing.T) {
	t.Parallel()
	_, _, client := requestClient(t)
	window := client.WindowUntil(nil)
	item := forwardEnvelope("once")
	holder := contracts.LegacyAgentSubject("ses_request_once")
	other := contracts.LegacyAgentSubject("ses_request_other")

	for attempt := 1; attempt <= 2; attempt++ {
		opts := bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, holder), Timeout: answeredTimeout(t)}
		if err := answerOf(t, window.Request(holder, item, opts)); err != nil {
			t.Fatalf("attempt %d returned %v, want nil", attempt, err)
		}
	}
	opts := bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, other), Timeout: answeredTimeout(t)}
	if err := answerOf(t, window.Request(other, item, opts)); err != nil {
		t.Fatalf("the Request to the second subject returned %v, want nil", err)
	}

	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: "notifications.agent.>"})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if got := info.State.Subjects[holder]; got != 1 {
		t.Errorf("the stream holds %d copies on %s after two Requests, want 1", got, holder)
	}
	if got := info.State.Subjects[other]; got != 1 {
		t.Errorf("the stream holds %d copies on %s, want 1", got, other)
	}
}

// A Request whose connection is lost before an answer answers ErrUnavailable once the loss is
// seen, without waiting out its timeout, and a Request after it answers ErrUnavailable before
// sending anything.
//
// The request's flush is held until the client has lost the connection (WithBeforeRequestFlush),
// which is the interleaving a server that goes away right behind the publish has: nats.go clears
// its pending flushes as the connection turns reconnecting, so a flush begun after that waits out
// its whole timeout for a PONG no server sends. The loss is the answer either way, and it is given
// the moment the loss is seen. The request's own timeout is a day, so an answer before it is the
// loss and never a timeout.
//
// nats.go reports the loss on two goroutines: to the drain of the window's life, which ends that
// life (connLife), and to the client, whose disconnect callback wakes every caller waiting on its
// connection event (onDisconnect). The row forces the order in which the client hears first: the
// drain ends the life only once the client has run its disconnect hooks and the request's wait
// sleeps on a loss it has not yet seen (BeforeReportEndsLife, WithBeforeRequestWait). A wait on the
// life's end (lifeEnded) sleeps on it from its first turn and answers the moment the drain ends
// it. A wait woken by the client's event instead finds the life still current and sleeps on the
// client's next event, which never comes while the server stays down: it gives no answer, and the
// row's wait for that answer (testwait.Receive) gives up naming it.
func TestARequestWhoseConnectionIsLostAnswersUnavailable(t *testing.T) {
	t.Parallel()
	lost := make(chan struct{})
	// sleepsOn is the channel the request's wait last went to sleep on for the loss.
	var sleepsOn atomic.Pointer[<-chan struct{}]
	server, _, client := requestClient(t,
		bus.WithBeforeRequestFlush(func() { <-lost }),
		bus.WithBeforeRequestWait(func(loss <-chan struct{}) { sleepsOn.Store(&loss) }))
	heard := make(chan struct{})
	client.AddDisconnectHook(sync.OnceFunc(func() { close(heard) }))
	release := make(chan struct{})
	endLife := sync.OnceFunc(func() { close(release) })
	t.Cleanup(endLife)
	bus.BeforeReportEndsLife(client.Connection(), func() { <-release })
	window := client.WindowUntil(nil)

	pending := window.Request("notifications.role.request-lost", forwardEnvelope("lost"), bus.RequestOptions{MsgID: bus.ForwardMsgID("lost", "notifications.role.request-lost"), Timeout: 24 * time.Hour})
	server.Stop(t)
	testwait.Until(t, "the client to see the stopped server's connection lost", func() (string, bool) {
		conn := client.Connection()
		if conn == nil {
			return "the client holds no connection", true
		}
		status := conn.Status()
		return "the client's connection is " + status.String(), status != natsgo.CONNECTED
	})
	close(lost)
	testwait.Receive(t, "the client's disconnect hooks to run", heard)
	testwait.Until(t, "the request's wait to sleep on a loss it has not seen", func() (string, bool) {
		loss := sleepsOn.Load()
		if loss == nil {
			return "the wait has not slept yet", false
		}
		select {
		case <-*loss:
			return "the wait sleeps on a loss it has seen, and wakes", false
		default:
			return "the wait sleeps on a loss it has not seen", true
		}
	})
	endLife()
	err := testwait.Receive(t, "the answer of a Request whose window's life ended after the client heard of the loss", pending)
	if !errors.Is(err, bus.ErrUnavailable) || errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("a Request whose connection was lost returned %v, want ErrUnavailable", err)
	}

	select {
	case err := <-window.Request("notifications.role.request-lost", forwardEnvelope("after"), bus.RequestOptions{MsgID: bus.ForwardMsgID("after", "notifications.role.request-lost")}):
		if !errors.Is(err, bus.ErrUnavailable) {
			t.Fatalf("a Request on a lost window answered %v, want ErrUnavailable", err)
		}
	default:
		t.Fatal("a Request on a lost window returned with no answer, as if it had sent something")
	}
}

// A Request to a subject NATS does not accept is refused before anything is sent.
func TestARequestToASubjectNATSRefusesIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	_, _, client := requestClient(t)
	select {
	case err := <-client.WindowUntil(nil).Request("notifications.agent..bad", forwardEnvelope("bad"), bus.RequestOptions{MsgID: bus.ForwardMsgID("bad", "notifications.agent..bad")}):
		if !errors.Is(err, bus.ErrRefused) {
			t.Fatalf("a Request to an invalid subject answered %v, want ErrRefused", err)
		}
	default:
		t.Fatal("a Request to an invalid subject returned with no answer")
	}
}

// A Request the stream refuses is answered by that refusal the moment it comes back, not after
// the request's timeout: the stream answered, so a full stream's refusal reaches the caller as
// bus.ErrStreamFull, as it does through a window's PublishAsync, and never as
// bus.ErrNotAcknowledged, which says the stream gave no answer at all. Dispatch's outbox waits
// roleForwardAckTimeout for a role forward's
// answer, so a refusal left to that timeout holds the forward's whole chain for five seconds and
// is counted as a copy that might yet exist. The Request's timeout never fires here
// (WithRequestExpiry hands it a channel nothing sends on), so the refusal is the only thing that
// can answer it: a request that waited for its timeout instead would wait until the shared wait
// gives up, which fails the row naming the answer it waited for.
func TestARequestAFullStreamRefusesIsAnsweredByThatRefusalAtOnce(t *testing.T) {
	t.Parallel()
	const (
		limit = 16 << 10
		// timeout is the outbox's own wait for a role forward's answer (roleForwardAckTimeout).
		// Its timer never fires here; it still bounds the request's flush.
		timeout = 5 * time.Second
	)
	_, _, client := requestClient(t, bus.WithStreamMaxBytes(limit), bus.WithRequestExpiry(func(time.Time) (<-chan time.Time, func()) {
		return make(chan time.Time), nil
	}))
	bustest.FillStream(t, client)

	holder := contracts.LegacyAgentSubject("ses_request_full")
	item := forwardEnvelope("full")
	err := answerOf(t, client.WindowUntil(nil).Request(holder, item,
		bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, holder), Timeout: timeout}))
	if !errors.Is(err, bus.ErrStreamFull) || errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrRefused) {
		t.Fatalf("a Request the full stream refused = %v, want bus.ErrStreamFull and neither bus.ErrNotAcknowledged nor bus.ErrRefused", err)
	}
	t.Logf("the full stream's refusal answered the Request: %v", err)
}

// Many Requests in flight on one window, sent from several goroutines while others publish on it,
// are each answered by the stream's acknowledgement of their own copy.
func TestManyRequestsInFlightOnOneWindowEachTakeTheirOwnAnswer(t *testing.T) {
	t.Parallel()
	const senders = 20
	_, _, client := requestClient(t)
	subject := contracts.LegacyAgentSubject("ses_request_many")
	window := client.WindowUntil(nil)
	timeout := answeredTimeout(t)

	var wg sync.WaitGroup
	failures := make(chan error, 2*senders)
	for index := range senders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("many-%d", index)
			request := window.Request(subject, forwardEnvelope(name), bus.RequestOptions{MsgID: bus.ForwardMsgID(name, subject), Timeout: timeout})
			publish := window.PublishAsync(numberedEnvelope(orderedStreamTopic, index))
			if err := <-request; err != nil {
				failures <- fmt.Errorf("request %s: %w", name, err)
			}
			if err := <-publish; err != nil {
				failures <- fmt.Errorf("publish %d: %w", index, err)
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
}

// Probe answers whether the window's connection still answers: nil while its server answers a
// flush, ErrUnavailable when the flush runs out of time on a connection that stays connected (a
// silent server), and ErrUnavailable once the connection is lost. The client's window clock
// (probeClock) is the real clock, so a 200 ms Probe's flush has its 200 ms, though the Probe of a
// lost connection can answer before it flushes. The two Probes the row needs answered arm their
// flushes at the test's give-up, and the first also its pin's wait for a connection (the second
// finds the window pinned), each with no deadline under -timeout 0.
func TestProbeAnswersWhetherTheWindowsConnectionStillAnswers(t *testing.T) {
	t.Parallel()
	windows := newProbeClock(t)
	server, _, client := requestClient(t, bus.WithWindowClock(windows))
	window := client.WindowUntil(nil)
	answeredProbe := func(what string) {
		t.Helper()
		windows.atGiveUp.Store(true)
		defer windows.atGiveUp.Store(false)
		if err := window.Probe(answeredTimeout(t)); err != nil {
			t.Fatalf("%s returned %v, want nil", what, err)
		}
	}

	answeredProbe("a Probe of a live connection")

	thaw := server.Freeze(t)
	// No shared wait: the row proves the flush runs out of this 200 ms on a silent server.
	err := window.Probe(200 * time.Millisecond)
	thaw()
	if !errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a Probe of a silent server returned %v, want ErrUnavailable", err)
	}
	if !client.Connected() {
		t.Fatal("the client lost its connection while frozen; the Probe proves nothing about a silent server")
	}
	answeredProbe("a Probe once the server answers again")

	server.Stop(t)
	testwait.Until(t, "the client to see the stopped server's connection lost", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	// No shared wait: a Probe of a lost connection answers ErrUnavailable, at once or once 200 ms end.
	if err := window.Probe(200 * time.Millisecond); !errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a Probe of a lost connection returned %v, want ErrUnavailable", err)
	}
}

// probeClock is a window clock: the real clock, except that while atGiveUp is set it arms each of
// its timeouts at the test's give-up, and none under -timeout 0 (clocktest.TimeoutsAtGiveUp).
type probeClock struct {
	clock.Clock
	giveUp   clock.Clock
	atGiveUp atomic.Bool
}

func newProbeClock(t *testing.T) *probeClock {
	return &probeClock{Clock: clock.Real(), giveUp: clocktest.TimeoutsAtGiveUp(t, clock.Real())}
}

func (c *probeClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if c.atGiveUp.Load() {
		return c.giveUp.WithTimeout(ctx, d)
	}
	return c.Clock.WithTimeout(ctx, d)
}

// A window with a deadline (WindowUntil) writes nothing at or past it. Its first send, made while
// the client has no connection, waits for one only until the deadline, 200 ms on, and answers
// ErrWindowDeadline then, though the window's wait for a connection is otherwise 5 s. The client's
// windows run on a fake clock the row moves (WithWindowClock). The row waits for the send's wait
// for a connection to be armed on it (Armed) and requires it armed for the deadline: a wait armed
// for its 5 s is armed all the same, so the row's wait ends at once and that check fails the row
// then. Before each reading of the clock the row's wait reads the send's answer: a send that has
// returned arms no wait, so the row fails at once and prints that answer, where a wait on the
// clock alone would run on until testwait gives up near the test binary's deadline, naming the
// wait and not the answer. The row then moves the fake to the deadline, which ends the wait. The
// server starts again only once that send has answered, so the connection cannot come back before
// the deadline. The stream holds nothing it sent once the client is connected again. A window
// pinned to a live connection answers a send past its deadline the same way, at once.
func TestAWindowSendsNothingPastItsDeadline(t *testing.T) {
	t.Parallel()
	windows := clocktest.New(time.Now())
	server, _, client := requestClient(t, bus.WithWindowClock(windows))
	subject := contracts.LegacyAgentSubject("ses_window_deadline")
	server.Stop(t)
	testwait.Until(t, "the client to see the stopped server's connection lost", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})

	deadline := windows.Now().Add(200 * time.Millisecond)
	window := client.WindowUntil(func() time.Time { return deadline })
	item := forwardEnvelope("deadline")
	item.Topic = subject
	// The first send waits for its connection inside PublishAsync, so it is made on a goroutine of
	// its own while the row moves the window clock.
	sent := make(chan (<-chan error), 1)
	go func() { sent <- window.PublishAsync(item) }()
	armed := testwait.Until(t, "the send's wait for a connection to be armed on the window clock (the last read is the deadlines armed on it)", func() ([]time.Time, bool) {
		select {
		case outcome := <-sent:
			t.Fatalf("the send returned before it armed its wait for a connection on the window clock, and answered %v", answerOf(t, outcome))
		default:
		}
		armed := windows.Armed()
		return armed, len(armed) >= 1
	})
	if !armed[0].Equal(deadline) {
		t.Fatalf("the send's wait for a connection ends at %v on the window clock, want the window's deadline %v", armed, deadline)
	}
	windows.Set(deadline)
	err := answerOf(t, testwait.Receive(t, "the first send to end its wait for a connection", sent))
	if !errors.Is(err, bus.ErrWindowDeadline) || errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a send whose wait for a connection met the window's deadline answered %v, want ErrWindowDeadline and not ErrUnavailable", err)
	}
	err = answerOf(t, window.Request(subject, forwardEnvelope("deadline-request"), bus.RequestOptions{MsgID: bus.ForwardMsgID("deadline-request", subject), Timeout: answeredTimeout(t)}))
	if !errors.Is(err, bus.ErrWindowDeadline) {
		t.Fatalf("a Request past the window's deadline answered %v, want ErrWindowDeadline", err)
	}

	server.Start(t)
	testwait.Until(t, "the client to reconnect once its server started again", func() (bool, bool) {
		connected := client.Connected()
		return connected, connected
	})
	// The span runs past the latest moment a send held until the reconnect is woken: the client's
	// wait for a reconnect re-reads the connection's status every bus.ReconnectRecheck when the
	// reconnect's event is queued behind a slower callback. Half a second beyond it is for the
	// woken send's write.
	testwait.Span(t, bus.ReconnectRecheck+500*time.Millisecond, "a send the window held until the reconnect would be written by the window's own goroutine once the connection is back, woken by the reconnect's event or, at the latest, by the wait's re-read of the connection every bus.ReconnectRecheck: the client keeps no reconnect buffer, so no state the client or the server reports shows it and a message sent after the reconnect is not ordered after it")
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if got := info.State.Subjects[subject]; got != 0 {
		t.Fatalf("the stream holds %d messages the window sent past its deadline, want none", got)
	}

	pinned := windows.Now().Add(time.Hour)
	live := client.WindowUntil(func() time.Time { return pinned })
	// This window's first send pins it, waiting for a connection on the window clock, which nothing
	// moves now, so it too is made on a goroutine of its own and a pin that never comes fails the
	// row naming it.
	liveSent := make(chan (<-chan error), 1)
	go func() { liveSent <- live.PublishAsync(item) }()
	if err := answerOf(t, testwait.Receive(t, "the first send of a window with an hour to its deadline to pin the live connection", liveSent)); err != nil {
		t.Fatalf("a send before the window's deadline answered %v, want nil", err)
	}
	pinned = windows.Now()
	if err := answerOf(t, live.PublishAsync(item)); !errors.Is(err, bus.ErrWindowDeadline) {
		t.Fatalf("a send of a pinned window past its deadline answered %v, want ErrWindowDeadline", err)
	}
}
