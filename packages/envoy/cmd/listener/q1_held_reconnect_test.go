package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldReconnectRuns, heldReconnectTrials and heldReconnectSessions are the shape of the
// held-reconnect harness #4278 was measured with (q1, rows32): three runs of ten trials, each run
// on a listener with 32 sessions registered.
const (
	heldReconnectRuns     = 3
	heldReconnectTrials   = 10
	heldReconnectSessions = 32
)

// The first registration of each session after a held reconnect of the hub answers 200: a
// registration sent while a relay restart of its session waits for a read that the drop cuts off
// waits for the session's lock only until the drop, where the restart gives the lock up, and the
// hub's return reaches the listener inside the registration's budget (sendRequestBudget, 3.5 s from
// its arrival). This is c-q1's equivalent of the held-reconnect harness #4278 was measured with.
// That measurement found what held the first registration past its budget at main: two reads in
// flight at the drop whose replies the drop lost, each waiting out its own deadline. One is the
// shared stream read (Client.readStreamState), which every session consumer call of a registration
// waits on. The other is a relay restart's read of the session's interests (sessionRelays.restart),
// made under the session's lock, which the session's registration takes. With no request in flight
// at the drop, 0 of 30 answered otherwise.
//
// Each run is a listener of its own whose /v1 routes, session consumers and relays reach the hub
// through a hold (testnats.ReplyHold), with its 32 sessions registered. Each trial makes that
// scenario, in this order, and holds another session's relay restart each time:
//
//  1. it starts a shared stream read and holds stream-info replies until the hold has withheld one
//     and forwarded the answer to a flush after it (HeldReplies.Withheld, Flushed), then holds the
//     reply to the restart's read, and reads as a fact that the hold withheld that reply while the
//     restart holds the session's lock; while that read waits, it sends one registration for each
//     of the 32 sessions, and reads the held session's registration waiting for the lock behind
//     the restart;
//  2. it cuts the listener's connections and refuses every reconnect (ReplyHold.Cut), until the
//     main connection reads down;
//  3. while the hub is still cut, it reads that the restart's read ended at the drop: the restart
//     logs it as lost with its connection (sessionRelays.connectionLost), which a read whose own
//     deadline fired first never is;
//  4. it restores the hub, reads when the listener's connections are up again, and reads each
//     registration's answer and logs its time from its send.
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
// The verdict rests on that order and on the routes' own budgets, not on a time of the test's: every
// wait of the test is for a fact, within the test's deadline (testwait). The routes and the session
// consumer calls run on the machine's clock, as in a deployed listener, not on the still clock the
// rig gives them (holdRouteBounds): a registration still waiting at the end of its budget, for the
// session's lock or for the hub's return, answers 503 and counts. The one span the test times is
// the held reconnect itself: from each registration's send until both of the listener's
// connections are up again (awaitConnections), at nats.go's first reconnect attempt after the
// restore, which a client of one server makes one reconnect wait after its drop (connect.go's
// ReconnectWait, one second). A trial fails when that span outlasts a registration's budget: no
// registration could then answer 200, whatever the listener did.
//
// It prints the count of the 960 first registrations of its 30 trials that answered other than 200
// once, at its end, in the line c-q1's command reads from column one (so on standard output and
// not through t.Logf, whose lines go test indents), and fails for a nonzero count or a failed step 3.
// Beside that line it prints the longest time from the listener's main client's report of its
// reconnect (awaitReconnectReport) to a registration's answer, over the 30 trials.
//
// With connWatch.bound returning ctx unchanged (internal/bus/request_lost.go), the held relay
// restart keeps the session's lock until its own read deadline (relayRestartCallBudget, 5 s), past
// the budget of the held session's registration, sent once the hold withheld that read's reply:
// that registration answers 503. A read-failure log is not evidence of loss at the drop: the step-3
// failure must survive even if the registration count is 0. The control still prints its count
// once after all 960 registration answers, then fails.
func TestFirstRegistrationsAfterAHeldHubReconnectAnswer200(t *testing.T) {
	// Not parallel: the held reconnect, nats.go's one-second reconnect wait, must end within
	// sendRequestBudget's 3.5 s of each registration's arrival.
	began := time.Now()
	failed := 0
	var longest time.Duration
	fromReport := time.Duration(math.MinInt64)
	for run := range heldReconnectRuns {
		var runFailed int
		var runLongest, runFromReport time.Duration
		t.Run(fmt.Sprintf("run%d", run+1), func(t *testing.T) { runFailed, runLongest, runFromReport = heldReconnectRun(t, run) })
		failed += runFailed
		longest = max(longest, runLongest)
		fromReport = max(fromReport, runFromReport)
	}
	t.Logf("%d runs of %d trials, each with %d sessions, took %s; the longest a registration took from its send to its answer was %s",
		heldReconnectRuns, heldReconnectTrials, heldReconnectSessions, time.Since(began), longest)
	fmt.Printf("q1: first registrations that did not answer 200: %d\n", failed)
	fmt.Printf("q1: longest from the reconnect report to an answer: %.3fs\n", fromReport.Seconds())
	if failed != 0 {
		t.Fatalf("%d of the %d first registrations after a held reconnect answered other than 200, want none",
			failed, heldReconnectRuns*heldReconnectTrials*heldReconnectSessions)
	}
}

// heldReconnectListener is one run's listener (heldReplyListener) with its relays and its
// registered sessions.
type heldReconnectListener struct {
	rig      *sessionConsumerRig
	hold     *testnats.ReplyHold
	client   *bus.Client
	relays   *sessionRelays
	sessions []string
}

// heldRegistration is a registration's answer, and when it came.
type heldRegistration struct {
	status int
	body   string
	at     time.Time
}

// heldReconnectRun makes the run-th run's trials on a listener of its own, and returns how many of
// their first registrations answered other than 200, the longest any of them took from its send
// to its answer, and the longest from its trial's reconnect report to its answer.
func heldReconnectRun(t *testing.T, run int) (int, time.Duration, time.Duration) {
	rig, hold, _, client := heldReplyListener(t)
	// The routes and the session consumer calls are put back on the real clock, which the rig
	// holds: a registration still waiting at the end of its budget (sendRequestBudget), for the
	// session's lock or for the hub's return, answers 503, and only the clock ends that budget.
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	l := &heldReconnectListener{rig: rig, hold: hold, client: client, relays: relays}
	// Registered while the listener holds no durable binding, so no relay runs until a trial
	// starts them.
	for i := range heldReconnectSessions {
		sessionID := fmt.Sprintf("ses_held_reconnect_%02d", i)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		l.sessions = append(l.sessions, sessionID)
	}
	failed := 0
	var longest time.Duration
	fromReport := time.Duration(math.MinInt64)
	for trial := range heldReconnectTrials {
		trialFailed, trialLongest, trialFromReport := l.trial(t, l.sessions[run*heldReconnectTrials+trial])
		failed += trialFailed
		longest = max(longest, trialLongest)
		fromReport = max(fromReport, trialFromReport)
	}
	t.Logf("run %d: %d of the %d first registrations of its %d trials answered other than 200; the longest took %s from its send to its answer",
		run+1, failed, heldReconnectTrials*heldReconnectSessions, heldReconnectTrials, longest)
	return failed, longest, fromReport
}

// trial makes one trial whose relay restart in flight at the cut is held's, and returns how many
// of the sessions' registrations answered other than 200, the longest any of them took from its
// send to its answer, and the longest from the listener's main client's reconnect report to an
// answer.
func (l *heldReconnectListener) trial(t *testing.T, held string) (int, time.Duration, time.Duration) {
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
	testwait.Receive(t, "the hold to withhold the reply to the relay restart's read of "+held+"'s interests", interest.Withheld())
	if users := lockUsers(&l.rig.deps.consumers.locks, held); users != 1 {
		t.Fatalf("%d callers hold or wait for %s's lock while its relay restart waits for its read's reply, want the restart alone", users, held)
	}
	lost, ranOut := l.restartReadEnds(held)
	// While that read waits, one registration of each session. Each send is timed before its request
	// is handed to the route, which takes its budget's start after it. The held session's
	// registration waits for the lock the restart holds; the others go on with the hub up.
	sent := make([]time.Time, len(l.sessions))
	answers := make([]chan heldRegistration, len(l.sessions))
	for i, sessionID := range l.sessions {
		answers[i] = make(chan heldRegistration, 1)
		sent[i] = time.Now()
		go func() {
			recorder := httptest.NewRecorder()
			l.rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
			answers[i] <- heldRegistration{status: recorder.Code, body: recorder.Body.String(), at: time.Now()}
		}()
	}
	awaitLockUsers(t, &l.rig.deps.consumers.locks, held, 2)

	// 2. The hub is cut, and every reconnect refused until the restore.
	l.hold.Cut()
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
	// inside the budget of every registration, and each registration answers.
	reported := l.awaitReconnectReport(ctx)
	l.hold.Restore()
	reconnected := l.awaitConnections(t, ctx)
	reportedAt := testwait.Receive(t, "the listener's main client to report its reconnect", reported)
	t.Logf("%s's relay restart held: the listener's main client reported its reconnect at %s, %s after the first registration was sent",
		held, reportedAt.Format(heldReconnectClock), reportedAt.Sub(sent[0]))
	budget := l.rig.deps.registrationBudgetOr()
	var reconnect time.Duration
	for i, sessionID := range l.sessions {
		span := reconnected.Sub(sent[i])
		if span > budget {
			t.Errorf("the listener's connections were up again %s after %s's registration was sent, past its budget of %s", span, sessionID, budget)
		}
		reconnect = max(reconnect, span)
	}
	failed := 0
	var longest time.Duration
	fromReport := time.Duration(math.MinInt64)
	for i, sessionID := range l.sessions {
		answer := testwait.Receive(t, "the answer of "+sessionID+"'s registration", answers[i])
		took := answer.at.Sub(sent[i])
		longest = max(longest, took)
		since := answer.at.Sub(reportedAt)
		fromReport = max(fromReport, since)
		times := fmt.Sprintf("sent at %s, answered at %s, the client's reconnect report at %s, %s from that report to the answer",
			sent[i].Format(heldReconnectClock), answer.at.Format(heldReconnectClock), reportedAt.Format(heldReconnectClock), since)
		if answer.status != http.StatusOK {
			failed++
			t.Logf("%s's registration answered %d %s after its send (%s): %s", sessionID, answer.status, took, times, answer.body)
			continue
		}
		t.Logf("%s's registration answered 200 %s after its send (%s)", sessionID, took, times)
	}
	endRead()
	// Only join the canceled read; the trial reads nothing of its end (see the test's doc).
	_ = testwait.Receive(t, "the shared stream read to return", streamRead)
	t.Logf("%s's relay restart held: %d of %d registrations answered other than 200; the listener's connections were up again %s after the first registration was sent (budget %s), and the longest registration took %s from its send to its answer",
		held, failed, len(l.sessions), reconnect, budget, longest)
	return failed, longest, fromReport
}

// heldReconnectClock is the layout the trial logs a registration's send, its answer and the
// listener's main client's reconnect report in: the wall clock to the microsecond.
const heldReconnectClock = "15:04:05.000000"

// awaitReconnectReport returns the channel that gets the time the listener's main client reports
// its connection up again: nats.go's reconnect callback sets the client's connected flag and then
// signals the client's connection event (internal/bus/connect.go's ReconnectedCB,
// Client.queueReconnect), which wakes the wait (bus.Client.AwaitConnected), and the time is read as
// it returns. The trial takes it while the connection reads down, before the restore.
func (l *heldReconnectListener) awaitReconnectReport(ctx context.Context) <-chan time.Time {
	reported := make(chan time.Time, 1)
	go func() {
		if l.client.AwaitConnected(ctx) {
			reported <- time.Now()
		}
	}()
	return reported
}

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
