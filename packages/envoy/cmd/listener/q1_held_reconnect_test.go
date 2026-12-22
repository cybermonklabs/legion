package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldReconnectRuns, heldReconnectTrials and heldReconnectSessions are the scenario's shape: three
// runs of ten trials, each run on a listener with 32 sessions registered.
const (
	heldReconnectRuns     = 3
	heldReconnectTrials   = 10
	heldReconnectSessions = 32
)

// The first registration of each session after a held reconnect of the hub answers 200: a
// registration sent while a relay restart of its session waits for a read that the drop cuts off
// waits for the session's lock only until the drop, where the restart gives the lock up, and the
// hub's return reaches the listener inside the registration's budget (sendRequestBudget, 3.5 s from
// its arrival). Two reads in flight at the drop can hold it past that budget if the replies the
// drop lost wait out their own deadlines: the shared stream read (Client.readStreamState), which
// every session consumer call of a registration waits on, and a relay restart's read of the
// session's interests (sessionRelays.restart), made under the session's lock, which the session's
// registration takes.
//
// Each run is a listener of its own (heldReconnectRig) whose /v1 routes, session consumers and
// relays reach the hub through a hold (testnats.ReplyHold), with its 32 sessions registered. Each
// trial makes that scenario, in this order, and holds another session's relay restart each time:
//
//  1. it starts a shared stream read and holds stream-info replies until the hold has withheld one
//     and forwarded the answer to a flush after it (HeldReplies.Withheld, Flushed), then holds the
//     reply to the restart's read, and reads as a fact that the hold withheld that reply while the
//     restart holds the session's lock; while that read waits, it sends one registration for each
//     of the 32 sessions, reads as a fact that every one of them has armed its budget in the route
//     (armedBudgets), and reads the held session's registration waiting for the lock behind the
//     restart;
//  2. it logs how many registrations are still in flight, cuts the listener's connections and
//     refuses every reconnect (ReplyHold.Cut), until the main connection reads down;
//  3. while the hub is still cut, it reads that the restart's read ended at the drop: the restart
//     logs it as lost with its connection (sessionRelays.connectionLost), which a read whose own
//     deadline fired first never is;
//  4. it reads its own clock and restores the hub, takes the time each of the listener's two
//     clients reports its reconnect, in that client's reconnect callback
//     (bus.OnReconnectReportForTest), reads when the listener's connections are up again, and
//     reads each registration's answer and logs its times.
//
// The other sessions' registrations go on with the hub up while the restart's read waits. One that
// the cut finds in a call makes that call again once the connection is back.
//
// The trial does not establish the stream read's state at the drop: the stream-info reply the hold
// withheld may be another read of the same stream (the main connection reads it as it ensures the
// stream after each reconnect), and the trial's own read can go out after the hold has moved to the
// restart's read and be answered. So it reads nothing of that read's end. A stream read whose reply
// was lost holds the calls behind it for at most sessionStreamReadOverlap (bus), with or without
// the drop.
//
// The verdict rests on that order and on the product's own bounds, not on a time of the test's:
// every wait of the test is for a fact, within the test's deadline (testwait), and the hub's hold
// is the only forcing. No client or store a registration's path uses carries a bound of the
// test's (heldReconnectRig): the listener's main client, its session consumers' client and its
// interest, session and known-session stores keep the product's request waits, clocks and start
// guards, and the routes and the consumer calls arm their bounds on the machine's clock, as a
// deployed listener does. So a registration still waiting at the end of its budget, for the
// session's lock or for the hub's return, answers 503 and counts. The test asserts no time: each
// trial logs how long after each send the listener's connections were up again
// (awaitConnections), at nats.go's first reconnect attempt after the restore, which a client of
// one server makes one reconnect wait after its drop (connect.go's ReconnectWait, one second).
//
// It prints, at its end, at column one on standard output (not through t.Logf, whose lines go test
// indents), each line once: the count of the 960 first registrations of its 30 trials that
// answered other than 200, the line c-q1's command reads; the longest time from a trial's restore
// to one of its registrations' answers, timed from the test's own read of its clock just before
// the restore; the longest from the listener's main client's reconnect report to an answer, for
// information beside it; the longest from a send to its answer, each in nanoseconds; and then, for
// the main client and then the session consumers' client, the reconnect wait and the most jitter
// nats.go adds to it before each reconnect attempt, read from that client's connection options
// (heldReconnectWait). It fails for a nonzero count or a failed step 3.
//
// With connWatch.bound returning ctx unchanged (internal/bus/request_lost.go), the held relay
// restart keeps the session's lock until its own read deadline (relayRestartCallBudget, 5 s), past
// the budget of the held session's registration, sent once the hold withheld that read's reply:
// that registration answers 503. A read-failure log is not evidence of loss at the drop: the step-3
// failure must survive even if the registration count is 0. The control still prints its count
// once after all 960 registration answers, then fails.
//
//nolint:paralleltest // the held reconnect, nats.go's one-second reconnect wait, must end within sendRequestBudget's 3.5 s of each registration's arrival.
func TestFirstRegistrationsAfterAHeldHubReconnectAnswer200(t *testing.T) {
	began := time.Now()
	total := newHeldReconnectTimes()
	var waits []heldReconnectWait
	for run := range heldReconnectRuns {
		runTimes := newHeldReconnectTimes()
		var runWaits []heldReconnectWait
		t.Run(fmt.Sprintf("run%d", run+1), func(t *testing.T) { runTimes, runWaits = heldReconnectRun(t, run) })
		total.add(runTimes)
		if waits == nil {
			waits = runWaits
		}
	}
	t.Logf("%d runs of %d trials, each with %d sessions, took %s; the longest a registration took from its send to its answer was %s",
		heldReconnectRuns, heldReconnectTrials, heldReconnectSessions, time.Since(began), total.fromSend)
	fmt.Printf("q1: first registrations that did not answer 200: %d\n", total.failed)
	fmt.Printf("q1: longest from the restore to an answer: %dns\n", total.fromRestore.Nanoseconds())
	fmt.Printf("q1: longest from the reconnect report to an answer: %dns\n", total.fromReport.Nanoseconds())
	fmt.Printf("q1: longest from a send to its answer: %dns\n", total.fromSend.Nanoseconds())
	for _, wait := range waits {
		fmt.Printf("q1: reconnect wait and jitter: %dns %dns\n", wait.wait.Nanoseconds(), wait.jitter.Nanoseconds())
	}
	if failed := total.failed; failed != 0 {
		t.Fatalf("%d of the %d first registrations after a held reconnect answered other than 200, want none",
			failed, heldReconnectRuns*heldReconnectTrials*heldReconnectSessions)
	}
}

// heldReconnectListener is one run's listener (heldReconnectRig) with its relays, its registered
// sessions, the clock its routes arm their budgets on, and its session consumers' client, which a
// trial finds as the other client that reports its reconnect (bus.OnReconnectReportForTest).
type heldReconnectListener struct {
	rig             *sessionConsumerRig
	hold            *testnats.ReplyHold
	client          *bus.Client
	consumersClient *bus.Client
	relays          *sessionRelays
	sessions        []string
	budgets         *armedBudgets
}

// heldReconnectTimes is what a trial, a run or the whole test counted and timed: the first
// registrations that answered other than 200, and the longest from a send, from the restore and
// from the main client's reconnect report to an answer. An answer can come before the restore or
// the report, so those two start below every span (newHeldReconnectTimes).
type heldReconnectTimes struct {
	failed                            int
	fromSend, fromRestore, fromReport time.Duration
}

func newHeldReconnectTimes() heldReconnectTimes {
	return heldReconnectTimes{fromRestore: math.MinInt64, fromReport: math.MinInt64}
}

func (h *heldReconnectTimes) add(other heldReconnectTimes) {
	h.failed += other.failed
	h.fromSend = max(h.fromSend, other.fromSend)
	h.fromRestore = max(h.fromRestore, other.fromRestore)
	h.fromReport = max(h.fromReport, other.fromReport)
}

// heldReconnectWait is a client's wait between its reconnect attempts as its nats.go connection's
// options give it: ReconnectWait, and the most jitter nats.go adds to it, ReconnectJitterTLS for a
// connection with TLS (Options.Secure or Options.TLSConfig) and ReconnectJitter otherwise
// (nats.go's doReconnect), each attempt's wait being the wait plus a random part of the jitter.
type heldReconnectWait struct {
	wait, jitter time.Duration
}

func reconnectWaitOf(opts natsgo.Options) heldReconnectWait {
	jitter := opts.ReconnectJitter
	if opts.Secure || opts.TLSConfig != nil {
		jitter = opts.ReconnectJitterTLS
	}
	return heldReconnectWait{wait: opts.ReconnectWait, jitter: jitter}
}

// heldRegistration is a registration's answer, and when it came.
type heldRegistration struct {
	status int
	body   string
	at     time.Time
}

// heldReconnectRig is a listener's /v1 routes, session consumers and stores, with each of the
// listener's NATS connections through a hold (testnats.ReplyHold), and with no bound of the test's
// on any client or store a registration's path uses. Its main client and its session consumers'
// client are connected with no option but the stream's replica count, so their request waits,
// clocks and start guards are the product's. Its interest and session stores are the harness's on
// the machine's clock, opened with no request wait of the harness's
// (newListenerDeliveryHarnessOnProductWaits), so each keeps its own. Its known-session store is
// opened on the main client as the listener's main opens it, with no option on its clock or its
// waits, and main's hooks move it with that client's connection events; the rig waits until it
// serves, so each registration makes the store's admission read and record write
// (subscribeHandler, answerRegistration) that a deployed listener's does. Its routes arm their
// bounds on budgets, the machine's clock, and its consumer calls on the machine's clock too, as no
// holdRouteBounds puts them on a fake.
func heldReconnectRig(t *testing.T, budgets clock.Clock) (*sessionConsumerRig, *testnats.ReplyHold, *bus.Client) {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessOnProductWaits(t, client, time.Now)
	known, err := session.OpenKnownSessions(t.Context(), client.Conn, session.WithKnownSessionReplicas(1),
		session.WithKnownSessionLogger(harness.config.logger.Slog()),
		session.WithKnownSessionTouches(knownTouchSessions(harness.sessions, "test-machine")),
		session.WithKnownSessionCounters(newProductionCheckCounters(harness.metrics).knownSessions()))
	if err != nil {
		t.Fatalf("open the known-session store through the hold: %v", err)
	}
	t.Cleanup(known.StopWatch)
	// Opened, not WaitForCacheReady, which answers at once while the bucket is not open: an open
	// the store's own retry makes after a first attempt that ran out of its wait is waited for too.
	testwait.Until(t, "the known-session store to serve its first read of the bucket (the last read is whether it did)", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	client.AddDisconnectHook(known.Disconnected)
	client.AddReconnectHook(knownSessionMoveHook(known, harness.config.logger))
	delivery, err := connectSessionDelivery([]string{hold.URL()},
		inactiveThresholdFor(harness.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval),
		client, harness.config.logger)
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	// Registered after t.Cleanup(delivery.close) above, so it runs before that close.
	awaitConsumerDeletesAtEnd(t, delivery)
	deps := &listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, known: known, consumers: delivery, delivery: &harness.config, clock: budgets}
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, "test-machine", harness.config.logger)
	return &sessionConsumerRig{harness: harness, deps: deps, mux: mux}, hold, client
}

// registeringKey marks the context of a trial's registration with the session it registers, so the
// budget its route arms can be told apart (armedBudgets).
type registeringKey struct{}

// armedBudgets is the machine's clock, which a deployed listener's routes arm their bounds on, and
// it records each trial registration whose route has armed its budget on it: the route arms that
// budget first, from the request's context (subscribeHandler), which the trial marks with the
// session it registers (registeringKey). Every bound armed on it is clock.Real's.
type armedBudgets struct {
	clock.Clock
	mu    sync.Mutex
	armed map[string]bool
}

func newArmedBudgets() *armedBudgets {
	return &armedBudgets{Clock: clock.Real(), armed: make(map[string]bool)}
}

func (c *armedBudgets) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	if sessionID, ok := ctx.Value(registeringKey{}).(string); ok {
		c.mu.Lock()
		c.armed[sessionID] = true
		c.mu.Unlock()
	}
	return c.Clock.WithDeadline(ctx, at)
}

// forget drops every record, before a trial's registrations.
func (c *armedBudgets) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.armed)
}

// count is how many of sessions have had a budget armed since the last forget.
func (c *armedBudgets) count(sessions []string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, sessionID := range sessions {
		if c.armed[sessionID] {
			n++
		}
	}
	return n
}

// heldReconnectRun makes the run-th run's trials on a listener of its own, and returns what they
// counted and timed, with the reconnect wait of its main client and of its session consumers'
// client.
func heldReconnectRun(t *testing.T, run int) (heldReconnectTimes, []heldReconnectWait) {
	budgets := newArmedBudgets()
	rig, hold, client := heldReconnectRig(t, budgets)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	l := &heldReconnectListener{rig: rig, hold: hold, client: client, relays: relays, budgets: budgets}
	// Registered while the listener holds no durable binding, so no relay runs until a trial
	// starts them.
	for i := range heldReconnectSessions {
		sessionID := fmt.Sprintf("ses_held_reconnect_%02d", i)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		l.sessions = append(l.sessions, sessionID)
	}
	total := newHeldReconnectTimes()
	for trial := range heldReconnectTrials {
		total.add(l.trial(t, l.sessions[run*heldReconnectTrials+trial]))
	}
	t.Logf("run %d: %d of the %d first registrations of its %d trials answered other than 200; the longest took %s from its send to its answer",
		run+1, total.failed, heldReconnectTrials*heldReconnectSessions, heldReconnectTrials, total.fromSend)
	return total, []heldReconnectWait{reconnectWaitOf(l.client.Connection().Opts), reconnectWaitOf(l.consumersClient.Connection().Opts)}
}

// trial makes one trial whose relay restart in flight at the cut is held's, and returns what it
// counted and timed.
func (l *heldReconnectListener) trial(t *testing.T, held string) heldReconnectTimes {
	t.Helper()
	ctx := testwait.Context(t)
	consumers := l.rig.deps.consumers.consumers
	l.awaitConnections(t, ctx)
	// The relays start afresh, as at a listener's start: the trial before's are stopped first, so
	// the restart whose read the hold keeps is the only one of its session.
	l.relays.setOwned(false)
	if !l.relays.runs.wait(ctx) {
		t.Fatal("the session relays still ran at the test's deadline after they gave the durable binding up")
	}

	// 1. A shared stream read, as a session consumer call makes it (SessionConsumers.StreamID),
	// started under a hold of stream-info replies. The reply the hold withholds may be another
	// read's of the same stream (see the test's doc).
	stream := l.hold.Hold("$JS.API.STREAM.INFO." + bus.Stream)
	readCtx, endRead := context.WithCancel(ctx)
	defer endRead()
	streamRead := make(chan error, 1)
	go func() {
		_, err := consumers.StreamID(readCtx)
		streamRead <- err
	}()
	testwait.Receive(t, "the hold to withhold a stream-info reply", stream.Withheld())
	testwait.Receive(t, "the hold to forward the answer to a flush after a held stream-info request", stream.Flushed())
	// The hold holds one prefix at a time, so it moves on to held's interest row. The restart
	// reads it by a KV direct get, which sends no flush behind it: it waits for its reply from the
	// moment the hold withholds it.
	interest := l.hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".$KV." + bus.InterestBucket + "." + held)
	l.relays.setOwned(true)
	testwait.Receive(t, "the hold to withhold a reply to a read of "+held+"'s interests", interest.Withheld())
	// The first reply withheld on held's row need not be the restart's; the hold withholds the
	// restart's read too, which it makes once it holds the lock.
	testwait.Until(t, "the relay restart of "+held+" to hold its lock alone while its read of the interests waits (the last read is how many callers held or waited for the lock)", func() (int, bool) {
		users := lockUsers(&l.rig.deps.consumers.locks, held)
		return users, users == 1
	})
	lost, ranOut := l.restartReadEnds(held)
	// While that read waits, one registration of each session. Each send is timed before its request
	// is handed to the route, which takes its budget's start after it. The held session's
	// registration waits for the lock the restart holds; the others go on with the hub up.
	l.budgets.forget()
	var answered atomic.Int32
	sent := make([]time.Time, len(l.sessions))
	answers := make([]chan heldRegistration, len(l.sessions))
	for i, sessionID := range l.sessions {
		answers[i] = make(chan heldRegistration, 1)
		sent[i] = time.Now()
		go func() {
			recorder := httptest.NewRecorder()
			registering := context.WithValue(context.Background(), registeringKey{}, sessionID)
			l.rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(registering, http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
			at := time.Now()
			answered.Add(1)
			answers[i] <- heldRegistration{status: recorder.Code, body: recorder.Body.String(), at: at}
		}()
	}
	testwait.Until(t, "every registration's route to arm its budget (the last read is how many had)", func() (int, bool) {
		armed := l.budgets.count(l.sessions)
		return armed, armed == len(l.sessions)
	})
	awaitLockUsers(t, &l.rig.deps.consumers.locks, held, 2)

	// 2. The hub is cut, and every reconnect refused until the restore.
	inFlight := len(l.sessions) - int(answered.Load())
	l.hold.Cut()
	t.Logf("%s's relay restart held: %d of %d registrations were in flight at the cut", held, inFlight, len(l.sessions))
	testwait.Until(t, "the listener's main connection to read down once the hub was cut (the last read is whether it still read up)", func() (bool, bool) {
		up := l.client.Connected()
		return up, !up
	})

	// 3. The restart's read ends at the drop, while the hub is still cut and no reconnect can
	// answer it. The restart logs its read's end after it gives the session's lock up
	// (storedFilterFailed).
	testwait.Until(t, "the relay restart of "+held+" to log the end of its read (the last read is whether it had)", func() (bool, bool) {
		nowLost, nowRanOut := l.restartReadEnds(held)
		ended := nowLost > lost || nowRanOut > ranOut
		return ended, ended
	})
	if nowLost, nowRanOut := l.restartReadEnds(held); nowLost == lost || nowRanOut != ranOut {
		t.Errorf("trial holding %s's relay restart: got %d new %q lines and %d new %q lines, want a new loss line and no new read-failure line",
			held, nowLost-lost, relayInterestsLost, nowRanOut-ranOut, relayInterestsRanOut)
	}

	// 4. The hub is back. The held reconnect ends once the listener's connections are up again,
	// and each registration answers. Each client's report of its reconnect is taken in its
	// reconnect callback: the main client's time, and the other client, the session consumers'.
	// Both connections read down, so no report comes before the restore.
	reported := make(chan time.Time, 1)
	otherReported := make(chan *bus.Client, 1)
	restoreReport := bus.OnReconnectReportForTest(func(c *bus.Client) {
		if c != l.client {
			select {
			case otherReported <- c:
			default:
			}
			return
		}
		select {
		case reported <- time.Now():
		default:
		}
	})
	defer restoreReport()
	restoredAt := time.Now()
	l.hold.Restore()
	reconnected := l.awaitConnections(t, ctx)
	reportedAt := testwait.Receive(t, "the listener's main client to report its reconnect", reported)
	other := testwait.Receive(t, "the listener's session consumers' client to report its reconnect", otherReported)
	if name := other.Connection().Opts.Name; name != sessionConsumersName {
		t.Fatalf("the client other than the main one that reported its reconnect is named %q, want the session consumers' %q", name, sessionConsumersName)
	}
	l.consumersClient = other
	t.Logf("%s's relay restart held: the hub was restored at %s, %s after the first registration was sent; the listener's main client reported its reconnect at %s, %s after the restore",
		held, restoredAt.Format(heldReconnectClock), restoredAt.Sub(sent[0]), reportedAt.Format(heldReconnectClock), reportedAt.Sub(restoredAt))
	var reconnect time.Duration
	for i := range l.sessions {
		reconnect = max(reconnect, reconnected.Sub(sent[i]))
	}
	times := newHeldReconnectTimes()
	for i, sessionID := range l.sessions {
		answer := testwait.Receive(t, "the answer of "+sessionID+"'s registration", answers[i])
		took := answer.at.Sub(sent[i])
		times.fromSend = max(times.fromSend, took)
		fromRestore, fromReport := answer.at.Sub(restoredAt), answer.at.Sub(reportedAt)
		times.fromRestore = max(times.fromRestore, fromRestore)
		times.fromReport = max(times.fromReport, fromReport)
		at := fmt.Sprintf("sent at %s, answered at %s, the restore at %s, %s from the restore to the answer, the client's reconnect report at %s, %s from that report to the answer",
			sent[i].Format(heldReconnectClock), answer.at.Format(heldReconnectClock), restoredAt.Format(heldReconnectClock), fromRestore, reportedAt.Format(heldReconnectClock), fromReport)
		if answer.status != http.StatusOK {
			times.failed++
			t.Logf("%s's registration answered %d %s after its send (%s): %s", sessionID, answer.status, took, at, answer.body)
			continue
		}
		t.Logf("%s's registration answered 200 %s after its send (%s)", sessionID, took, at)
	}
	endRead()
	// Only join the canceled read; the trial reads nothing of its end (see the test's doc).
	_ = testwait.Receive(t, "the shared stream read to return", streamRead)
	t.Logf("%s's relay restart held: %d of %d registrations answered other than 200; the listener's connections were up again %s after the first registration was sent (budget %s), and the longest registration took %s from its send to its answer",
		held, times.failed, len(l.sessions), reconnect, l.rig.deps.registrationBudgetOr(), times.fromSend)
	return times
}

// sessionConsumersName is the name the bus gives the session consumers' connection
// (bus.ConnectSessionConsumers), which the rig connects with no name of its own.
const sessionConsumersName = "envoy-session-consumers"

// heldReconnectClock is the layout the trial logs a registration's send and answer, the restore
// and the listener's main client's reconnect report in: the wall clock to the microsecond.
const heldReconnectClock = "15:04:05.000000"

// relayInterestsLost and relayInterestsRanOut are the lines a relay restart logs at the end of a
// read of its session's interests that did not answer (sessionRelays.storedFilter, connectionLost):
// lost with its connection, and ended by its own deadline.
const (
	relayInterestsLost   = "session relay lost its NATS connection to read the session's interests; it restarts at the ack floor once the connection is back"
	relayInterestsRanOut = "session relay could not read the session's interests; retrying"
)

// restartReadEnds counts the lines sessionID's relay restarts have logged so far at the end of a
// read of the session's interests: lost with its connection, and ended by its own deadline.
func (l *heldReconnectListener) restartReadEnds(sessionID string) (lost, ranOut int) {
	logs := l.rig.harness.logs.String()
	where := map[string]any{"session_id": sessionID}
	return len(linesIn(logs, relayInterestsLost, where)), len(linesIn(logs, relayInterestsRanOut, where))
}

// awaitConnections waits for both of the listener's connections to be up, the main one as it reads
// itself and the session-consumer one as a stream read answered on it, and returns when it read
// them both up.
func (l *heldReconnectListener) awaitConnections(t *testing.T, ctx context.Context) time.Time {
	t.Helper()
	testwait.Until(t, "the listener's main connection to be up (the last read is whether it was)", func() (bool, bool) {
		up := l.client.Connected()
		return up, up
	})
	consumers := l.rig.deps.consumers.consumers
	_, err := consumers.StreamID(ctx)
	for bus.Reconnected(ctx, err) {
		_, err = consumers.StreamID(ctx)
	}
	if err != nil {
		t.Fatalf("read the stream's identity on the session-consumer connection: %v", err)
	}
	return time.Now()
}
