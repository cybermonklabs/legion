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

const (
	heldReconnectTrials   = 10
	heldReconnectSessions = 32
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // Keep the measured reconnect separate from unrelated cases. Each run owns a NATS account, a hold and a listener whose clients each report their own reconnect (bus.WithReconnectReportForTest).
func TestFirstRegistrationsAfterAHeldHubReconnectAnswer200Run1(t *testing.T) {
	heldReconnectCase(t, 0)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // Keep the measured reconnect separate from unrelated cases. Each run owns a NATS account, a hold and a listener whose clients each report their own reconnect (bus.WithReconnectReportForTest).
func TestFirstRegistrationsAfterAHeldHubReconnectAnswer200Run2(t *testing.T) {
	heldReconnectCase(t, 1)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // Keep the measured reconnect separate from unrelated cases. Each run owns a NATS account, a hold and a listener whose clients each report their own reconnect (bus.WithReconnectReportForTest).
func TestFirstRegistrationsAfterAHeldHubReconnectAnswer200Run3(t *testing.T) {
	heldReconnectCase(t, 2)
}

func heldReconnectCase(t *testing.T, run int) {
	began := time.Now()
	times, waits := heldReconnectRun(t, run)
	t.Logf("run %d: %d trials, each with %d sessions, took %s", run+1, heldReconnectTrials, heldReconnectSessions, time.Since(began))
	fmt.Printf("q1: first registrations that did not answer 200: %d\n", times.failed)
	fmt.Printf("q1: longest from the restore to an answer: %dns\n", times.fromRestore.Nanoseconds())
	fmt.Printf("q1: longest from the reconnect report to an answer: %dns\n", times.fromReport.Nanoseconds())
	fmt.Printf("q1: longest from a send to its answer: %dns\n", times.fromSend.Nanoseconds())
	for _, wait := range waits {
		fmt.Printf("q1: reconnect wait and jitter: %dns %dns\n", wait.wait.Nanoseconds(), wait.jitter.Nanoseconds())
	}
	if failed := times.failed; failed != 0 {
		t.Fatalf("%d of the %d first registrations after a held reconnect answered other than 200, want none",
			failed, heldReconnectTrials*heldReconnectSessions)
	}
}

type heldReconnectListener struct {
	rig              *sessionConsumerRig
	hold             *testnats.ReplyHold
	client           *bus.Client
	consumersClient  *bus.Client
	relays           *sessionRelays
	sessions         []string
	budgets          *armedBudgets
	mainReports      heldReconnectReports
	consumersReports heldReconnectReports
}

type heldReconnectReport struct {
	client *bus.Client
	at     time.Time
}

type heldReconnectReports struct {
	armed atomic.Pointer[chan heldReconnectReport]
}

func (r *heldReconnectReports) report(c *bus.Client) {
	at := time.Now()
	if armed := r.armed.Load(); armed != nil {
		select {
		case *armed <- heldReconnectReport{client: c, at: at}:
		default:
		}
	}
}

func (r *heldReconnectReports) arm() <-chan heldReconnectReport {
	reports := make(chan heldReconnectReport, 1)
	r.armed.Store(&reports)
	return reports
}

func (r *heldReconnectReports) disarm() { r.armed.Store(nil) }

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

type heldRegistration struct {
	status int
	body   string
	at     time.Time
}

// heldReconnectRig is a listener's /v1 routes, session consumers and stores, with each of the
// listener's NATS connections through a hold (testnats.ReplyHold), and with no bound of the test's
// on any client or store a registration's path uses. Its main client and its session consumers'
// client are connected with no option but the stream's replica count and each one's own report of
// its reconnects (bus.WithReconnectReportForTest), so their request waits, clocks and start guards
// are the product's. Its interest and session stores are the harness's on
// the machine's clock, opened with no request wait of the harness's
// (newListenerDeliveryHarnessOnProductWaits), so each keeps its own. Its known-session store is
// opened on the main client as the listener's main opens it, with no option on its clock or its
// waits, and main's hooks move it with that client's connection events; the rig waits until it
// serves, so each registration makes the store's admission read and record write
// (subscribeHandler, answerRegistration) that a deployed listener's does. Its routes arm their
// bounds on budgets, the machine's clock, and its consumer calls on the machine's clock too, as no
// holdRouteBounds puts them on a fake.
func heldReconnectRig(t *testing.T, budgets clock.Clock, mainReports, consumersReports *heldReconnectReports) (*sessionConsumerRig, *testnats.ReplyHold, *bus.Client, *bus.Client) {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectReportForTest(mainReports.report))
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
	var consumersClient *bus.Client
	delivery, err := connectSessionDelivery([]string{hold.URL()},
		inactiveThresholdFor(harness.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval),
		client, harness.config.logger, bus.WithReconnectReportForTest(consumersReports.report), bus.WithStartCheck(func(c *bus.Client) error {
			consumersClient = c
			return nil
		}))
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	// Registered after t.Cleanup(delivery.close) above, so it runs before that close.
	awaitConsumerDeletesAtEnd(t, delivery)
	deps := &listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, known: known, consumers: delivery, delivery: &harness.config, clock: budgets}
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, "test-machine", harness.config.logger)
	return &sessionConsumerRig{harness: harness, deps: deps, mux: mux}, hold, client, consumersClient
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

func heldReconnectRun(t *testing.T, run int) (heldReconnectTimes, []heldReconnectWait) {
	l := &heldReconnectListener{budgets: newArmedBudgets()}
	l.rig, l.hold, l.client, l.consumersClient = heldReconnectRig(t, l.budgets, &l.mainReports, &l.consumersReports)
	rig := l.rig
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	l.relays = relays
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

func (l *heldReconnectListener) trial(t *testing.T, held string) heldReconnectTimes {
	t.Helper()
	ctx := testwait.Context(t)
	consumers := l.rig.deps.consumers.consumers
	l.awaitConnections(t, ctx)
	l.relays.setOwned(false)
	if !l.relays.runs.wait(ctx) {
		t.Fatal("the session relays still ran at the test's deadline after they gave the durable binding up")
	}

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
	interest := l.hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".$KV." + bus.InterestBucket + "." + held)
	l.relays.setOwned(true)
	testwait.Receive(t, "the hold to withhold a reply to a read of "+held+"'s interests", interest.Withheld())
	// The first reply withheld on held's row need not be the restart's; the hold withholds the
	// restart's read too, which it makes once it holds the lock.
	testwait.Until(t, "the relay restart of "+held+" to hold its lock alone while its read of the interests waits (the last read is how many callers held or waited for the lock)", func() (int, bool) {
		users := lockUsers(&l.rig.deps.consumers.locks, held)
		return users, users == 1
	})
	// The restart's read waits on the hold until the cut, so its loss line comes after this mark;
	// linesIn skips a partial line the mark may fall inside.
	from := l.rig.harness.logs.Len()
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

	inFlight := len(l.sessions) - int(answered.Load())
	l.hold.Cut()
	t.Logf("%s's relay restart held: %d of %d registrations were in flight at the cut", held, inFlight, len(l.sessions))
	testwait.Until(t, "the listener's main connection to read down once the hub was cut (the last read is whether it still read up)", func() (bool, bool) {
		up := l.client.Connected()
		return up, !up
	})

	testwait.Until(t, "the relay restart of "+held+" to log the end of its read (the last read is whether it had)", func() (bool, bool) {
		lost, ranOut := l.restartReadEnds(held, from)
		ended := lost > 0 || ranOut > 0
		return ended, ended
	})
	if lost, ranOut := l.restartReadEnds(held, from); lost == 0 || ranOut != 0 {
		t.Errorf("trial holding %s's relay restart: got %d new %q lines and %d new %q lines, want a new loss line and no new read-failure line",
			held, lost, relayInterestsLost, ranOut, relayInterestsRanOut)
	}

	reported, otherReported := l.mainReports.arm(), l.consumersReports.arm()
	defer l.mainReports.disarm()
	defer l.consumersReports.disarm()
	restoredAt := time.Now()
	l.hold.Restore()
	if late, reconnect, budget := restoredAt.Sub(sent[0]), l.slowestReconnect(), l.rig.deps.registrationBudgetOr(); late+reconnect >= budget {
		t.Fatalf("trial holding %s's relay restart: restore delay %s + slower client's reconnect wait and jitter %s >= registration budget %s, so a registration can run out of its budget before its client reconnects: this trial cannot show the case",
			held, late, reconnect, budget)
	}
	reconnected := l.awaitConnections(t, ctx)
	report := testwait.Receive(t, "the listener's main client to report its reconnect", reported)
	other := testwait.Receive(t, "the listener's session consumers' client to report its reconnect", otherReported)
	if report.client != l.client || other.client != l.consumersClient {
		t.Fatalf("the trial read the reconnect reports of the clients on %s and %s, want those of its listener's main and session consumers' clients, both on its hold %s",
			report.client.Connection().ConnectedUrl(), other.client.Connection().ConnectedUrl(), l.hold.URL())
	}
	reportedAt := report.at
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
	_ = testwait.Receive(t, "the shared stream read to return", streamRead)
	t.Logf("%s's relay restart held: %d of %d registrations answered other than 200; the listener's connections were up again %s after the first registration was sent (budget %s), and the longest registration took %s from its send to its answer",
		held, times.failed, len(l.sessions), reconnect, l.rig.deps.registrationBudgetOr(), times.fromSend)
	return times
}

// heldReconnectClock is the layout the trial logs a registration's send and answer, the restore
// and the listener's main client's reconnect report in: the wall clock to the microsecond.
const heldReconnectClock = "15:04:05.000000"

const (
	relayInterestsLost   = "session relay lost its NATS connection to read the session's interests; it restarts at the ack floor once the connection is back"
	relayInterestsRanOut = "session relay could not read the session's interests; retrying"
)

func (l *heldReconnectListener) restartReadEnds(sessionID string, from int) (lost, ranOut int) {
	logs := l.rig.harness.logs.String()[from:]
	where := map[string]any{"session_id": sessionID}
	return len(linesIn(logs, relayInterestsLost, where)), len(linesIn(logs, relayInterestsRanOut, where))
}

func (l *heldReconnectListener) slowestReconnect() time.Duration {
	var slowest time.Duration
	for _, client := range []*bus.Client{l.client, l.consumersClient} {
		wait := reconnectWaitOf(client.Connection().Opts)
		slowest = max(slowest, wait.wait+wait.jitter)
	}
	return slowest
}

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
