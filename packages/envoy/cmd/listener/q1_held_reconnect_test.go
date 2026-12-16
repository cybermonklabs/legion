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
// registration made while the hub is cut waits for it, and answers once the hub is back within
// the registration's budget (sendRequestBudget, 3.5 s from its arrival). This is c-q1's equivalent
// of the held-reconnect harness #4278 was measured with. That measurement found what held the first
// registration past its budget at main: two reads in flight at the drop whose replies the drop
// lost, each waiting out its own deadline. One is the shared stream read (Client.readStreamState),
// which every session consumer call of a registration waits on. The other is a relay restart's
// read of the session's interests (sessionRelays.restart), made under the session's lock, which
// the session's registration takes. With no request in flight at the drop, 0 of 30 answered
// otherwise.
//
// Each run is a listener of its own whose /v1 routes, session consumers and relays reach the hub
// through a hold (testnats.ReplyHold), with its 32 sessions registered. Each trial forces that
// scenario, in this order, and holds another session's relay restart each time:
//
//  1. it puts both reads in flight with their replies withheld, and reads each as a fact: the hold
//     withheld the stream read's reply after answering its flush, so the read waits for that
//     reply (HeldReplies.Withheld, Flushed), and it withheld the reply to the restart's read while
//     the restart holds the session's lock;
//  2. it cuts the listener's connections and refuses every reconnect (ReplyHold.Cut), until the
//     main connection reads down;
//  3. it sends one registration for each of the 32 sessions, and reads each one in its consumer
//     call (sessionDelivery.beforeRegister) and unanswered: that call goes on only on the
//     session-consumer connection, which the hold refuses, so none can answer 200 yet;
//  4. it restores the hub and reads each registration's answer.
//
// The verdict rests on that order and on no time of the test's own: every wait is for a fact,
// within the test's deadline (testwait). The one span on the real clock is the held reconnect
// itself, the test's subject: from the cut until the listener's clients connect again, at nats.go's
// first reconnect attempt after the restore, which a client of one server makes one reconnect wait
// after its drop (connect.go's ReconnectWait, one second), inside the budget each registration
// runs from its arrival.
//
// It prints the count of the 960 first registrations of its 30 trials that answered other than 200
// once, at its end, in the line c-q1's command reads from column one (so on standard output and
// not through t.Logf, whose lines go test indents), and fails when that count is not 0.
//
// The control is the same test with connWatch.bound returning ctx unchanged
// (internal/bus/request_lost.go), main's counterpart of the lost-reply fix: the held relay restart
// then keeps the session's lock until its read's own deadline (relayRestartCallBudget, 5 s), past
// the budget of that session's registration, which answers 503 at that budget's end, about 3.5 s
// after the restore (the registrations reach their consumer calls just before it), in every trial;
// in most trials other sessions' registrations answer 503 as well, another call having held their
// session's lock for the consumer call's whole budget.
func TestFirstRegistrationsAfterAHeldHubReconnectAnswer200(t *testing.T) {
	// Not parallel: each registration must answer 200 within sendRequestBudget's 3.5 s of arrival.
	// That span holds nats.go's one-second reconnect wait.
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

// heldReconnectListener is one run's listener (heldReplyListener) with its relays and its
// registered sessions, and the count of registrations that have reached their consumer call
// (sessionDelivery.beforeRegister).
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

// heldReconnectRun makes the run-th run's trials on a listener of its own, and returns how many of
// their first registrations answered other than 200.
func heldReconnectRun(t *testing.T, run int) int {
	rig, hold, _, client := heldReplyListener(t)
	// The routes are put back on the real clock, which the rig holds: the verdict is whether each
	// registration answers 200 within its budget (sendRequestBudget), which only the clock ends.
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	l := &heldReconnectListener{rig: rig, hold: hold, client: client, relays: relays}
	// Set before the first registration reads it.
	rig.deps.consumers.beforeRegister = func() { l.registering.Add(1) }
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
	// The trial begins with both connections up: the main one as it reads itself, and the
	// session-consumer one as a stream read answered on it.
	testwait.Until(t, "the listener's main connection to be up (the last read is whether it was)", func() (bool, bool) {
		up := l.client.Connected()
		return up, up
	})
	_, err := consumers.StreamID(ctx)
	for bus.Reconnected(ctx, err) {
		_, err = consumers.StreamID(ctx)
	}
	if err != nil {
		t.Fatalf("read the stream's identity on the session-consumer connection: %v", err)
	}
	// The relays start afresh, as at a listener's start: the trial before's are stopped first, so
	// the restart whose read the hold keeps is the only one of its session.
	l.relays.setOwned(false)
	if !l.relays.runs.wait(ctx) {
		t.Fatal("the session relays still ran at the test's deadline after they gave the durable binding up")
	}

	// 1. The shared stream read, as a session consumer call makes it (SessionConsumers.StreamID).
	// It flushes behind its request (bus.Client's requestConfirmed), so it waits for its reply
	// once the hold has withheld that reply and forwarded the flush's answer.
	stream := l.hold.Hold("$JS.API.STREAM.INFO." + bus.Stream)
	readCtx, endRead := context.WithCancel(ctx)
	defer endRead()
	streamRead := make(chan error, 1)
	go func() {
		_, err := consumers.StreamID(readCtx)
		streamRead <- err
	}()
	testwait.Receive(t, "the hold to withhold the reply to the shared stream read", stream.Withheld())
	testwait.Receive(t, "the hold to forward the answer to the shared stream read's flush", stream.Flushed())
	// The hold holds one prefix at a time, and the server sends the stream read no second reply,
	// so the hold moves on to held's interest row. The restart reads it by a KV direct get, which
	// sends no flush behind it: it waits for its reply from the moment the hold withholds it.
	interest := l.hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + ".$KV." + bus.InterestBucket + "." + held)
	l.relays.setOwned(true)
	testwait.Receive(t, "the hold to withhold the reply to the relay restart's read of "+held+"'s interests", interest.Withheld())
	if users := lockUsers(&l.rig.deps.consumers.locks, held); users != 1 {
		t.Fatalf("%d callers hold or wait for %s's lock while its relay restart waits for its read's reply, want the restart alone", users, held)
	}

	// 2. The hub is cut, and every reconnect refused until the restore.
	l.hold.Cut()
	testwait.Until(t, "the listener's main connection to read down once the hub was cut (the last read is whether it still read up)", func() (bool, bool) {
		up := l.client.Connected()
		return up, !up
	})

	// 3. One registration of each session, each read in its consumer call and unanswered.
	l.registering.Store(0)
	answers := make([]chan heldRegistration, len(l.sessions))
	for i, sessionID := range l.sessions {
		answers[i] = make(chan heldRegistration, 1)
		go func() {
			recorder := httptest.NewRecorder()
			l.rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
			answers[i] <- heldRegistration{status: recorder.Code, body: recorder.Body.String(), at: time.Now()}
		}()
	}
	testwait.Until(t, "each registration to reach its consumer call while the hub is cut (the last read is how many had)", func() (int64, bool) {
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

	// 4. The hub is back, and each registration answers.
	restored := time.Now()
	l.hold.Restore()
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
	// Only join the canceled read; the registrations above decide the trial's result.
	_ = testwait.Receive(t, "the shared stream read to return", streamRead)
	t.Logf("%s's relay restart held: %d of %d registrations answered other than 200, the last %s after the restore",
		held, failed, len(l.sessions), last)
	return failed
}
