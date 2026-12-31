package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (rig *sessionConsumerRig) deregister(t *testing.T, sessionID, query string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := rig.deregisterWithoutWaiting(t, sessionID, query)
	awaitConsumerDeletes(t, rig.deps.consumers, "the deregistration of "+sessionID+" returns")
	return recorder
}

func (rig *sessionConsumerRig) deregisterWithoutWaiting(t *testing.T, sessionID, query string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+sessionID+query, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("DELETE /v1/sessions/%s%s: status %d: %s", sessionID, query, recorder.Code, recorder.Body.String())
	}
	return recorder
}

func (rig *sessionConsumerRig) requireNoConsumer(t *testing.T, sessionID string) {
	t.Helper()
	if info, err := rig.consumers.Info(context.Background(), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		name, _ := bus.SessionConsumerName(sessionID)
		t.Fatalf("the stream holds %s (%+v, %v); want it deleted with the registration", name, info, err)
	}
}

func (rig *sessionConsumerRig) awaitNoConsumer(t *testing.T, sessionID string) {
	t.Helper()
	awaitConsumerGone(t, rig.consumers, sessionID, "after deregistration")
}

func awaitConsumerGone(t *testing.T, consumers *bus.SessionConsumers, sessionID, when string) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the consumer of "+sessionID+" to be gone "+when, func() (string, bool) {
		info, err := consumers.Info(ctx, sessionID)
		return fmt.Sprintf("%+v, %v", info, err), errors.Is(err, bus.ErrSessionConsumerNotFound)
	})
}

func (rig *sessionConsumerRig) requireConsumer(t *testing.T, sessionID string) {
	t.Helper()
	if _, err := rig.consumers.Info(context.Background(), sessionID); err != nil {
		name, _ := bus.SessionConsumerName(sessionID)
		t.Fatalf("the stream holds no %s (%v); want the consumer of the live registration", name, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestDeregistrationOfTheSessionsOwnInstanceDeletesItsConsumer(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const (
		sessionID  = "ses_deregister_own_instance"
		instanceID = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	)
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"client_instance_id":"`+instanceID+`","delivery":{"consumer":true,"epoch":"e"}}`)
	rig.requireConsumer(t, sessionID)

	recorder := rig.deregister(t, sessionID, "?client_instance_id="+instanceID)

	if got := strings.TrimSpace(recorder.Body.String()); got != `{"deleted":true}` {
		t.Fatalf("the answer is %s, want {\"deleted\":true}", got)
	}
	rig.awaitNoConsumer(t, sessionID)
}

func TestDeregistrationOfAnotherInstanceKeepsTheSessionConsumer(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const (
		sessionID = "ses_deregister_other_instance"
		holding   = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		leaving   = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	)
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"client_instance_id":"`+holding+`","delivery":{"consumer":true,"epoch":"e"}}`)

	recorder := rig.deregister(t, sessionID, "?client_instance_id="+leaving)

	var answer listenerwire.DeleteSessionResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
	}
	if answer.Deleted == nil || *answer.Deleted || answer.Reason != "the registration belongs to another client instance" {
		t.Fatalf("the answer is %+v, want the registration kept for another client instance", answer)
	}
	if entry := rig.entry(t, sessionID); entry.Delivery != session.DeliveryConsumer {
		t.Fatalf("the session entry is %+v, want the other instance's registration still in consumer delivery", entry)
	}
	rig.requireConsumer(t, sessionID)
}

func TestADeletedSessionsConsumerIsNotBroughtBackByTheRelaysRetry(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigOnFakeClock(t)
	sessionID := "ses_deregister_retry_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, stored)
	var run *relayRun
	withHeldRelayFrame(t, rig, frames[0], func(frame *relayFrame) { run = frame.run })

	expireReceiptWait(t, fake)
	pause := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the unresponsive relay's pause backoff", pause)
	failed := failCreates(t, rig, sessionID, 1)
	fake.Set(pause)
	probe := standIn.receive(t, 1)
	requireFrames(t, probe, stored)
	standIn.reply(probe[0], bus.RelayReplyReceived)
	awaitCreateFailure(t, failed)
	fake.AwaitArmedAt(t, "the relay's retry after its failed create", pause.Add(relayRetryFirst))

	rig.deregisterWithoutWaiting(t, sessionID, "")
	ctx := testwait.Context(t)
	if !rig.deps.consumers.deletes.wait(ctx) {
		t.Fatal("the consumer delete did not finish")
	}
	testwait.Receive(t, "the deregistered session's relay to end", run.done)

	_, pull, outcome := rig.relays.restart(ctx, &relayRun{sessionID: sessionID})
	if pull != nil {
		pull.Stop()
		t.Fatal("a restart after the deregistration pulled from a consumer, want none")
	}
	rig.requireNoConsumer(t, sessionID)
	if outcome != relayMissing {
		t.Fatalf("restart after deregistration returned %v, want relayMissing", outcome)
	}
}

func TestAPublishToALaneTheListenerOwnsIsRefused(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	lanes := bus.ListenerOwnLanes()
	if len(lanes) == 0 {
		t.Fatal("the listener owns no lane of the stream; this row has nothing to refuse")
	}
	for _, lane := range lanes {
		subject := lane + "mine"
		t.Run(subject, func(t *testing.T) {
			recorder, _ := publishThrough(d,
				`{"topic":"`+subject+`","source":"agent","message":"{\"floor\":1,\"stream_id\":\"mine\"}"}`)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("publish to %s: status %d, body %s; want 400", subject, recorder.Code, recorder.Body.String())
			}
			if body := recorder.Body.String(); !strings.Contains(body, lane) {
				t.Fatalf("the refusal of %s is %q, want it to name the lane %s it lies under", subject, body, lane)
			}
			if _, err := client.LastStoredMessage(testwait.Context(t), subject); !errors.Is(err, natsgo.ErrMsgNotFound) {
				t.Fatalf("the stream holds a message on %s (%v); the refused publish stored nothing", subject, err)
			}
		})
	}

	const publisher, project = "ses_lane_publisher", "INFRA"
	brokerWake, err := native.BrokerWakeSubject(publisher)
	if err != nil {
		t.Fatal(err)
	}
	notice, err := native.NoticeSubject(project, publisher)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]struct {
		subject string
		msgID   func(nonce string) (string, error)
	}{
		native.BrokerWakePrefix: {brokerWake, native.BrokerWakeMessageID},
		native.NoticePrefix:     {notice, native.NoticeKeptMessageID},
	}
	envoyLanes := bus.StreamFilterLanes()
	if len(envoyLanes) != len(rows) {
		t.Fatalf("the stream's filter lanes are %q; the rows publish on %d", envoyLanes, len(rows))
	}
	for _, lane := range envoyLanes {
		addStreamSubject(t, client.JS(), lane+">")
	}
	for _, lane := range envoyLanes {
		row, ok := rows[lane]
		if !ok {
			t.Fatalf("no row publishes on the lane %s", lane)
		}
		t.Run(row.subject, func(t *testing.T) {
			dedupeKey, err := row.msgID(id.New())
			if err != nil {
				t.Fatal(err)
			}
			recorder, _ := publishThrough(d,
				`{"topic":"`+row.subject+`","source":"agent","message":"a lane message","dedupe_key":"`+dedupeKey+`"}`)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("publish to %s: status %d, body %s; want 400", row.subject, recorder.Code, recorder.Body.String())
			}
			if body := recorder.Body.String(); !strings.Contains(body, lane) {
				t.Fatalf("the refusal of %s is %q, want it to name the lane %s it lies under", row.subject, body, lane)
			}
			if _, err := client.LastStoredMessage(testwait.Context(t), row.subject); !errors.Is(err, natsgo.ErrMsgNotFound) {
				t.Fatalf("the stream holds a message on %s (%v); the refused publish stored nothing", row.subject, err)
			}
		})
	}
}

func TestADeregistrationAnswersWhileItsConsumerDeleteWaits(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_deregister_answers_first"
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"e"}}`)
	rig.requireConsumer(t, sessionID)
	freezeRegistrationBudgets(rig.deps)
	unlock := sync.OnceFunc(rig.deps.consumers.locks.lock(sessionID))
	defer unlock()

	recorder := httptest.NewRecorder()
	answered := make(chan struct{})
	go func() {
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+sessionID, nil))
		close(answered)
	}()

	testwait.Receive(t, "the deregistration answer while the consumer's delete waits", answered)
	if recorder.Code != http.StatusOK {
		t.Fatalf("DELETE /v1/sessions/%s: status %d: %s", sessionID, recorder.Code, recorder.Body.String())
	}
	rig.requireConsumer(t, sessionID)

	unlock()

	rig.awaitNoConsumer(t, sessionID)
}

// If this test fails because it is brittle, delete it.
func TestACleanStopKeepsTheConsumerOfARegistrationThatLandedUnderIt(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_deregister_races_registration"
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"epoch-1"}}`)
	rig.requireConsumer(t, sessionID)
	freezeRegistrationBudgets(rig.deps)
	stopAt := strconv.FormatInt(rig.entry(t, sessionID).UpdatedAt, 10)

	unlock := sync.OnceFunc(rig.deps.consumers.locks.lock(sessionID))
	defer unlock()
	relaunched := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
			strings.NewReader(`{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
				"delivery":{"consumer":true,"epoch":"epoch-2"}}`)))
		relaunched <- recorder
	}()
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 2)

	answer := rig.deregisterWithoutWaiting(t, sessionID, "?if_not_registered_after="+stopAt)

	if got := strings.TrimSpace(answer.Body.String()); got != `{"deleted":true}` {
		unlock()
		t.Fatalf("the clean stop answered %s, want {\"deleted\":true}: this row is about the delete that outcome starts", got)
	}
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 3)
	unlock()
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 0)

	recorder := testwait.Receive(t, "the relaunch's registration to answer", relaunched)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the relaunch's registration: status %d: %s", recorder.Code, recorder.Body.String())
	}
	if entry := rig.entry(t, sessionID); entry.Epoch != "epoch-2" || entry.Delivery != session.DeliveryConsumer {
		t.Fatalf("the session entry is %+v, want the relaunch's registration in consumer delivery at epoch-2", entry)
	}
	rig.requireConsumer(t, sessionID)
}

type laggingFollowerBucket struct {
	natsgo.KeyValue
	gets *atomic.Int64
}

func (kv laggingFollowerBucket) Get(string) (natsgo.KeyValueEntry, error) {
	kv.gets.Add(1)
	return nil, natsgo.ErrKeyNotFound
}

func TestTheConsumerDeleteReadsTheSessionBucketsLeader(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_delete_reads_the_leader"
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"e"}}`)
	rig.requireConsumer(t, sessionID)
	rig.harness.sessions.StopWatch()
	directGets := &atomic.Int64{}
	swapSessionBucket(t, rig.deps.consumers, rig.harness.sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
		return laggingFollowerBucket{KeyValue: kv, gets: directGets}
	})
	ctx := context.Background()
	if _, err := rig.harness.sessions.Refresh(ctx, sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the direct get of %s answers %v, want %v: this row needs the answer a copy that is behind gives", sessionID, err, natsgo.ErrKeyNotFound)
	}
	if _, err := rig.harness.sessions.RefreshFromLeader(ctx, sessionID); err != nil {
		t.Fatalf("the leader's read of %s: %v, want the live registration the bucket holds", sessionID, err)
	}
	directGets.Store(0)

	gone := rig.deps.consumers.deleteConsumer(ctx, rig.deps, sessionID, nil, nil)

	if gone {
		t.Error("the delete reported the consumer gone; the bucket's leader holds this session's registration, so the consumer that delivers to it must stand")
	}
	if made := directGets.Load(); made != 0 {
		t.Errorf("the delete made %d direct get(s) of the session bucket, want none: a copy that is behind answers one, and its not-found takes the consumer of a live session", made)
	}
	rig.requireConsumer(t, sessionID)
}

func TestADeregistrationWhoseLookupFailedAnswers503AndItsRepeatDeletes(t *testing.T) {
	t.Parallel()
	const (
		sessionID  = "ses_deregister_lookup_failed"
		instanceID = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
		query      = "?client_instance_id=" + instanceID
	)
	url := testnats.URL(t)
	lookups := testnats.StartFailedLookups(t, url, "$KV."+bus.SessionBucket+"."+sessionID)
	rig := newSessionConsumerRigOn(t, setupPublishTestClientOn(t, lookups.URL()), url)
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"client_instance_id":"`+instanceID+`","delivery":{"consumer":true,"epoch":"e"}}`)
	refused := httptest.NewRecorder()

	lookups.Fail()
	rig.mux.ServeHTTP(refused, httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+sessionID+query, nil))
	lookups.Mend(t)

	if refused.Code != http.StatusServiceUnavailable || refused.Header().Get("Retry-After") != "1" ||
		!strings.Contains(refused.Body.String(), busUnansweredPrefix) || !strings.Contains(refused.Body.String(), testnats.LookupFailed) {
		t.Fatalf("the deregistration whose lookup failed answered %d, Retry-After %q, %s; want 503, 1 and a body naming %q",
			refused.Code, refused.Header().Get("Retry-After"), refused.Body.String(), testnats.LookupFailed)
	}
	if entry := rig.entry(t, sessionID); entry.ClientInstanceID != instanceID {
		t.Fatalf("after the deregistration whose lookup failed the entry is %+v, want the registration of %s", entry, instanceID)
	}
	rig.requireConsumer(t, sessionID)

	repeated := rig.deregister(t, sessionID, query)

	if got := strings.TrimSpace(repeated.Body.String()); got != `{"deleted":true}` {
		t.Fatalf("the repeated deregistration answered %s, want {\"deleted\":true}", got)
	}
	rig.awaitNoConsumer(t, sessionID)
}
