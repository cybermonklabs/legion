package bus_test

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
// notification stream, which captures every agent subject, under options of the test's own.
func requestClient(t *testing.T, options ...bus.ConnectOption) (*testnats.Server, string, *bus.Client) {
	t.Helper()
	server, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url}, options...)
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

// A Request is answered by the stream's acknowledgement of the copy it stored, and by nothing
// else. An empty receipt is passed over, so a Request to a subject the stream does not capture
// runs out of time though a subscriber of that subject answered it at once.
func TestARequestIsAnsweredByTheStreamsAcknowledgementAlone(t *testing.T) {
	t.Parallel()
	_, url, client := requestClient(t)
	window := client.WindowUntil(nil)

	stored := contracts.LegacyAgentSubject("ses_request_stored")
	if err := answerOf(t, window.Request(stored, forwardEnvelope("stored"), bus.RequestOptions{MsgID: bus.ForwardMsgID("stored", stored), Timeout: 2 * time.Second})); err != nil {
		t.Fatalf("a Request the stream acknowledged, with nobody subscribed to its subject, returned %v, want nil", err)
	}

	// No stream subject captures a role lane (bus.StreamSubjects), so the receipt below is the
	// only reply this Request gets.
	const uncaptured = "notifications.role.request-receipt"
	responder(t, url, uncaptured)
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
//
// The stream answers every Request here, and no Request's timeout is under test: each ends only
// after every wait of the row has given up (beyondTheWaits), so a stream that acknowledges late
// makes the row slower and never fails it, and a Request it never answers fails the row at the
// shared wait for its answer (answerOf), naming it. The copies are counted in the server itself
// (StoredOn), within the shared wait's end (testnats.Context), and not within the client's own wait
// for a JetStream answer.
func TestRequestsUnderOneMsgIDLeaveTheStreamOneCopy(t *testing.T) {
	t.Parallel()
	server, _, client := requestClient(t)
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
// loss and never a timeout; a Request that never answered the loss would wait until the test
// binary's deadline less testwait's margin, or under -timeout 0 a day, and fail the row either way.
func TestARequestWhoseConnectionIsLostAnswersUnavailable(t *testing.T) {
	t.Parallel()
	lost := make(chan struct{})
	server, _, client := requestClient(t, bus.WithBeforeRequestFlush(func() {
		<-lost
	}))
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
	if err := answerOf(t, pending); !errors.Is(err, bus.ErrUnavailable) || errors.Is(err, bus.ErrNotAcknowledged) {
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
//
// Each sender hands the row its Request's and its publish's answers once it has sent both, and the
// row reads every answer through the shared wait, which fails the row naming an answer that never
// comes. No Request's timeout is under test: each ends only after every wait of the row has given
// up (beyondTheWaits), so a stream that acknowledges late makes the row slower and never fails it.
// A publish keeps the window's own wait for its acknowledgement (publishAcknowledgementTimeout),
// nats.go's timer, which no option of the client's reaches.
func TestManyRequestsInFlightOnOneWindowEachTakeTheirOwnAnswer(t *testing.T) {
	t.Parallel()
	const senders = 20
	_, _, client := requestClient(t)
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
// its own. The row reads its flush's timeout armed on the fake for the probe's own 200 ms
// (AwaitArmedAt) and requires the probe unanswered then, with the server silent and the fake short
// of that timeout; only then does it move the fake to the timeout, so the ErrUnavailable the probe
// answers is the timeout's, read from the order of the two and not from a clock.
func TestProbeAnswersWhetherTheWindowsConnectionStillAnswers(t *testing.T) {
	t.Parallel()
	const silentTimeout = 200 * time.Millisecond
	windows := clocktest.New(time.Now())
	server, _, client := requestClient(t, bus.WithWindowClock(windows))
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
	timesOut := windows.Now().Add(silentTimeout)
	probed := make(chan error, 1)
	go func() { probed <- window.Probe(silentTimeout) }()
	windows.AwaitArmedAt(t, "the flush timeout of the Probe of a silent server, its own 200 ms on the window clock", timesOut)
	select {
	case err := <-probed:
		thaw()
		t.Fatalf("a Probe of a silent server returned %v before the window clock reached its timeout", err)
	default:
	}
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
// root (goroutinetest.ID) started, directly or through a goroutine it started, root's own while it
// has yet to return. It reads one dump of every goroutine (goroutinetest.Traces): each trace names
// the goroutine that started it ("created by <function> in goroutine <id>"), and still names it once
// that one has returned, so a goroutine left behind by a goroutine that is gone is found too, and a
// goroutine of another test running in parallel is never taken.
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
// is in progress. Each such wait re-reads the connection on the client's own clock
// (reconnectRecheck, WithClock), a second fake the row never moves, so a wait in progress shows
// there as a recheck armed one bus.ReconnectRecheck past the fake's moment, gone once the wait
// ends; the row reads the first send's own wait there as it blocks, the control that this state
// shows a wait. Once the client has reconnected (it redials 10 ms apart, WithReconnectWait, and no
// verdict reads how long that took), the window pinned to the live connection sends the marker, a
// message of its own on the same subject, on the client's connection, on which nats.go writes what
// it held for the reconnect ahead of anything sent after it. Once the stream has acknowledged the
// marker, the server itself (StoredOn) holds the marker alone on that subject: a send held for the
// reconnect would be stored ahead of it.
func TestAWindowSendsNothingPastItsDeadline(t *testing.T) {
	t.Parallel()
	// reconnectWait is the client's wait between two rounds of nats.go's reconnect attempts
	// (WithReconnectWait). The row waits for the reconnect it needs, and no verdict reads how long
	// that took, the condition INFRA-3149 set on the option.
	const reconnectWait = 10 * time.Millisecond
	windows := clocktest.New(time.Now())
	own := clocktest.New(time.Now())
	recheck := own.Now().Add(bus.ReconnectRecheck)
	server, _, client := requestClient(t, bus.WithWindowClock(windows), bus.WithClock(own), bus.WithReconnectWait(reconnectWait))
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
