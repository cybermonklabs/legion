package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
// registration made while the hub is cut waits for it, the hub's return reaches the listener
// inside the registration's budget (sendRequestBudget, 3.5 s from its arrival), and the relay
// restart whose read the drop cut off gives its lock up at the drop. This is c-q1's equivalent
// of the held-reconnect harness #4278 was measured with. That measurement found what held the first
// registration past its budget at main: two reads in flight at the drop whose replies the drop
// lost, each waiting out its own deadline. One is the shared stream read (Client.readStreamState),
// which every session consumer call of a registration waits on. The other is a relay restart's
// read of the session's interests (sessionRelays.restart), made under the session's lock, which
// the session's registration takes. With no request in flight at the drop, 0 of 30 answered
// otherwise.
//
// Each run is a listener of its own whose /v1 routes, session consumers and relays reach the hub
// through a hold (testnats.ReplyHold), with its 32 sessions registered. Each trial makes that
// scenario, in this order, and holds another session's relay restart each time:
//
//  1. it starts a shared stream read and holds stream-info replies until the hold has withheld one
//     and forwarded the answer to a flush after it (HeldReplies.Withheld, Flushed), then holds the
//     reply to the restart's read, and reads as a fact that the hold withheld that reply while the
//     restart holds the session's lock;
//  2. it cuts the listener's connections and refuses every reconnect (ReplyHold.Cut), until the
//     main connection reads down;
//  3. while the hub is still cut, it reads that the restart's read ended at the drop: the restart
//     logs it as lost with its connection (sessionRelays.connectionLost), which a read whose own
//     deadline fired first never is;
//  4. it sends one registration for each of the 32 sessions and observes the request budget
//     start before restoring the hub. Registration must wait for the session bucket's authority
//     read before entering the consumer call; no request may answer while the hub is cut;
//  5. it restores the hub, reads when the listener's connections are up again, and reads each
//     registration's answer.
//
// The trial does not establish the stream read's state at the drop: the stream-info reply the hold
// withheld may be another read of the same stream (the main connection reads it as it ensures the
// stream after each reconnect), and the trial's own read can go out after the hold has moved to the
// restart's read and be answered. So it reads nothing of that read's end. A stream read whose reply
// was lost holds the calls behind it for at most sessionStreamReadOverlap (bus), with or without
// the drop.
//
// The verdict rests on that order and on no time of the test's own: every wait is for a fact,
// within the test's deadline (testwait). The one span on the real clock is the held reconnect
// itself, the test's subject: from each registration's arrival until both of the listener's
// connections are up again (awaitConnections), at nats.go's first reconnect attempt after the
// restore, which a client of one server makes one reconnect wait after its drop (connect.go's
// ReconnectWait, one second). A trial fails when that span outlasts a registration's budget.
// Nothing after it is timed: the routes' bounds stay held, as the rig holds them
// (holdRouteBounds). The work each registration does once the hub is back - its consumer call,
// its row, entry and known-session writes and its confirm, beside 31 other registrations and the
// relay restart of every session - runs as fast as the machine lets it, and the listener does not
// promise that it fits in what the reconnect wait leaves of the budget: where it does not, the
// registration answers 503 with Retry-After: 1 (writeStoreError) and its client registers again.
//
// It prints the count of the 960 first registrations of its 30 trials that answered other than 200
// once, at its end, in the line c-q1's command reads from column one (so on standard output and
// not through t.Logf, whose lines go test indents), and fails when that count is not 0.
//
// The control is the same test with connWatch.bound returning ctx unchanged
// (internal/bus/request_lost.go), main's counterpart of the lost-reply fix: the held relay restart
// then reads on past the drop until its read's own deadline (relayRestartCallBudget, 5 s) and logs
// that it could not read the session's interests, not that it lost its connection, so the first
// trial fails at step 3 while the hub is still cut.
//
//nolint:paralleltest // the held reconnect, nats.go's one-second reconnect wait, must end within sendRequestBudget's 3.5 s of each registration's arrival.
func TestFirstRegistrationsAfterAHeldHubReconnectAnswer200(t *testing.T) {
	began := time.Now()
	failed := 0
	for run := range heldReconnectRuns {
		var runFailed int
		if !t.Run(fmt.Sprintf("run%d", run+1), func(t *testing.T) { runFailed = heldReconnectRun(t, run) }) {
			t.Fatalf("run %d did not make its %d trials", run+1, heldReconnectTrials)
		}
		failed += runFailed
	}
	t.Logf("%d runs of %d trials, each with %d sessions, took %s", heldReconnectRuns, heldReconnectTrials, heldReconnectSessions, time.Since(began))
	fmt.Printf("q1: first registrations that did not answer 200: %d\n", failed)
	if failed != 0 {
		t.Fatalf("%d of the %d first registrations after a held reconnect answered other than 200, want none",
			failed, heldReconnectRuns*heldReconnectTrials*heldReconnectSessions)
	}
}

// heldReconnectListener holds the listener, its relays, and the count of registrations
// that started their request budgets.
type heldReconnectListener struct {
	rig         *sessionConsumerRig
	hold        *testnats.ReplyHold
	client      *bus.Client
	relays      *sessionRelays
	sessions    []string
	registering atomic.Int64
}

// heldRegistration is a registration's answer, and when it came.
type heldRegistration struct {
	status int
	body   string
	at     time.Time
}

type heldRegistrationStartedKey struct{}

type heldRegistrationClock struct{ clock.Clock }

func (c heldRegistrationClock) WithDeadline(ctx context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := c.Clock.WithDeadline(ctx, deadline)
	if started, ok := ctx.Value(heldRegistrationStartedKey{}).(func()); ok {
		started()
	}
	return ctx, cancel
}

// heldReconnectRun makes the run-th run's trials on a listener of its own, and returns how many of
// their first registrations answered other than 200.
func heldReconnectRun(t *testing.T, run int) int {
	rig, hold, _, client := heldReplyListener(t)
	// The routes stay on the rig's held clock (holdRouteBounds): the one span the verdict times,
	// the held reconnect, is timed by the trial on the machine's clock.
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	l := &heldReconnectListener{rig: rig, hold: hold, client: client, relays: relays}
	rig.deps.clock = heldRegistrationClock{rig.deps.clk()}
	// Registered while the listener holds no durable binding, so no relay runs until a trial
	// starts them.
	for i := range heldReconnectSessions {
		sessionID := fmt.Sprintf("ses_held_reconnect_%02d", i)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		l.sessions = append(l.sessions, sessionID)
	}
	failed := 0
	for trial := range heldReconnectTrials {
		failed += l.trial(t, l.sessions[run*heldReconnectTrials+trial])
	}
	t.Logf("run %d: %d of the %d first registrations of its %d trials answered other than 200",
		run+1, failed, heldReconnectTrials*heldReconnectSessions, heldReconnectTrials)
	return failed
}

// trial makes one trial whose relay restart in flight at the cut is held's, and returns how many
// of the sessions' registrations answered other than 200.
func (l *heldReconnectListener) trial(t *testing.T, held string) int {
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
		t.Fatalf("the relay restart of %s ended its read other than at the drop: want a new %q line and no new %q line for it in the listener log",
			held, relayInterestsLost, relayInterestsRanOut)
	}

	// 4. Every registration starts its budget and cannot confirm its session while the hub is cut.
	l.registering.Store(0)
	arrived := make([]time.Time, len(l.sessions))
	answers := make([]chan heldRegistration, len(l.sessions))
	for i, sessionID := range l.sessions {
		answers[i] = make(chan heldRegistration, 1)
		arrived[i] = time.Now()
		go func() {
			recorder := httptest.NewRecorder()
			var started atomic.Bool
			ctx := context.WithValue(t.Context(), heldRegistrationStartedKey{}, func() {
				if started.CompareAndSwap(false, true) {
					l.registering.Add(1)
				}
			})
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1")))
			l.rig.mux.ServeHTTP(recorder, request)
			answers[i] <- heldRegistration{status: recorder.Code, body: recorder.Body.String(), at: time.Now()}
		}()
	}
	testwait.Until(t, "each registration to start its budget while the hub is cut", func() (int64, bool) {
		reached := l.registering.Load()
		return reached, reached >= int64(len(l.sessions))
	})
	// A registration that answered while the hub was cut answered without it, which is never 200,
	// and counts as any other answer does.
	got := make([]*heldRegistration, len(l.sessions))
	for i, sessionID := range l.sessions {
		select {
		case early := <-answers[i]:
			got[i] = &early
			if early.status == http.StatusOK {
				t.Errorf("%s's registration answered 200 while the hub was cut: %s", sessionID, early.body)
			}
			t.Logf("%s's registration answered %d while the hub was cut, before the restore: %s", sessionID, early.status, early.body)
		default:
		}
	}

	// 5. The hub is back. The held reconnect ends once the listener's connections are up again,
	// inside the budget of every registration made while the hub was cut, and each registration
	// answers.
	restored := time.Now()
	l.hold.Restore()
	reconnected := l.awaitConnections(t, ctx)
	budget := l.rig.deps.registrationBudgetOr()
	var reconnect time.Duration
	for i, sessionID := range l.sessions {
		span := reconnected.Sub(arrived[i])
		if span > budget {
			t.Errorf("the listener's connections were up again %s after %s's registration arrived, past its budget of %s", span, sessionID, budget)
		}
		reconnect = max(reconnect, span)
	}
	failed := 0
	var last time.Duration
	for i, sessionID := range l.sessions {
		if got[i] == nil {
			answer := testwait.Receive(t, "the answer of "+sessionID+"'s registration", answers[i])
			got[i] = &answer
		}
		if got[i].status != http.StatusOK {
			failed++
			t.Logf("%s's first registration after the held reconnect answered %d: %s", sessionID, got[i].status, got[i].body)
		}
		last = max(last, got[i].at.Sub(restored))
	}
	endRead()
	// Only join the canceled read; the trial reads nothing of its end (see the test's doc).
	_ = testwait.Receive(t, "the shared stream read to return", streamRead)
	t.Logf("%s's relay restart held: %d of %d registrations answered other than 200; the listener's connections were up again %s after the first registration arrived (budget %s), and the last answer came %s after the restore",
		held, failed, len(l.sessions), reconnect, budget, last)
	return failed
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
