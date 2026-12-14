package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
// which this moves past the store budget and the write's own bound after it once the write has
// been swallowed, the whole time its retries have (recordRegistration). A write that shared that
// budget would fail as a WARN beside a 200.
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
	clock.Advance(sendRequestBudget + knownRecordWriteBound())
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
	clock.Advance(sendRequestBudget + knownRecordWriteBound())
	recorder := testwait.Receive(t, "the registration's answer once its record write's bound had passed", answers)
	if recorder.Code == http.StatusOK {
		t.Fatalf("the registration whose record chunk never landed answered 200 %s: the session is registered with no record", recorder.Body.String())
	}
	wantWriteBusUnanswered(t, "POST /v1/interests/subscribe with a chunk of its record unwritten", recorder)

	js, err := direct.JetStream()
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

// knownRecordRelayRig is a known-session rig whose listener's bus runs through a relay
// (startListenerRelay), on a fake clock the row moves (stillClock), with the known-session bucket
// on a connection of the test's own that the relay does not carry.
func knownRecordRelayRig(t *testing.T) (*knownSessionRig, *listenerRelay, *clocktest.Fake, natsgo.KeyValue) {
	t.Helper()
	url := testnats.URL(t)
	relay := startListenerRelay(t, url)
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newKnownSessionRigOn(t, client, url)
	clock := rig.stillClock()
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream()
	if err != nil {
		t.Fatalf("open a JetStream context on a connection of the test's own: %v", err)
	}
	kv, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	return rig, relay, clock, kv
}

// knownRecordWrite is the protocol line of a write of sessionID's known-session record, as the
// relay sees the listener send it.
func knownRecordWrite(sessionID string) string {
	return "PUB $KV." + bus.KnownSessionBucket + "." + sessionID
}

// A registration whose known-session write stalls past that write's own bound writes it again in
// the time its budget has left, and is answered 200 once a write lands, never before: the record
// is in the bucket. The relay swallows the first write and everything after it; the row moves the
// routes' clock past that write's bound and drops the relay's links, so the swallowed write never
// reaches the server and the listener's connection comes back through the relay for the retry.
func TestARegistrationWhoseKnownSessionWriteStallsWritesItAgainWithinItsBudget(t *testing.T) {
	t.Parallel()
	rig, relay, clock, kv := knownRecordRelayRig(t)
	const sessionID = "ses_record_written_again"
	relay.arm(knownRecordWrite(sessionID), 1)
	answers := serveInBackground(rig.mux, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
	testwait.Receive(t, "the registration's first known-session write to reach the silent bus", relay.swallowed)
	clock.Advance(knownRecordWriteBound())
	relay.drop()
	recorder := testwait.Receive(t, "the registration's answer after its first write's bound passed", answers)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose first known-session write stalled answered %d %s, want 200 once a retry of it lands", recorder.Code, recorder.Body.String())
	}
	if _, err := kv.Get(sessionID); err != nil {
		t.Fatalf("the registration answered 200 with no known-session record of %s in the bucket: %v", sessionID, err)
	}
}

// A registration whose known-session write lands while its answer is lost writes it again, and
// that retry's compare-and-swap, which the landed write moved the record under, is read against
// the bucket's leader: a record naming the registration's principal is answered 200, and one
// another principal wrote since is left as it stands and answered 503. The relay holds the write
// while the row moves the routes' clock past the write's bound, so the listener has given up on
// the write before it reaches the server.
func TestARegistrationWhoseKnownSessionWriteLandsUnansweredIsSettledOnTheLeader(t *testing.T) {
	t.Parallel()
	t.Run("its own write landed", func(t *testing.T) {
		t.Parallel()
		rig, relay, clock, kv := knownRecordRelayRig(t)
		const sessionID = "ses_record_landed_unanswered"
		relay.pause(knownRecordWrite(sessionID), 1, func() { clock.Advance(knownRecordWriteBound()) })
		recorder := testwait.Receive(t, "the registration whose first write's answer was lost",
			serveInBackground(rig.mux, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID))))
		if recorder.Code != http.StatusOK {
			t.Fatalf("the registration whose first known-session write landed unanswered answered %d %s, want 200 from the record it left", recorder.Code, recorder.Body.String())
		}
		entry, err := kv.Get(sessionID)
		if err != nil {
			t.Fatalf("read %s's known-session record: %v", sessionID, err)
		}
		var stored session.KnownSession
		if err := json.Unmarshal(entry.Value(), &stored); err != nil || !stored.PrincipalRecorded || stored.Principal != "" {
			t.Fatalf("the record the registration was answered 200 on is %s (%v), want its own, naming its principal", entry.Value(), err)
		}
	})
	t.Run("another principal wrote since", func(t *testing.T) {
		t.Parallel()
		rig, relay, clock, kv := knownRecordRelayRig(t)
		const sessionID = "ses_record_written_since"
		another, err := json.Marshal(session.KnownSession{SessionID: sessionID, Principal: "principal-another", PrincipalRecorded: true, LastSeen: rig.clock.Now().UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		var written uint64
		var putErr error
		relay.pause(knownRecordWrite(sessionID), 1, func() {
			written, putErr = kv.Put(sessionID, another)
			clock.Advance(knownRecordWriteBound())
		})
		recorder := testwait.Receive(t, "the registration whose record another principal wrote over",
			serveInBackground(rig.mux, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID))))
		if putErr != nil {
			t.Fatalf("write the other principal's record: %v", putErr)
		}
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
			t.Fatalf("the registration whose record another principal wrote since answered %d %s, want 503 with Retry-After: 1", recorder.Code, recorder.Body.String())
		}
		entry, err := kv.Get(sessionID)
		if err != nil || entry.Revision() != written {
			t.Fatalf("the bucket's record of %s is %v (%v), want the other principal's at revision %d, written over by nothing", sessionID, entry, err, written)
		}
	})
}

// A registration whose first known-session write stalls, and whose retry stalls to its own end too,
// still gives the leader read after that retry its own time (knownRecordLeaderRead), and answers
// within the registration's budget and the write's bound after it: the 4.5 s
// knownRecordWriteTimeout's comment promises. The relay holds each write while the row moves the
// routes' clock: past the first write's bound, then to the deadline the retry's write armed, which
// must leave the leader read its time before the answer's end. Both writes reach the server after
// the listener gave up on them, so the record the leader holds is the first one's.
func TestARegistrationWhoseRetriedKnownSessionWriteRunsOutStillReadsTheLeader(t *testing.T) {
	t.Parallel()
	rig, relay, clock, _ := knownRecordRelayRig(t)
	const sessionID = "ses_record_retry_ran_out"
	started := clock.Now()
	answerBy := started.Add(rig.deps.registrationBudgetOr() + knownRecordWriteBound())
	retryEnds := answerBy.Add(-knownRecordLeaderRead())
	retried, moved := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(moved) })
	t.Cleanup(release)
	relay.pauseEach(knownRecordWrite(sessionID),
		func() { clock.Advance(knownRecordWriteBound()) },
		func() {
			close(retried)
			<-moved
		})
	answers := serveInBackground(rig.mux, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
	testwait.Receive(t, "the registration's retried known-session write to reach the relay", retried)
	clock.AwaitArmedAt(t, "the retry's write to end before the leader read's own time", retryEnds)
	clock.Set(retryEnds)
	release()
	recorder := testwait.Receive(t, "the registration whose retried write ran out", answers)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration answered %d %s, want 200 from the leader's record its first write left, read after the retry ran out", recorder.Code, recorder.Body.String())
	}
	if answered := clock.Now(); answered.After(answerBy) {
		t.Fatalf("the registration answered %s after it began, past the %s its budget and its record write's bound allow", answered.Sub(started), answerBy.Sub(started))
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
				admission, err := rig.known.AdmitRegistration(ctx, sessionID, "service:"+gateService)
				if err == nil {
					err = rig.known.RecordRegistrationWithin(ctx, admission, session.KnownSession{
						SessionID: sessionID,
						Principal: "service:" + gateService,
					})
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
		clock.Advance(sendRequestBudget + knownRecordWriteBound())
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
