package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cutSweepRig is a sweep rig whose session-consumer connection reaches the hub through a hold
// (testnats.ReplyHold), while its listener's main client and the test's view of the session
// consumers reach it directly: a cut of the hold takes down the connection every consumer call
// goes on and no other.
func cutSweepRig(t *testing.T) (*sweepRig, *testnats.ReplyHold) {
	t.Helper()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	return newSweepRigVia(t, url, hold.URL(), sweepRecordTTL, &stateClock{}), hold
}

// cutConsumerConnection cuts the hold, refusing every reconnect through it until Restore or the
// test's end, and returns once a call on the session-consumer connection sends nothing and answers
// the loss at once (bus.RequestUnsent), as every consumer call reads the connection before its
// send.
func cutConsumerConnection(t *testing.T, rig *sweepRig, hold *testnats.ReplyHold) {
	t.Helper()
	hold.Cut()
	t.Cleanup(hold.Restore)
	consumers := rig.deps.consumers.consumers
	testwait.Until(t, "a stream read on the session-consumer connection to answer the loss unsent once the hub was cut (the last read is its answer)", func() (string, bool) {
		_, err := consumers.StreamID(testwait.Context(t))
		return fmt.Sprint(err), bus.RequestUnsent(err)
	})
}

// restoreConsumerConnection ends the hold's cut and returns once a call on the session-consumer
// connection is answered.
func restoreConsumerConnection(t *testing.T, rig *sweepRig, hold *testnats.ReplyHold) {
	t.Helper()
	hold.Restore()
	consumers := rig.deps.consumers.consumers
	testwait.Until(t, "a stream read on the session-consumer connection to be answered once the hub was restored (the last read is its answer)", func() (string, bool) {
		_, err := consumers.StreamID(testwait.Context(t))
		return fmt.Sprint(err), err == nil
	})
}

// requireNoErrorLog fails the test when the rig's listener logged at ERROR.
func requireNoErrorLog(t *testing.T, rig *sweepRig) {
	t.Helper()
	if logs := rig.harness.logs.String(); strings.Contains(logs, `"level":"ERROR"`) {
		t.Fatalf("the listener logged at ERROR: %s", logs)
	}
}

// A registration of a session that has a consumer, whose consumer call made under the session's
// lock finds the session-consumer connection down for the whole of the registration's budget,
// answers the bus-unavailable 503, as a registration during any outage the bus did not answer
// does (sessionDelivery.refused, writeStoreError), logs nothing at ERROR, and does not hold the
// session back: its next registration, made once the connection is back, is answered. The row
// holds the session's lock while the registration reads the stream, which answers, and cuts the
// connection before it hands the lock over: the locked call answers the loss at once, unsent, and
// the registration lets the lock go and waits for the connection (relockAfterReconnect) until the
// row moves the routes' clock past the registration's budget.
//
// The control is sessionDelivery.refused answering an unanswered call as the ordinary
// consumer_error refusal: the registration answers 503 consumer_error, and the row fails at its
// check of the answer.
func TestARegistrationWhoseLockedCallFindsItsConnectionCutForTheWholeBudgetAnswers503(t *testing.T) {
	t.Parallel()
	rig, hold := cutSweepRig(t)
	const sessionID = "ses_cut_create_budget"
	rig.register(t, sessionID)
	fake := clocktest.New(time.Now())
	rig.deps.clock, rig.deps.consumers.clock = fake, fake
	locks := &rig.deps.consumers.locks
	unlock := locks.lock(sessionID)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "e"))))
		answered <- recorder
	}()
	// The registration joins the lock's callers once it has read the stream and armed its budgets
	// on the fake.
	awaitLockUsers(t, locks, sessionID, 2)
	cutConsumerConnection(t, rig, hold)
	unlock()
	awaitLockUsers(t, locks, sessionID, 0)
	fake.Advance(max(rig.deps.registrationBudgetOr(), rig.deps.consumers.registrationCallBudgetOr()))
	recorder := testwait.Receive(t, "the answer of "+sessionID+"'s registration", answered)

	var answer struct {
		Error    string          `json:"error"`
		Reason   string          `json:"reason"`
		Delivery json.RawMessage `json:"delivery"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the registration's answer %s: %v", recorder.Body.String(), err)
	}
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
		!strings.HasPrefix(answer.Error, busUnansweredPrefix) || !strings.Contains(answer.Error, bus.ErrRequestLostWithConnection.Error()) ||
		answer.Reason != "" || (len(answer.Delivery) != 0 && string(answer.Delivery) != "null") {
		t.Fatalf("the registration whose locked call found its connection cut for the whole budget answered %d (Retry-After %q) %s, want the bus-unavailable 503 naming the loss",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	requireNoErrorLog(t, rig)
	restoreConsumerConnection(t, rig, hold)
	rig.register(t, sessionID)
}

// A delete of a gone session's consumer whose delete call finds the session-consumer connection
// down for the whole of its budget reports the consumer kept, as a delete during any outage does,
// logs nothing at ERROR, and leaves the consumer standing; the sweep's next pass, made once the
// connection is back, deletes it. The session's record is read on the listener's main
// connection, which stays up, so the delete reaches its call; that call answers the loss at once,
// unsent, and the delete lets the session's lock go and waits for the connection
// (relockAfterReconnect) until the row moves the delete's clock past its budget
// (sessionConsumerCallTimeout).
//
// The control is tryDelete reporting a delete whose call brought no answer as deleted: the row
// fails at its check of what the delete reported.
func TestADeleteWhoseConnectionIsCutForItsWholeBudgetLeavesTheConsumerToTheSweep(t *testing.T) {
	t.Parallel()
	rig, hold := cutSweepRig(t)
	const sessionID = "ses_cut_delete_budget"
	rig.register(t, sessionID)
	rig.now.advance(sweepLapse)
	rig.requireState(t, sessionID, session.Gone)
	fake := clocktest.New(time.Now())
	rig.deps.consumers.clock = fake
	cutConsumerConnection(t, rig, hold)
	gone := make(chan bool, 1)
	go func() { gone <- rig.deps.consumers.deleteConsumer(testwait.Context(t), rig.deps, sessionID, nil) }()
	// The delete arms its budget once it holds the session's lock, so the lock read free after that
	// is one it let go to wait for the connection.
	fake.AwaitArmed(t, "the budget of the delete of "+sessionID+"'s consumer", 1)
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 0)
	fake.Advance(sessionConsumerCallTimeout)
	if testwait.Receive(t, "the delete of "+sessionID+"'s consumer to return", gone) {
		t.Fatal("the delete whose connection was cut for its whole budget reported the consumer gone")
	}
	requireNoErrorLog(t, rig)
	rig.requireConsumer(t, sessionID)
	restoreConsumerConnection(t, rig, hold)
	rig.sweep.pass(testwait.Context(t))
	rig.requireNoConsumer(t, sessionID)
}
