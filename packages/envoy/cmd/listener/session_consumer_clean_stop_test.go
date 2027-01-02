package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
)

func (rig *sessionConsumerReapRig) stop(t *testing.T, sessionID, query string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := stopSession(t, rig.mux, sessionID, query)
	awaitConsumerDeletes(t, rig.delivery, "the stop of "+sessionID+" returns")
	return recorder
}

func stopSession(t *testing.T, mux *http.ServeMux, sessionID, query string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/v1/sessions/" + sessionID
	if query != "" {
		path += "?" + query
	}
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, path, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("stop %s: status %d: %s", sessionID, recorder.Code, recorder.Body.String())
	}
	return recorder
}

func awaitConsumerDeletes(t testing.TB, delivery *sessionDelivery, before string) {
	t.Helper()
	if delivery != nil && !delivery.deletes.wait(testwait.Context(t)) {
		t.Fatalf("a consumer delete of the listener was still running at the shared give-up, before %s", before)
	}
}

func awaitConsumerDeletesAtEnd(t testing.TB, delivery *sessionDelivery) {
	t.Cleanup(func() { awaitConsumerDeletes(t, delivery, "the session-consumer connection closes") })
}

func (rig *sessionConsumerReapRig) requireNoConsumer(t *testing.T, sessionID, when string) {
	t.Helper()
	awaitConsumerGone(t, rig.consumers, sessionID, when)
}

func TestACleanStopDeletesTheStoppedSessionsConsumer(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerReapRig(t)
	rig.register(t, "ses_clean_stop")
	rig.register(t, "ses_still_here")
	rig.requireConsumer(t, "ses_clean_stop", "after its registration")
	rig.requireConsumer(t, "ses_still_here", "after its registration")

	answer := rig.stop(t, "ses_clean_stop", "")

	if answer.Body.Len() != 0 {
		t.Fatalf("the stop answered with a body: %s", answer.Body.String())
	}
	if entry, err := rig.sessions.Get("ses_clean_stop"); err == nil {
		t.Fatalf("the stopped session's record stands: %+v", entry)
	}
	rig.requireNoConsumer(t, "ses_clean_stop", "after the stop that deleted its record")
	rig.requireConsumer(t, "ses_still_here", "after another session's clean stop")
}

func TestACleanStopReportsNoFilterLeftOnTheSessionItTookAway(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_clean_stop_restore"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.issue.CLEANSTOPRESTORE.>"))

	rig.deregister(t, sessionID, "")

	rig.awaitNoConsumer(t, sessionID)
	if _, err := rig.deps.sessions.Refresh(context.Background(), sessionID); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the bucket answers %v for %s's record, want no record at all: the stop's delete removes the consumer only where it reads none", err, sessionID)
	}
	if logs := rig.harness.logs.String(); strings.Contains(logs, repairRecordGoneLine) {
		t.Errorf("the clean stop of %s reports a filter of an older row left on its consumer; it wrote none, and this line on a stop that wrote nothing is a WARN on every clean stop and every reap:\n%s", sessionID, logs)
	}
}

func TestAConditionalStopDeletesTheConsumerOnlyWhenItDeletesTheRecord(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerReapRig(t)
	rig.register(t, "ses_relaunched")
	registered, err := rig.sessions.Get("ses_relaunched")
	if err != nil {
		t.Fatalf("read the relaunch's registration: %v", err)
	}
	rig.requireConsumer(t, "ses_relaunched", "after its registration")

	outlived := rig.stop(t, "ses_relaunched", fmt.Sprintf("if_not_registered_after=%d", registered.UpdatedAt-1))

	kept := stopAnswer(t, outlived)
	if kept.Deleted == nil || *kept.Deleted || kept.Reason != "the registration was written after the moment the delete belongs to" {
		t.Fatalf("answer = %+v, want the registration kept with its reason", kept)
	}
	if _, err := rig.sessions.Get("ses_relaunched"); err != nil {
		t.Fatalf("the kept registration is gone: %v", err)
	}
	rig.requireConsumer(t, "ses_relaunched", "after a stop its registration outlived")

	covered := rig.stop(t, "ses_relaunched", fmt.Sprintf("if_not_registered_after=%d", registered.UpdatedAt))

	deleted := stopAnswer(t, covered)
	if deleted.Deleted == nil || !*deleted.Deleted || deleted.Reason != "" {
		t.Fatalf("answer = %+v, want the registration deleted", deleted)
	}
	if entry, err := rig.sessions.Get("ses_relaunched"); err == nil {
		t.Fatalf("the stopped session's record stands: %+v", entry)
	}
	rig.requireNoConsumer(t, "ses_relaunched", "after the stop that deleted its record")
}

func stopAnswer(t *testing.T, recorder *httptest.ResponseRecorder) listenerwire.DeleteSessionResponse {
	t.Helper()
	var answer listenerwire.DeleteSessionResponse
	if err := json.NewDecoder(recorder.Body).Decode(&answer); err != nil {
		t.Fatalf("decode the stop's answer: %v", err)
	}
	return answer
}

func TestAConditionalStopThatKeepsTheRecordLeavesTheConsumerAlone(t *testing.T) {
	t.Parallel()
	const storedInstance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	const stoppingInstance = "0b7a4c1e9d3f5a2b0b7a4c1e9d3f5a2b"
	for _, kept := range []struct {
		name         string
		registration func(t *testing.T, sessionID string) string
		query        func(stored session.SessionEntry) string
		reason       string
	}{
		{
			name: "the record is another client instance's",
			registration: func(t *testing.T, sessionID string) string {
				return instanceRegistration(t, sessionID, "epoch-1", storedInstance)
			},
			query:  func(session.SessionEntry) string { return "client_instance_id=" + stoppingInstance },
			reason: "the registration belongs to another client instance",
		},
		{
			name: "the record was written after the moment the stop belongs to",
			registration: func(t *testing.T, sessionID string) string {
				return consumerRegistration(sessionID, "epoch-1")
			},
			query: func(stored session.SessionEntry) string {
				return fmt.Sprintf("if_not_registered_after=%d", stored.UpdatedAt-1)
			},
			reason: "the registration was written after the moment the delete belongs to",
		},
	} {
		t.Run(kept.name, func(t *testing.T) {
			rig, fake := newRelayRigOnFakeClock(t)
			sessionID := "ses_kept_stop_" + id.New()
			agent := contracts.LegacyAgentSubject(sessionID)
			standIn := startSessionStandIn(t, rig.url, sessionID, answerReceived)
			rig.subscribe(t, kept.registration(t, sessionID))
			held, _ := rig.storeEvent(t, agent)
			requireFrames(t, standIn.receive(t, 1), held)
			created := consumerCreatedAt(t, rig, sessionID, "before the stop")

			answer := stopAnswer(t, rig.deregister(t, sessionID, "?"+kept.query(rig.entry(t, sessionID))))

			if answer.Deleted == nil || *answer.Deleted || answer.Reason != kept.reason {
				t.Fatalf("answer = %+v, want the registration kept for the reason %q", answer, kept.reason)
			}
			if _, err := rig.harness.sessions.Get(sessionID); err != nil {
				t.Fatalf("the kept registration of %s is gone: %v", sessionID, err)
			}
			rig.noneThroughMarker(t, standIn, sessionID)
			if retry := fake.Now().Add(relayRetryFirst); slices.ContainsFunc(fake.Armed(), retry.Equal) {
				t.Fatalf("the relay has a retry armed for %s after a stop that kept its consumer", retry)
			}
			if again := consumerCreatedAt(t, rig, sessionID, "after the stop that kept its record"); !again.Equal(created) {
				t.Fatalf("the consumer of %s was created at %s and the stop that kept its record left one created at %s; want the session's own consumer untouched",
					sessionID, created, again)
			}
		})
	}
}

func TestACleanStopDeletesTheConsumerOfACallerThatHungUpOnceItsRecordWasGone(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerReapRig(t)
	const sessionID = "ses_hung_up"
	rig.register(t, sessionID)
	rig.requireConsumer(t, sessionID, "after its registration")
	freezeRegistrationBudgets(rig.deps)

	hangUp, hungUp := context.WithCancel(context.Background())
	defer hungUp()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+sessionID, nil).WithContext(hangUp)
	release := sync.OnceFunc(rig.delivery.locks.lock(sessionID))
	defer release()
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.mux.ServeHTTP(recorder, request)
	}()
	awaitLockWaitOrDone(t, &rig.delivery.locks, sessionID, served, "the consumer delete")
	rig.waitForRecordDeleted(t, sessionID)

	hungUp()
	release()
	testwait.Receive(t, "the clean stop to answer", served)

	if recorder.Code != http.StatusOK {
		t.Fatalf("the stop of %s answered %d: %s", sessionID, recorder.Code, recorder.Body.String())
	}
	rig.requireNoConsumer(t, sessionID, "after the stop whose caller hung up on it")
}

func TestACleanStopsRelayHandOverNeverPromisesAFurtherDelivery(t *testing.T) {
	t.Parallel()
	rig, sessionID, _, _ := relayHoldingOneMessage(t, "ses_stopped_handover_")

	rig.deregister(t, sessionID, "")

	logs := requireHandOverOfAGoneSession(t, rig, sessionID, "stopped")
	const againAtOnce = "session relay stopped; it gave the server back the messages it held, so they are delivered again at once rather than after the consumer's ack wait"
	const afterTheAckWait = "session relay stopped; it could not give the server back every message it held, and each one it did not is delivered again only after the consumer's ack wait"
	for _, promise := range []string{againAtOnce, afterTheAckWait} {
		if strings.Contains(logs, promise) {
			t.Fatalf("the hand-over of the stopped session %s reports its messages delivered again; the stop deleted the consumer they were naked into, so nothing delivers them:\n%s",
				sessionID, logs)
		}
	}

	awaitConsumerGone(t, rig.consumers, sessionID, "after the clean stop")
}

func handOverLineNaming(t *testing.T, logs, sessionID string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["session_id"] != sessionID {
			continue
		}
		if msg, ok := record["msg"].(string); ok && strings.HasPrefix(msg, "session relay stopped;") {
			found = append(found, record)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d hand-over lines name session %s, want exactly 1:\n%s", len(found), sessionID, logs)
	}
	return found[0]
}

const handOverRecordGoneLine = "session relay stopped; the session has no record, so nothing relays it and it gave the server back nothing: the messages it held stand on the session's consumer, the relay that takes the session at its next registration restarts that consumer at the ack floor and sends each once more, and nobody is delivered them where a stop or a reap deleted that consumer with the record"

func relayHoldingOneMessage(t *testing.T, prefix string) (*relayRig, string, *sessionStandIn, contracts.Envelope) {
	t.Helper()
	rig, _ := newRelayRigOnFakeClock(t)
	sessionID := prefix + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), stored)
	awaitAckState(t, rig.consumers, sessionID, 1, 0)
	return rig, sessionID, standIn, stored
}

func requireHandOverOfAGoneSession(t *testing.T, rig *relayRig, sessionID, went string) string {
	t.Helper()
	awaitLogLine(t, rig, "session relay stopped;")
	logs := rig.harness.logs.String()
	report := handOverLineNaming(t, logs, sessionID)
	if report["msg"] != handOverRecordGoneLine {
		t.Fatalf("the hand-over line of the %s session %s reads %q, want %q", went, sessionID, report["msg"], handOverRecordGoneLine)
	}
	if report["reason"] != "session_gone" {
		t.Fatalf("the hand-over line of the %s session %s names reason %#v, want session_gone: the cache holds no record of it", went, sessionID, report["reason"])
	}
	if returned, ok := report["returned"].(float64); !ok || returned != 0 {
		t.Fatalf("the hand-over line of the %s session %s counts returned %#v, want the number 0: the relay gives a session with no record back nothing of the message it held:\n%v", went, sessionID, report["returned"], report)
	}
	return logs
}

func answerReceived(relayedFrame) []string { return []string{bus.RelayReplyReceived} }

func instanceRegistration(t *testing.T, sessionID, epoch, instanceID string, topics ...string) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(consumerRegistration(sessionID, epoch, topics...)), &body); err != nil {
		t.Fatalf("decode the registration of %s: %v", sessionID, err)
	}
	body["client_instance_id"] = instanceID
	registration, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", sessionID, err)
	}
	return string(registration)
}

func consumerCreatedAt(t *testing.T, rig *relayRig, sessionID, when string) time.Time {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("the consumer of %s %s: %v; want the stream holding it", sessionID, when, err)
	}
	return info.Created
}
