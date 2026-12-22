package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A registration whose store work before its known-session record spent the whole store budget
// still writes that record before it answers 200 (answerRegistration): the write is bounded on its
// own, so a send to the session once it has stopped is stored on the record rather than refused
// 404. On a box under 32 busy loops that work can take the budget, and a write that shared it
// would then never be sent, so the registration would be answered 200 with no record
// (dispatch://INFRA-3149). Here the spent budget is made, not waited for. The routes run on a fake
// clock (stillClock), and the registration's own repair of the session's consumer, which runs
// after its entry is written and before the renewal and the record (confirmRegistered,
// beforeRepairPlan), moves that clock past sendRequestBudget: from there on every bucket call the
// budget bounds is a context that has ended, which is what a loaded box leaves the record write
// with. The repair itself runs on a bound of the real clock, so the clock's move does not change
// it.
//
// The answer is read as the client reads it: a 200 must leave the record in the bucket, read
// there rather than from the listener's copy, and the send after the session's clean stop must be
// the stored 200 with state stopped and recipient_state gone. A registration refused here instead
// would be as good an answer, since its client registers again; what may never happen is the 200
// with no record.
func TestARegistrationWhoseBudgetTheStepsBeforeItsRecordSpentStillWritesTheRecordBeforeIts200(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t)
	clock := rig.stillClock()
	const sessionID = "ses_spent_budget"

	var spent sync.Once
	var advanced atomic.Bool
	rig.deps.consumers.beforeRepairPlan = func() {
		spent.Do(func() {
			clock.Advance(sendRequestBudget)
			advanced.Store(true)
		})
	}
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
	// The hook is this rig's own, and goes off here, before the stop below: that stop answers
	// before its delete of the session's consumer, whose repair runs on a goroutine of its own and
	// reads the hook (deleteAfterAnswer, repairRegistered). Set back here it is ordered before that
	// goroutine starts; set back in a cleanup it was written while the delete could still read it:
	// a data race.
	rig.deps.consumers.beforeRepairPlan = nil

	if !advanced.Load() {
		t.Fatal("the registration ran no repair of its consumer, so nothing spent its budget and this row shows nothing")
	}
	if recorder.Code != http.StatusOK {
		t.Logf("the registration whose budget was spent answered %d %s: refused, so its client registers again", recorder.Code, recorder.Body.String())
		return
	}
	if revision := rig.revision(t, sessionID); revision == 0 {
		t.Fatalf("the registration whose budget was spent answered 200 %s with no known-session record in the bucket: a send to the session once it stops is refused 404 rather than stored",
			recorder.Body.String())
	}
	rig.stop(t, sessionID)
	rig.sendOnStillClock(t, sessionID, nil).requireAnswer(t, "a send to the stopped session the registration recorded", sessionStateStopped, session.Gone)
}

// A registration whose known-session record write does not land is refused with the
// bus-unavailable 503 and Retry-After: 1, which every client registers again on, and never
// answered 200: a 200 there is a session registered with no record, one a send cannot be stored
// for once it stops. The listener's bus runs through a relay that swallows the record's write and
// everything after it, so the write is sent and never answered; the routes run on a fake clock,
// which this moves past the store budget once the write has been swallowed, past the write's own
// bound with it. A write that shared that budget would fail as a WARN beside a 200.
func TestARegistrationWhoseKnownSessionRecordIsNotWrittenIsRefusedForItsClientToRetry(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	relay := startListenerRelay(t, url)
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newKnownSessionRigOn(t, client, url)
	clock := rig.stillClock()
	const sessionID = "ses_record_unwritten"

	relay.arm("PUB $KV."+bus.KnownSessionBucket+"."+sessionID, 1)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
		answers <- recorder
	}()
	testwait.Receive(t, "the registration's known-session record write to reach the silent bus", relay.swallowed)
	select {
	case recorder := <-answers:
		t.Fatalf("the registration answered %d %s while its record write was still unanswered", recorder.Code, recorder.Body.String())
	default:
	}
	// Past the budget and the write's own bound after it, so no retry of the write is left
	// (answerRegistration).
	clock.Advance(rig.deps.registrationBudgetOr() + knownRecordWriteBound())
	recorder := testwait.Receive(t, "the registration's answer once its record write's bound had passed", answers)
	if recorder.Code == http.StatusOK {
		t.Fatalf("the registration whose known-session record write never landed answered 200 %s: the session is registered with no record", recorder.Body.String())
	}
	wantWriteBusUnanswered(t, "POST /v1/interests/subscribe with its record write unanswered", recorder)
}

// A registration whose known-session record is stored in chunks (kvchunk.Write), and one of whose
// chunk writes does not land, is refused as a whole record's unanswered write is: with the
// bus-unavailable 503, never 200. The record counts as written only once its last chunk and its
// manifest have landed. The registration also leaves no record of the session that reads as
// written: the manifest is written after every chunk, so a reader of the bucket, and the
// listener's own copy, find no record rather than part of one. The relay swallows the first chunk
// write of the known-session bucket and everything after it. The control is
// TestAStoppedSessionPastTheMaxPayloadIsStillSentToAndCounted, where a known-session record of the
// same size is written in chunks, answered 200, and read back with every topic.
func TestARegistrationWhoseKnownSessionChunkIsNotWrittenIsRefusedAndLeavesNoRecord(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	relay := startListenerRelay(t, url)
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newKnownSessionRigOn(t, client, url)
	clock := rig.stillClock()
	const sessionID = "ses_record_chunk_unwritten"
	// The wide topics of the size rows, past the server's max payload, less their last topic, a
	// role lane, which would make the registration a claim of that role too.
	wide := wideTopics(300, 3900, "legion-controller")
	topics := wide[:len(wide)-1]
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	if size, maxPayload := len(mustJSON(t, topics)), int(direct.MaxPayload()); size <= maxPayload {
		t.Fatalf("the topics take %d bytes as JSON, within the server's max payload of %d bytes: the record would be stored whole", size, maxPayload)
	}

	relay.arm("$KV."+bus.KnownSessionBucket+"."+kvchunk.Prefix, 1)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID, topics...)))
		answers <- recorder
	}()
	testwait.Receive(t, "the first chunk write of the registration's known-session record to reach the silent bus", relay.swallowed)
	select {
	case recorder := <-answers:
		t.Fatalf("the registration answered %d %s while a chunk write of its record was still unanswered", recorder.Code, recorder.Body.String())
	default:
	}
	clock.Advance(rig.deps.registrationBudgetOr() + knownRecordWriteBound())
	recorder := testwait.Receive(t, "the registration's answer once its record write's bound had passed", answers)
	if recorder.Code == http.StatusOK {
		t.Fatalf("the registration whose record chunk never landed answered 200 %s: the session is registered with no record", recorder.Body.String())
	}
	wantWriteBusUnanswered(t, "POST /v1/interests/subscribe with a chunk of its record unwritten", recorder)

	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open a JetStream context on a connection of the test's own: %v", err)
	}
	kv, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if entry, err := kv.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the bucket holds %s's record after a chunk of it was not written (%v, %v), want none: no part of a record reads as written", sessionID, entry, err)
	}
	if record, ok := rig.known.Get(sessionID); ok {
		t.Fatalf("the listener's copy holds %s's record %+v after a chunk of it was not written, want none", sessionID, record)
	}
}

func TestRegistrationCompletionObservation(t *testing.T) {
	t.Parallel()
	t.Run("each terminal 200 including repeats and topic warnings", func(t *testing.T) {
		t.Parallel()
		rig := setupKnownRig(t)
		rig.stillClock()
		const sessionID = "ses_completion"
		for i, topics := range [][]string{nil, nil, {"notifications.>"}} {
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", topics...)))
			if recorder.Code != http.StatusOK {
				t.Fatalf("registration %d answered %d %s; want 200", i+1, recorder.Code, recorder.Body.String())
			}
			if len(topics) > 0 {
				var answer listenerwire.SubscribeResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || len(answer.Warnings) == 0 {
					t.Fatalf("registration of a private wildcard answered %s, %v; want an admitted warning", recorder.Body.String(), err)
				}
			}
			requireRegistrationCompletions(t, rig.harness.logs.String(), i+1)
		}
	})
	for _, row := range []struct {
		name  string
		known *session.KnownSessions
		warn  bool
	}{
		{name: "no known-session store"},
		{name: "known-session bucket not open", known: &session.KnownSessions{}, warn: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := setupKnownRig(t)
			rig.stillClock()
			rig.deps.known = row.known
			for i := range 2 {
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration("ses_completion_degraded", "epoch-1")))
				if recorder.Code != http.StatusOK {
					t.Fatalf("registration answered %d %s; want 200", recorder.Code, recorder.Body.String())
				}
				if row.warn && !strings.Contains(recorder.Body.String(), knownBucketNotOpenWarning) {
					t.Fatalf("registration answered %s; want the bucket-not-open warning", recorder.Body.String())
				}
				requireRegistrationCompletions(t, rig.harness.logs.String(), i+1)
			}
		})
	}
	t.Run("early refusals", func(t *testing.T) {
		t.Parallel()
		rig := setupKnownRig(t)
		for _, row := range []struct {
			name   string
			method string
			body   string
			status int
		}{
			{name: "method", method: http.MethodGet, body: `{}`, status: http.StatusMethodNotAllowed},
			{name: "malformed JSON", method: http.MethodPost, body: `{`, status: http.StatusBadRequest},
			{name: "missing session", method: http.MethodPost, body: `{}`, status: http.StatusBadRequest},
			{name: "port after attempt", method: http.MethodPost, body: `{"session_id":"ses_completion_port","port":1234}`, status: http.StatusBadRequest},
			{name: "consumer not requested", method: http.MethodPost, body: `{"session_id":"ses_completion_no_consumer","self_subscribed":true,"topics":[]}`, status: http.StatusConflict},
		} {
			t.Run(row.name, func(t *testing.T) {
				request := postJSON("/v1/interests/subscribe", row.body)
				request.Method = row.method
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, request)
				if recorder.Code != row.status {
					t.Fatalf("registration answered %d %s; want %d", recorder.Code, recorder.Body.String(), row.status)
				}
				requireRegistrationCompletions(t, rig.harness.logs.String(), 0)
			})
		}
	})
	t.Run("session binding refusal", func(t *testing.T) {
		t.Parallel()
		rig := newGateRig(t)
		token := rig.serviceToken("ses_completion_token", gateService)
		recorder := rig.registerTitled(t, token, "ses_completion_other", "not this token's session")
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("registration answered %d %s; want 403", recorder.Code, recorder.Body.String())
		}
		requireRegistrationCompletions(t, rig.harness.logs.String(), 0)
	})
	for _, row := range []struct {
		name    string
		initial bool
		person  bool
		status  int
		events  int
		line    string
	}{
		{name: "same-principal record stands with warning", initial: true, status: http.StatusOK, events: 2,
			line: "listener known-session record not written; the record that stands names this registration's principal"},
		{name: "principal admission refusal", initial: true, person: true, status: http.StatusServiceUnavailable, events: 1,
			line: "listener refused a registration whose principal it could not record first"},
		{name: "first record store refusal", status: http.StatusRequestEntityTooLarge,
			line: "listener known-session record not written; the registration is refused with the store's answer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const sessionID = "ses_completion_store"
			rig := newGateRig(t)
			token := rig.serviceToken(sessionID, gateService)
			if row.initial {
				rig.registerOn(t, token, sessionID)
				requireRegistrationCompletions(t, rig.harness.logs.String(), 1)
			}
			js := rig.harness.client.JS()
			info, err := js.StreamInfo("KV_" + bus.KnownSessionBucket)
			if err != nil {
				t.Fatalf("read the known-session stream: %v", err)
			}
			info.Config.MaxMsgSize = 1
			if _, err := js.UpdateStream(&info.Config); err != nil {
				t.Fatalf("make the known-session stream refuse record writes: %v", err)
			}
			if row.person {
				token = rig.personToken(sessionID, gatePerson)
			}
			recorder := rig.registerTitled(t, token, sessionID, "a changed registration")
			if recorder.Code != row.status {
				t.Fatalf("registration answered %d %s; want %d", recorder.Code, recorder.Body.String(), row.status)
			}
			if _, present := registrationKeyFields(t, recorder.Body.Bytes())["registration_proof"]; present {
				t.Fatal("a refused record write returned a registration proof")
			}
			if row.status == http.StatusServiceUnavailable && recorder.Header().Get("Retry-After") != "1" {
				t.Errorf("principal refusal carries Retry-After %q; want 1", recorder.Header().Get("Retry-After"))
			}
			if len(linesIn(rig.harness.logs.String(), row.line, nil)) != 1 {
				t.Fatalf("registration did not reach %q:\n%s", row.line, rig.harness.logs.String())
			}
			requireRegistrationCompletions(t, rig.harness.logs.String(), row.events)
		})
	}
	t.Run("late principal refusal after admission", func(t *testing.T) {
		t.Parallel()
		rig := setupKnownRig(t)
		rig.stillClock()
		const sessionID = "ses_completion_principal_race"
		ctx := testwait.Context(t)
		raced := make(chan error, 1)
		var once sync.Once
		rig.deps.consumers.beforeRepairPlan = func() {
			once.Do(func() {
				admission, err := rig.known.AdmitRegistration(ctx, sessionID, "service:"+gateService, nil, nil)
				if err == nil {
					err = rig.known.RecordRegistrationWithin(ctx, admission, session.KnownSession{
						SessionID: sessionID,
						Principal: "service:" + gateService,
					}, nil)
				}
				raced <- err
			})
		}
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1")))
		rig.deps.consumers.beforeRepairPlan = nil
		if err := testwait.Receive(t, "another principal to be recorded after admission", raced); err != nil {
			t.Fatalf("record the other principal: %v", err)
		}
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
			!strings.Contains(recorder.Body.String(), session.ErrRecordWrittenSince.Error()) {
			t.Fatalf("registration answered %d (Retry-After %q) %s; want the late principal-fence 503", recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
		}
		requireRegistrationCompletions(t, rig.harness.logs.String(), 0)
	})
	t.Run("late known-session write unanswered", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		relay := startListenerRelay(t, url)
		client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the listener's bus through the relay: %v", err)
		}
		t.Cleanup(client.Close)
		rig := newKnownSessionRigOn(t, client, url)
		clock := rig.stillClock()
		const sessionID = "ses_completion_unwritten"
		relay.arm("PUB $KV."+bus.KnownSessionBucket+"."+sessionID, 1)
		answers := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1")))
			answers <- recorder
		}()
		testwait.Receive(t, "the registration's final known-session write to be swallowed", relay.swallowed)
		requireRegistrationCompletions(t, rig.harness.logs.String(), 0)
		clock.Advance(rig.deps.registrationBudgetOr() + knownRecordWriteBound())
		recorder := testwait.Receive(t, "the registration whose final write was unanswered", answers)
		wantWriteBusUnanswered(t, "the final known-session write", recorder)
		requireRegistrationCompletions(t, rig.harness.logs.String(), 0)
	})
}

func requireRegistrationCompletions(t *testing.T, logs string, want int) {
	t.Helper()
	records := linesIn(logs, "listener registration accepted", nil)
	if len(records) != want {
		t.Fatalf("got %d terminal registration events; want %d:\n%s", len(records), want, logs)
	}
	for _, record := range records {
		if record["level"] != "INFO" || record["outcome"] != "accepted" || record["status"] != float64(200) {
			t.Errorf("terminal registration event = %v; want INFO, outcome accepted and numeric status 200", record)
		}
		for key := range record {
			switch key {
			case "time", "level", "msg", "machine_id", "instance", "ts", "outcome", "status":
			default:
				t.Errorf("terminal registration event carries unexpected field %q: %v", key, record)
			}
		}
	}
}

// A registration whose first write of its known-session record stalls past that write's own bound
// sends it again within what is left of the record's window, and the retry that lands is answered
// 200 with the record in the bucket (answerRegistration). The first attempt keeps its whole bound:
// the routes run on a clock that only this row moves (stillClock), and the store's fault holds the
// first write until that bound has passed on it, as a write a reconnect left unanswered is held.
// No 200 comes without the record: the bucket is read, not the listener's copy.
func TestAKnownRecordWriteThatStallsPastItsBoundLandsOnARetryInTheWindow(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t)
	clock := rig.stillClock()
	start := clock.Now()
	const sessionID = "ses_record_retry_lands"
	var attempts atomic.Int32
	stalled := make(chan struct{}, 1)
	rig.known.SetRegistrationWriteFault(func(ctx context.Context, id string) error {
		if id != sessionID || attempts.Add(1) > 1 {
			return nil
		}
		stalled <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	t.Cleanup(func() { rig.known.SetRegistrationWriteFault(nil) })
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
		answers <- recorder
	}()
	testwait.Receive(t, "the registration's first record write to stall", stalled)
	clock.Advance(knownRecordWriteBound())
	recorder := testwait.Receive(t, "the registration's answer after its record write was sent again", answers)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose first record write stalled answered %d %s; want the 200 of the retry that landed", recorder.Code, recorder.Body.String())
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the registration made %d record writes; want the stalled one and one retry", got)
	}
	if revision := rig.revision(t, sessionID); revision == 0 {
		t.Fatalf("the registration answered 200 %s with no known-session record in the bucket", recorder.Body.String())
	}
	if final := start.Add(rig.deps.registrationBudgetOr() + knownRecordWriteBound()); clock.Now().After(final) {
		t.Fatalf("the route's clock reads %v at the answer, past the record's window, which ends at %v", clock.Now(), final)
	}
	if lines := linesIn(rig.harness.logs.String(), "listener known-session record write sent again: no answer settled the attempt before", nil); len(lines) != 1 {
		t.Fatalf("the registration logged %d retry lines; want one:\n%s", len(lines), rig.harness.logs.String())
	}
}

// A registration whose first record write stalls past its bound, and whose retry stalls to just
// short of the end of the time the retry may write and is then refused by the bucket, still gives
// the read of the bucket's leader after that retry time of its own, and answers within the
// record's window, the budget and the write's bound after it (4.5 s): the retry's write is bounded
// to end knownRecordLeaderRead before that window does (answerRegistration). The session's first
// registration recorded it as the principal it registers as, so the leader read finds the record
// standing and the registration is answered 200 with the record's WARN. The refusal is returned
// while the retry's context still runs, so it is the store's answer and not that context's end.
func TestAStalledRecordWriteAndARefusedRetryStillLeaveTheLeaderReadItsTime(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t)
	clock := rig.stillClock()
	const sessionID = "ses_record_retry_refused"
	first := httptest.NewRecorder()
	rig.mux.ServeHTTP(first, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", "notifications.team.first")))
	if first.Code != http.StatusOK {
		t.Fatalf("the session's first registration answered %d %s; want 200", first.Code, first.Body.String())
	}
	start := clock.Now()
	final := start.Add(rig.deps.registrationBudgetOr() + knownRecordWriteBound())
	var attempts atomic.Int32
	stalled := make(chan int32, 2)
	refuse := make(chan struct{})
	var refused sync.Once
	t.Cleanup(func() { refused.Do(func() { close(refuse) }) })
	rig.known.SetRegistrationWriteFault(func(ctx context.Context, id string) error {
		if id != sessionID {
			return nil
		}
		attempt := attempts.Add(1)
		stalled <- attempt
		if attempt == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		<-refuse
		return fmt.Errorf("%w: the bucket refused the retry in this test", bus.ErrRefused)
	})
	t.Cleanup(func() { rig.known.SetRegistrationWriteFault(nil) })
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", "notifications.team.second")))
		answers <- recorder
	}()
	if attempt := testwait.Receive(t, "the registration's first record write to stall", stalled); attempt != 1 {
		t.Fatalf("attempt %d stalled first", attempt)
	}
	clock.Advance(knownRecordWriteBound())
	if attempt := testwait.Receive(t, "the registration's retry to stall", stalled); attempt != 2 {
		t.Fatalf("attempt %d stalled second", attempt)
	}
	// The retry's write is bounded to end knownRecordLeaderRead before the record's window does,
	// so the leader read after it keeps its own time. A fake clock's context reports no deadline
	// of its own, so the bound is read where it is armed.
	clock.AwaitArmedAt(t, "the retry's write bound, knownRecordLeaderRead before the record's window ends", final.Add(-knownRecordLeaderRead))
	// To just short of the end of the time the retry may write, where the bucket refuses it.
	clock.Set(final.Add(-knownRecordLeaderRead - time.Millisecond))
	refused.Do(func() { close(refuse) })
	recorder := testwait.Receive(t, "the registration's answer after its refused retry", answers)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration answered %d %s; want the 200 of a record that stands, read by the leader read after the refused retry", recorder.Code, recorder.Body.String())
	}
	if clock.Now().After(final) {
		t.Fatalf("the route's clock reads %v at the answer, past the record's window, which ends at %v", clock.Now(), final)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the registration made %d record writes; want the stalled one and the refused retry", got)
	}
	if lines := linesIn(rig.harness.logs.String(), "listener known-session record not written; the record that stands names this registration's principal", nil); len(lines) != 1 {
		t.Fatalf("the registration logged %d lines of a record that stands; want one:\n%s", len(lines), rig.harness.logs.String())
	}
}

// A registration whose first record write lands and loses its answer, as one a reconnect cut off
// is, sends the write again (answerRegistration), and that retry's compare-and-swap is refused by
// the record the first attempt wrote. The leader names this registration's principal, so the
// registration is answered 200 with the record's WARN (session.ErrRecordStands beside
// session.ErrRecordWrittenSince), and the record the first attempt wrote is left as it is. The
// store's fault makes the first attempt's write itself, through the store, and then answers it
// with a lost answer.
func TestARecordWriteThatLandedAndLostItsAnswerIsAnswered200AfterItsRetry(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t)
	rig.stillClock()
	const sessionID = "ses_record_answer_lost"
	var attempts atomic.Int32
	var landing atomic.Bool
	// firstRevision is the revision the first attempt's write landed at.
	var firstRevision atomic.Uint64
	rig.known.SetRegistrationWriteFault(func(ctx context.Context, id string) error {
		if id != sessionID || landing.Load() || attempts.Add(1) > 1 {
			return nil
		}
		// The first attempt's write lands: the same compare-and-swap the route's admission
		// allows, made here through the store with this fault out of its way.
		landing.Store(true)
		defer landing.Store(false)
		admission, err := rig.known.AdmitRegistration(ctx, sessionID, "", nil, nil)
		if err == nil {
			err = rig.known.RecordRegistrationWithin(ctx, admission, session.KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.lost"}}, nil)
		}
		if err != nil {
			return fmt.Errorf("the row could not land the first attempt: %w", err)
		}
		if entry, err := rig.kv.Get(sessionID); err == nil {
			firstRevision.Store(entry.Revision())
		}
		return errors.New("the write landed and its answer was lost with the connection")
	})
	t.Cleanup(func() { rig.known.SetRegistrationWriteFault(nil) })
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", "notifications.team.lost")))
	landed := firstRevision.Load()
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose first write landed and lost its answer answered %d %s; want 200", recorder.Code, recorder.Body.String())
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the registration made %d record writes; want the lost one and its retry", got)
	}
	if landed == 0 {
		t.Fatalf("the first attempt of %s landed no record the row could read", sessionID)
	}
	if lines := linesIn(rig.harness.logs.String(), "listener known-session record write sent again: no answer settled the attempt before", nil); len(lines) != 1 {
		t.Fatalf("the registration logged %d retry lines; want one:\n%s", len(lines), rig.harness.logs.String())
	}
	if lines := linesIn(rig.harness.logs.String(), "listener known-session record not written; the record that stands names this registration's principal", nil); len(lines) != 1 {
		t.Fatalf("the registration logged %d lines of a record that stands; want one:\n%s", len(lines), rig.harness.logs.String())
	}
	if got := rig.revision(t, sessionID); got != landed {
		t.Fatalf("the record of %s moved from revision %d to %d; want the record the first attempt wrote left as it is", sessionID, landed, got)
	}
}
