package bus_test

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requestClient starts a NATS server of the test's own and connects a client that owns the
// notification stream, which captures every agent subject, under options of the test's own,
// through bus.ConnectLettingRetries, whose JetStream requests wait to the test's give-up
// (bus.Answered) unless options set a wait of their own.
func requestClient(t *testing.T, options ...bus.ConnectOption) (*testnats.Server, string, *bus.Client) {
	t.Helper()
	server, url := testnats.Start(t)
	client, err := bus.ConnectLettingRetries(t, bus.ConnectOwningStream, []string{url}, bus.Answered(t, options...)...)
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
// receipt, which answers no Request: nothing but the stream does. Right behind each receipt it
// publishes an empty message to marker on the same connection (markers).
func responder(t *testing.T, url, subject, marker string) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe(subject, func(message *natsgo.Msg) {
		_ = message.Respond(nil)
		_ = conn.Publish(marker, nil)
	}); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the responder's subscription: %v", err)
	}
}

// markers subscribes the client's connection to a subject of its own, named for name, and returns
// that subject and the channel its messages come in on, once the server holds the subscription. A
// marker sent there on one connection, behind a message that has the server send the client a
// reply to a Request, reaches the client after that reply: behind a responder's receipt, on the
// responder's connection, or behind the Request itself, on the client's own, for the
// no-responders answer the server makes to it. The server reads one connection's messages in the
// order that connection sent them and writes what each has it send the client in that order, and
// the client's connection hands each message to its subscription in the order it read them. So
// once the marker is in, the reply is in the Request's inbox, or the Request has read it.
func markers(t *testing.T, client *bus.Client, name string) (string, <-chan *natsgo.Msg) {
	t.Helper()
	subject := "request-test.marker." + name
	in := make(chan *natsgo.Msg, requestMarkers)
	conn := client.Connection()
	if _, err := conn.ChanSubscribe(subject, in); err != nil {
		t.Fatalf("subscribe the client's connection to the marker: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the client's subscription to the marker: %v", err)
	}
	return subject, in
}

// requestMarkers is how many markers a markers channel holds unread: a row sends one, and nats.go
// drops a message that finds the channel full, reporting a slow consumer as the connection's last
// error, which a Request's flush reads (confirmPublished).
const requestMarkers = 4

// armedBehind waits until a Request's timeout is armed on acknowledgements and the marker sent
// behind its reply is in (markers), and returns the deadlines armed on acknowledgements then. It
// reads the Request's answer before each reading: a Request that has answered arms nothing more,
// so the row fails at once and prints that answer, where a wait for the two alone would run on
// until testwait gives up near the test binary's deadline, naming them and not the answer.
func armedBehind(t *testing.T, acknowledgements *clocktest.Fake, marker <-chan *natsgo.Msg, outcome <-chan error, what string) []time.Time {
	t.Helper()
	marked := false
	return testwait.Until(t, what+" (the last read is the deadlines armed on the acknowledgement clock)", func() ([]time.Time, bool) {
		failIfReturned(t, "the Request", "its timeout was armed and the marker behind its reply came in", outcome)
		if !marked {
			select {
			case <-marker:
				marked = true
			default:
			}
		}
		armed := acknowledgements.Armed()
		return armed, marked && len(armed) >= 1
	})
}

// answerOf is outcome's answer.
func answerOf(t *testing.T, outcome <-chan error) error {
	t.Helper()
	return testwait.Receive(t, "the answer to the window's send", outcome)
}

// A Request is answered by the stream's acknowledgement of the copy it stored, and by nothing
// else. An empty receipt is passed over, so a Request to a subject the stream does not capture
// runs out of time though a subscriber of that subject answered it at once.
//
// The client's Requests time out on a fake clock (WithPublishAcknowledgementClock). The row never
// moves it while the stored Request waits, so only the stream's acknowledgement answers that one.
// The receipt's Request arms its timeout there, its own 300 ms on, and the row waits for that arm
// and for a marker the responder publishes right behind its receipt (markers), so the receipt has
// reached the Request by then (armedBehind). Only then does the row stand the fake just before the
// timeout, where the Request must still wait, its timeout still armed and no answer given, and move
// it to the timeout, which answers ErrNotAcknowledged (EndsOnlyAt). A Request that took the receipt
// for its answer ends before that: on the wait that read it, or at the timeout, which reads every
// reply already in (drained) before it answers.
func TestARequestIsAnsweredByTheStreamsAcknowledgementAlone(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	_, url, client := requestClient(t, bus.WithPublishAcknowledgementClock(acknowledgements),
		bus.WithWindowClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))
	window := client.WindowUntil(nil)

	stored := contracts.LegacyAgentSubject("ses_request_stored")
	if err := answerOf(t, window.Request(stored, forwardEnvelope("stored"), bus.RequestOptions{MsgID: bus.ForwardMsgID("stored", stored), Timeout: 2 * time.Second})); err != nil {
		t.Fatalf("a Request the stream acknowledged, with nobody subscribed to its subject, returned %v, want nil", err)
	}

	// No stream subject captures a role lane (bus.StreamSubjects), so the receipt below is the
	// only reply this Request gets.
	const (
		uncaptured = "notifications.role.request-receipt"
		timeout    = 300 * time.Millisecond
	)
	marker, marked := markers(t, client, "receipt")
	responder(t, url, uncaptured, marker)
	due := acknowledgements.Now().Add(timeout)
	outcome := window.Request(uncaptured, forwardEnvelope("receipt"), bus.RequestOptions{MsgID: bus.ForwardMsgID("receipt", uncaptured), Timeout: timeout})
	if armed := armedBehind(t, acknowledgements, marked, outcome, "the Request its receiver answers to arm its timeout on the acknowledgement clock, and the responder's marker, sent behind the receipt, to come in"); !slices.ContainsFunc(armed, due.Equal) {
		t.Fatalf("the Request armed its timeout for %v on the acknowledgement clock, want its own %s on, %v", armed, timeout, due)
	}
	err := bus.EndsOnlyAt(t, acknowledgements, due, "the timeout of the Request its receiver answered with an empty receipt", outcome)
	if !errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("a Request its receiver answered with an empty receipt returned %v, want ErrNotAcknowledged: the stream stored nothing of it", err)
	}
}

// A Request nobody answers ends when its timeout runs out, as not acknowledged, never as a lost
// connection: the server's no-responders answer is no acknowledgement and does not end the wait.
//
// The Request's timeout runs on a fake clock (WithPublishAcknowledgementClock), which nothing
// moves before the Request arms it. The row publishes a marker on the client's connection right
// behind the Request, so the server's no-responders answer to the Request has reached it once the
// marker is in (markers), and waits for that and for the Request's arm (armedBehind). It requires
// the one deadline armed there to be the Request's own, its 300 ms from the fake's moment, then
// stands the fake just before that deadline, where the Request must still wait, its timeout still
// armed and no answer given, and moves it to the deadline, which answers the Request (EndsOnlyAt).
// So the Request answers at its own timeout and no sooner, read from the order of the arm, the
// stand and the move, not from a clock.
func TestARequestNobodyAnswersIsNotAcknowledgedWithinItsTimeout(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.role.request-nobody"
		timeout = 300 * time.Millisecond
	)
	acknowledgements := clocktest.New(time.Now())
	_, _, client := requestClient(t, bus.WithPublishAcknowledgementClock(acknowledgements),
		bus.WithWindowClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))
	marker, marked := markers(t, client, "nobody")

	due := acknowledgements.Now().Add(timeout)
	outcome := client.WindowUntil(nil).Request(subject, forwardEnvelope("nobody"), bus.RequestOptions{MsgID: bus.ForwardMsgID("nobody", subject), Timeout: timeout})
	if err := client.Connection().Publish(marker, nil); err != nil {
		t.Fatalf("publish the marker behind the Request: %v", err)
	}
	armed := armedBehind(t, acknowledgements, marked, outcome, "the Request to arm its timeout on the acknowledgement clock, and the marker published behind it to come in")
	if len(armed) != 1 || !armed[0].Equal(due) {
		t.Fatalf("the Request armed its timeout for %v on the acknowledgement clock, want its own %s on, %v alone", armed, timeout, due)
	}
	err := bus.EndsOnlyAt(t, acknowledgements, due, "the Request's timeout", outcome)
	if !errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("an unanswered Request returned %v, want ErrNotAcknowledged, not ErrUnavailable", err)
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
// A Request's flush runs on a goroutine of its own, bounded by the request's deadline, and a flush
// that ran out of that would end unconfirmed, the verdict the scheduler's rather than the flush's.
// So each Request has an hour to its deadline. Its timeout runs on a fake clock the row moves
// (WithPublishAcknowledgementClock), and its flush's own timeout on a second fake the row moves
// (WithWindowClock, flushWithin). Each flush waits until the row lets it begin
// (WithBeforeRequestFlush), and the row lets it begin only once its Request has armed its timeout,
// so no flush has returned before the row sets which of the two comes first. Each of the row's
// waits reads the Request's answer too, so a Request that answered early fails the row at once and
// prints it.
//
// The first Request's timeout fires while its flush is held: it has not answered then, since its
// timeout waits for its flush, and once the row lets the flush begin the answer carries the flush's
// verdict. The second Request's flush is let go first, and the row moves its clock past its timeout
// only once that Request has marked the flush settled (WithRequestFlushSettled, which names the
// Request's subject, so no other Request's mark stands for it), standing the clock just before the
// timeout first, where the Request still waits, so it settles a flush that beat its timeout, every
// time. The third Request's server is frozen: its flush arms its timeout on the window clock and no
// answer to it comes. The row fires the Request's timeout first, which has not answered then, and
// then moves the window clock to the flush's timeout, which leaves the publish unconfirmed while the
// connection stays connected.
func TestAnUnansweredRequestSaysWhetherItsPublishWasConfirmed(t *testing.T) {
	t.Parallel()
	start := time.Now()
	acknowledgements := clocktest.New(start)
	windows := clocktest.New(start)
	letFlush := make(chan struct{}, 1)
	over := make(chan struct{})
	// settled takes the mark of the one Request the row moves the clock past only once it has
	// settled its flush (WithRequestFlushSettled), and no other Request's.
	const flushedFirst = "confirmed-flushed-first"
	settled := make(chan struct{}, 1)
	// subjectOf is the subject of the Request named name.
	subjectOf := func(name string) string { return "notifications.role.request-" + name }
	server, _, client := requestClient(t,
		bus.WithPublishAcknowledgementClock(acknowledgements),
		bus.WithWindowClock(windows),
		bus.WithBeforeRequestFlush(func() {
			select {
			case <-letFlush:
			case <-over:
			}
		}),
		bus.WithRequestFlushSettled(func(subject string) {
			if subject != subjectOf(flushedFirst) {
				return
			}
			select {
			case settled <- struct{}{}:
			default:
			}
		}))
	t.Cleanup(func() { close(over) })
	window := client.WindowUntil(nil)
	// request sends the Request named name and returns its answer and its timeout's deadline on the
	// acknowledgement clock, once the Request has armed the timeout there, its flush still held.
	request := func(name string) (<-chan error, time.Time) {
		t.Helper()
		subject := subjectOf(name)
		due := acknowledgements.Now().Add(time.Hour)
		outcome := window.Request(subject, forwardEnvelope(name), bus.RequestOptions{MsgID: bus.ForwardMsgID(name, subject), Timeout: time.Hour})
		testwait.Until(t, "the Request ("+name+") to arm its timeout on the acknowledgement clock, its flush held (the last read is the deadlines armed there)", func() ([]time.Time, bool) {
			failIfReturned(t, "the Request ("+name+")", "it armed its timeout", outcome)
			armed := acknowledgements.Armed()
			return armed, slices.ContainsFunc(armed, due.Equal)
		})
		return outcome, due
	}
	confirmed := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrPublishUnconfirmed) {
			t.Fatalf("an unanswered Request (%s) whose publish was confirmed returned %v, want ErrNotAcknowledged and not ErrPublishUnconfirmed", name, err)
		}
	}

	outcome, due := request("confirmed")
	acknowledgements.Set(due)
	bus.RequireNothingYet(t, outcome, "the answer of the Request (confirmed) whose timeout fired while its flush was held")
	letFlush <- struct{}{}
	confirmed("confirmed", answerOf(t, outcome))

	outcome, due = request(flushedFirst)
	letFlush <- struct{}{}
	testwait.Until(t, "the Request ("+flushedFirst+") to settle its flush (WithRequestFlushSettled)", func() (struct{}, bool) {
		failIfReturned(t, "the Request ("+flushedFirst+")", "it settled its flush", outcome)
		select {
		case <-settled:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	confirmed(flushedFirst, bus.EndsOnlyAt(t, acknowledgements, due, "the timeout of the Request ("+flushedFirst+"), its flush settled", outcome))

	// A frozen server answers the flush's PING with nothing, so the flush runs out of its own
	// timeout while the connection stays connected: the publish is not known to have been
	// accepted.
	thaw := server.Freeze(t)
	t.Cleanup(thaw)
	outcome, due = request("unconfirmed")
	letFlush <- struct{}{}
	flushArmed := testwait.Until(t, "the flush of the Request (unconfirmed) to arm its timeout on the window clock, its server frozen (the last read is the deadlines armed there)", func() ([]time.Time, bool) {
		failIfReturned(t, "the Request (unconfirmed)", "its flush armed its timeout", outcome)
		armed := windows.Armed()
		return armed, len(armed) >= 1
	})
	acknowledgements.Set(due)
	bus.RequireNothingYet(t, outcome, "the answer of the Request (unconfirmed) whose timeout fired while its flush, to a frozen server, was out")
	windows.Set(flushArmed[len(flushArmed)-1])
	err := answerOf(t, outcome)
	connected := client.Connected()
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
//
// The stream answers every Request here, and no Request's timeout is under test: each ends only
// after every wait of the row has given up (beyondTheWaits), so a stream that acknowledges late
// makes the row slower and never fails it, and a Request it never answers fails the row at the
// shared wait for its answer (answerOf), naming it. The copies are counted in the server itself
// (StoredOn), within the shared wait's end (testnats.Context), and not within the client's own wait
// for a JetStream answer.
func TestRequestsUnderOneMsgIDLeaveTheStreamOneCopy(t *testing.T) {
	t.Parallel()
	server, _, client := requestClient(t, bus.WithWindowClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))
	window := client.WindowUntil(nil)
	timeout := beyondTheWaits(t)
	item := forwardEnvelope("once")
	holder := contracts.LegacyAgentSubject("ses_request_once")
	other := contracts.LegacyAgentSubject("ses_request_other")

	for attempt := 1; attempt <= 2; attempt++ {
		opts := bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, holder), Timeout: timeout}
		if err := answerOf(t, window.Request(holder, item, opts)); err != nil {
			t.Fatalf("attempt %d returned %v, want nil", attempt, err)
		}
	}
	opts := bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, other), Timeout: timeout}
	if err := answerOf(t, window.Request(other, item, opts)); err != nil {
		t.Fatalf("the Request to the second subject returned %v, want nil", err)
	}

	ctx := testnats.Context(t)
	if got := server.StoredOn(t, ctx, bus.Stream, holder); got != 1 {
		t.Errorf("the stream holds %d copies on %s after two Requests, want 1", got, holder)
	}
	if got := server.StoredOn(t, ctx, bus.Stream, other); got != 1 {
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
// row's wait for one (testwait) lasts until the test binary's deadline less testwait's margin, or
// under -timeout 0 a day, the request's own timeout, and fails the row either way.
func TestARequestWhoseConnectionIsLostAnswersUnavailable(t *testing.T) {
	t.Parallel()
	lost := make(chan struct{})
	// sleepsOn is the channel the request's wait last went to sleep on for the loss.
	var sleepsOn atomic.Pointer[<-chan struct{}]
	server, _, client := requestClient(t,
		bus.WithWindowClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))),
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
	if err := testwait.Receive(t, "the answer of the Request whose window's life ended after the client heard of the loss", pending); !errors.Is(err, bus.ErrUnavailable) || errors.Is(err, bus.ErrNotAcknowledged) {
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
// roleForwardAckTimeout for a role forward's answer, so a refusal left to that timeout holds the
// forward's whole chain for five seconds and is counted as a copy that might yet exist. The
// Request's timeout runs on a fake clock the row never moves (WithPublishAcknowledgementClock), so
// it never fires, and the refusal is the only thing that can answer the Request: a request that
// waited for its timeout instead would wait until the shared wait gives up, which fails the row
// naming the answer it waited for.
func TestARequestAFullStreamRefusesIsAnsweredByThatRefusalAtOnce(t *testing.T) {
	t.Parallel()
	const (
		limit = 16 << 10
		// timeout is the outbox's own wait for a role forward's answer (roleForwardAckTimeout).
		// Its timer, on the acknowledgement fake, never fires here. A separate window fake keeps
		// the first pin and request's flush from timing out before the shared give-up.
		timeout = 5 * time.Second
	)
	_, _, client := requestClient(t, bus.WithStreamMaxBytes(limit),
		bus.WithPublishAcknowledgementClock(clocktest.New(time.Now())),
		bus.WithWindowClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))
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
//
// Each sender hands the row its Request's and its publish's answers once it has sent both, and the
// row reads every answer through the shared wait, which fails the row naming an answer that never
// comes. No Request's timeout is under test: each ends only after every wait of the row has given
// up (beyondTheWaits), so a stream that acknowledges late makes the row slower and never fails it.
// Each send's wait for its acknowledgement (publishAcknowledgementTimeout) runs on an
// acknowledgement clock the row never moves (WithPublishAcknowledgementClock), so only the
// stream's acknowledgement answers it.
func TestManyRequestsInFlightOnOneWindowEachTakeTheirOwnAnswer(t *testing.T) {
	t.Parallel()
	const senders = 20
	_, _, client := requestClient(t, bus.WithPublishAcknowledgementClock(clocktest.Held()),
		bus.WithWindowClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))
	subject := contracts.LegacyAgentSubject("ses_request_many")
	window := client.WindowUntil(nil)
	timeout := beyondTheWaits(t)

	type sent struct {
		name             string
		index            int
		request, publish <-chan error
	}
	sends := make(chan sent, senders)
	for index := range senders {
		go func() {
			name := fmt.Sprintf("many-%d", index)
			request := window.Request(subject, forwardEnvelope(name), bus.RequestOptions{MsgID: bus.ForwardMsgID(name, subject), Timeout: timeout})
			publish := window.PublishAsync(numberedEnvelope(orderedStreamTopic, index))
			sends <- sent{name: name, index: index, request: request, publish: publish}
		}()
	}
	for range senders {
		sender := testwait.Receive(t, "a sender to have sent its Request and its publish", sends)
		if err := testwait.Receive(t, "the answer to request "+sender.name, sender.request); err != nil {
			t.Errorf("request %s: %v", sender.name, err)
		}
		if err := testwait.Receive(t, fmt.Sprintf("the answer to publish %d", sender.index), sender.publish); err != nil {
			t.Errorf("publish %d: %v", sender.index, err)
		}
	}
}

// Probe answers whether the window's connection still answers: nil while its server answers a
// flush, ErrUnavailable when the flush runs out of time on a connection that stays connected (a
// silent server), and ErrUnavailable once the connection is lost.
//
// The client's windows run on a fake clock the row moves (WithWindowClock), on which a probe's
// flush times out (probeFlush). The probes of a live connection have timeouts the row never moves
// the fake to, so a server that answers late makes them answer later and never fails them; each
// probe the row makes itself is waited for through the shared wait (testwait.Returns), which fails
// the row naming a probe that never returns. The probe of the silent server runs on a goroutine of
// its own. The row waits for its flush's timeout to be armed on the fake for the probe's own 200 ms,
// reading the probe's answer as it waits, so a probe that answered first fails the row at once and
// prints it, and requires the probe unanswered then, with the server silent and the fake short of
// that timeout; only then does it move the fake to the timeout, so the ErrUnavailable the probe
// answers is the timeout's, read from the order of the two and not from a clock.
//
// Once the server stops, the row waits for the client to see the connection lost and then for the
// life the window pinned to end (bus.WindowLifeEnded): connLife's drain ends that life on a
// goroutine of its own as it takes nats.go's report of the loss, and the client hears of the loss
// on nats.go's callback goroutine, so either can come first. Only then does it probe the lost
// connection, which its pin answers ErrUnavailable without a flush. A probe whose pin still read
// the old life as current would flush a reconnecting connection, whose flush timeout is on the
// window fake the row no longer moves, and never return. The client's own clock (WithClock) is a
// fake that nothing moves before the test's give-up (bus.MovedAtTheGiveUp), which holds off every
// client timer, its life check (lifeCheckEvery) among them: the stopped server's relay still takes
// each redial, which nats.go counts as a reconnect before the handshake fails, so the check would
// end the life too. So a window whose life does not end at nats.go's report fails the row at that
// wait's give-up.
func TestProbeAnswersWhetherTheWindowsConnectionStillAnswers(t *testing.T) {
	t.Parallel()
	const silentTimeout = 200 * time.Millisecond
	windows := clocktest.New(time.Now())
	server, _, client := requestClient(t, bus.WithWindowClock(windows), bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.Held())))
	window := client.WindowUntil(nil)
	probe := func(what string, timeout time.Duration) error {
		t.Helper()
		var err error
		testwait.Returns(t, what, func() { err = window.Probe(timeout) })
		return err
	}

	if err := probe("the Probe of a live connection to return", time.Second); err != nil {
		t.Fatalf("a Probe of a live connection returned %v, want nil", err)
	}

	thaw := server.Freeze(t)
	t.Cleanup(thaw)
	timesOut := windows.Now().Add(silentTimeout)
	probed := make(chan error, 1)
	go func() { probed <- window.Probe(silentTimeout) }()
	testwait.Until(t, "the flush timeout of the Probe of a silent server to be armed, its own 200 ms on the window clock (the last read is the deadlines armed there)", func() ([]time.Time, bool) {
		failIfReturned(t, "the Probe of a silent server", "its flush timeout was armed on the window clock", probed)
		armed := windows.Armed()
		return armed, slices.ContainsFunc(armed, timesOut.Equal)
	})
	bus.RequireNothingYet(t, probed, "the answer of the Probe of a silent server")
	windows.Set(timesOut)
	err := testwait.Receive(t, "the Probe of a silent server to answer once the window clock reached its timeout", probed)
	thaw()
	if !errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a Probe of a silent server returned %v, want ErrUnavailable", err)
	}
	if !client.Connected() {
		t.Fatal("the client lost its connection while frozen; the Probe proves nothing about a silent server")
	}
	if err := probe("the Probe once the server answers again to return", time.Second); err != nil {
		t.Fatalf("a Probe once the server answers again returned %v, want nil", err)
	}

	server.Stop(t)
	testwait.Until(t, "the client to see the stopped server's connection lost", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	testwait.Receive(t, "the life the window pinned to end once the server stopped, as connLife's drain takes nats.go's report of the loss (bus.WindowLifeEnded)", bus.WindowLifeEnded(window))
	if err := probe("the Probe of a lost connection to return", silentTimeout); !errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a Probe of a lost connection returned %v, want ErrUnavailable", err)
	}
}

var (
	// traceHeader and traceStarter read a goroutine's trace: its own id, from its header line, and
	// the id of the goroutine that started it, from its "created by" line.
	traceHeader  = regexp.MustCompile(`^goroutine (\d+) \[`)
	traceStarter = regexp.MustCompile(`\ncreated by \S+ in goroutine (\d+)\n`)
)

// startedBy returns the header line of every goroutine still running that the goroutine numbered
// root (goroutinetest.ID) started, and of every goroutine one of those started, and so on, root's
// own while it has yet to return. It reads one dump of every goroutine (goroutinetest.Traces): each
// trace names the goroutine that started it ("created by <function> in goroutine <id>"), and still
// names it once that one has returned, so a goroutine root started is found once root has returned
// too, and a goroutine of another test running in parallel is never taken. It walks from root
// through goroutines still running alone: a goroutine whose starter, root aside, has returned names
// a goroutine the dump no longer holds, and is not found.
func startedBy(root uint64) []string {
	type goroutine struct {
		id, starter uint64
		header      string
	}
	var all []goroutine
	for _, trace := range goroutinetest.Traces() {
		header, _, _ := strings.Cut(trace, "\n")
		own := traceHeader.FindStringSubmatch(header)
		if own == nil {
			continue
		}
		g := goroutine{header: header}
		g.id, _ = strconv.ParseUint(own[1], 10, 64)
		if starter := traceStarter.FindStringSubmatch(trace); starter != nil {
			g.starter, _ = strconv.ParseUint(starter[1], 10, 64)
		}
		all = append(all, g)
	}
	family := map[uint64]bool{root: true}
	for grew := true; grew; {
		grew = false
		for _, g := range all {
			if !family[g.id] && family[g.starter] {
				family[g.id], grew = true, true
			}
		}
	}
	var left []string
	for _, g := range all {
		if family[g.id] {
			left = append(left, g.header)
		}
	}
	return left
}

// A window with a deadline (WindowUntil) writes nothing at or past it. Its first send, made while
// the client has no connection, waits for one only until the deadline, 200 ms on, and answers
// ErrWindowDeadline then, though the window's wait for a connection is otherwise 5 s. The client's
// windows run on a fake clock the row moves (WithWindowClock). The row waits for the send's wait
// for a connection to be armed on it (Armed) and requires it armed for the deadline: a wait armed
// for its 5 s is armed all the same, so the row's wait ends at once and that check fails the row
// then. Before each reading of a clock the row's wait reads the send's answer: a send that has
// returned arms no wait, so the row fails at once and prints that answer, where a wait on the
// clock alone would run on until testwait gives up near the test binary's deadline, naming the
// wait and not the answer. The row then moves the fake to the deadline, which ends the wait. The
// server starts again only once that send has answered, so the connection cannot come back before
// the deadline. A window pinned to a live connection answers a send past its deadline the same
// way, at once.
//
// The stream holds nothing the window sent past its deadline, which the row reads from the state
// that would write such a send and from a marker sent after the reconnect, with no span. Such a
// send is written once the connection is back only if something of it still waits for the
// connection then, or if nats.go held it for the reconnect. So the server starts again only once
// nothing of the send is left: the send's goroutine, and every goroutine it started, has returned
// (startedBy), and no wait of the client for a connection (ensureConnWithContext, awaitConnected)
// is in progress. startedBy walks through goroutines still running alone, so it misses a goroutine
// whose starter, the send's own goroutine aside, has returned, which covers this row: the failed
// send never reaches its write, so it starts no goroutine to wait for the stream's answer
// (outcomeOf); the goroutine its pin waits for a connection on (Bounded) is a direct child of the
// send's goroutine, found whether or not that one has returned; the goroutines that wait starts
// only read the connection's status (readWithin) and write nothing, since the connection
// reconnects and never closes (MaxReconnect -1), so the wait dials none of its own; and a write
// nats.go held for the reconnect is caught by the marker below. Each wait for a connection re-reads
// the connection on the client's own clock (reconnectRecheck, WithClock), a second fake that
// nothing moves before the test's give-up (bus.MovedAtTheGiveUp), which holds every client timer,
// so a wait in progress shows there as a recheck armed one bus.ReconnectRecheck past the fake's
// moment, gone once the wait ends; the row reads the first send's own wait there as it blocks, the
// control that this state shows a wait. Once the client has reconnected, the window pinned to the
// live connection sends the marker, a message of its own on the same subject, on the client's
// connection, on which nats.go writes what it held for the reconnect ahead of anything sent after
// it. Once the stream has acknowledged the marker, the server itself (StoredOn) holds the marker
// alone on that subject: a send held for the reconnect would be stored ahead of it. The marker's
// wait for its acknowledgement runs on an acknowledgement clock the row never moves
// (WithPublishAcknowledgementClock), so only the stream's acknowledgement answers it.
func TestAWindowSendsNothingPastItsDeadline(t *testing.T) {
	t.Parallel()
	windows := clocktest.New(time.Now())
	own := bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
	recheck := own.Now().Add(bus.ReconnectRecheck)
	server, _, client := requestClient(t, bus.WithWindowClock(windows), bus.WithClock(own), bus.WithReconnectWait(bus.ShortReconnectWait), bus.WithPublishAcknowledgementClock(clocktest.Held()))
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
	sending := make(chan uint64, 1)
	sent := make(chan (<-chan error), 1)
	go func() {
		sending <- goroutinetest.ID()
		sent <- window.PublishAsync(item)
	}()
	sender := testwait.Receive(t, "the first send's goroutine to start", sending)
	// sendReturned fails the row at once, printing the send's answer, when the send has returned
	// while the row waits for a wait of the send's to be armed on a clock: a send that returned arms
	// none, and a wait on the clock alone would run on until testwait gives up.
	sendReturned := func(waitingFor string) {
		t.Helper()
		select {
		case outcome := <-sent:
			t.Fatalf("the send returned before it armed %s, and answered %v", waitingFor, answerOf(t, outcome))
		default:
		}
	}
	armed := testwait.Until(t, "the send's wait for a connection to be armed on the window clock (the last read is the deadlines armed on it)", func() ([]time.Time, bool) {
		sendReturned("its wait for a connection on the window clock")
		armed := windows.Armed()
		return armed, len(armed) >= 1
	})
	if !armed[0].Equal(deadline) {
		t.Fatalf("the send's wait for a connection ends at %v on the window clock, want the window's deadline %v", armed, deadline)
	}
	testwait.Until(t, "control: the send's recheck of the connection on the client's clock, armed as its wait for the reconnect blocks (the last read is the deadlines armed on it)", func() ([]time.Time, bool) {
		sendReturned("its recheck of the connection on the client's clock")
		armed := own.Armed()
		return armed, slices.ContainsFunc(armed, recheck.Equal)
	})
	windows.Set(deadline)
	err := answerOf(t, testwait.Receive(t, "the first send to end its wait for a connection", sent))
	if !errors.Is(err, bus.ErrWindowDeadline) || errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a send whose wait for a connection met the window's deadline answered %v, want ErrWindowDeadline and not ErrUnavailable", err)
	}
	err = answerOf(t, window.Request(subject, forwardEnvelope("deadline-request"), bus.RequestOptions{MsgID: bus.ForwardMsgID("deadline-request", subject), Timeout: time.Second}))
	if !errors.Is(err, bus.ErrWindowDeadline) {
		t.Fatalf("a Request past the window's deadline answered %v, want ErrWindowDeadline", err)
	}
	testwait.Until(t, "nothing of the first send to be left once the window's sends have answered: its goroutine and every goroutine it started returned, and no wait of the client for a connection in progress", func() (string, bool) {
		left := startedBy(sender)
		armed := own.Armed()
		waiting := slices.ContainsFunc(armed, recheck.Equal)
		return fmt.Sprintf("goroutines of the first send still running: %q; the client's clock holds %v, a wait's recheck at %v among them: %t", left, armed, recheck, waiting), len(left) == 0 && !waiting
	})

	server.Start(t)
	testwait.Until(t, "the client to reconnect once its server started again", func() (bool, bool) {
		connected := client.Connected()
		return connected, connected
	})
	pinned := windows.Now().Add(time.Hour)
	live := client.WindowUntil(func() time.Time { return pinned })
	marker := forwardEnvelope("deadline-marker")
	marker.Topic = subject
	// This window's first send pins it, waiting for a connection on the window clock, which nothing
	// moves now, so it too is made on a goroutine of its own and a pin that never comes fails the
	// row naming it.
	liveSent := make(chan (<-chan error), 1)
	go func() { liveSent <- live.PublishAsync(marker) }()
	if err := answerOf(t, testwait.Receive(t, "the first send of a window with an hour to its deadline, the marker, to pin the live connection", liveSent)); err != nil {
		t.Fatalf("a send before the window's deadline answered %v, want nil", err)
	}
	if got := server.StoredOn(t, testnats.Context(t), bus.Stream, subject); got != 1 {
		t.Fatalf("the stream holds %d messages on %s once it acknowledged the marker sent after the reconnect, want the marker alone: the window wrote past its deadline", got, subject)
	}
	pinned = windows.Now()
	if err := answerOf(t, live.PublishAsync(item)); !errors.Is(err, bus.ErrWindowDeadline) {
		t.Fatalf("a send of a pinned window past its deadline answered %v, want ErrWindowDeadline", err)
	}
}
