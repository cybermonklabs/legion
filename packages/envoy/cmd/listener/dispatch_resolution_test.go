package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// This file is the listener's half of the checks that a Dispatch send resolves a session by its id
// against a listener whose cache has not refilled. Dispatch's half of each is the test of the same
// name in internal/dispatch/outbox, which drives Dispatch's API against the listener's binary
// (listenerservertest); this half drives the listener as the rig of two listeners over one NATS
// (listenerRig), a warm one the sessions register through and a cold one whose session cache
// stopped following the bucket before any of them registered, and makes of the cold one the
// requests Dispatch's envoy client makes (dispatchFramesFile), on Dispatch's own identity.

// sendText is the message the send of dispatchFramesFile named name carries, which a frame that
// send stores holds.
func sendText(t *testing.T, name string) string {
	t.Helper()
	var body struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(loadDispatchFrames(t).Requests[name].Body), &body); err != nil || body.Message == "" {
		t.Fatalf("%s's %q names no message (%v)", dispatchFramesFile, name, err)
	}
	return body.Message
}

// requireFound fails the test unless answer is the cold listener's 200 to Dispatch's read of
// s by its id, naming s and the title its record carries.
func requireFound(t *testing.T, s *rigSession, answer *httptest.ResponseRecorder) {
	t.Helper()
	var info listenerwire.SessionInfo
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &info) != nil || info.SessionID != s.id || info.Title != s.title {
		t.Fatalf("the cold listener answered Dispatch's read of %s with %d %s, want 200 naming it and its title %q",
			s.id, answer.Code, answer.Body.String(), s.title)
	}
}

// requireSent fails the test unless answer is the cold listener's 200 to Dispatch's send to s,
// naming s as its recipient.
func requireSent(t *testing.T, s *rigSession, answer *httptest.ResponseRecorder) {
	t.Helper()
	var sent struct {
		Recipient string `json:"recipient"`
	}
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &sent) != nil || sent.Recipient != s.id {
		t.Fatalf("the cold listener answered Dispatch's send to %s with %d %s, want 200 naming it", s.id, answer.Code, answer.Body.String())
	}
}

// A person mentions a session the listener Dispatch asks has not refilled into its cache. Dispatch
// asks about the one session by id (GET /v1/registry/<session_id>), a route that reads the session
// store, and not for every live session (GET /v1/sessions), which is that one listener process's
// in-memory cache, where the working session is absent. So the cold listener answers Dispatch's
// read with the session, and the frame Dispatch then sends arrives at the agent's own endpoint.
func TestDispatchMentionResolvesASessionTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newListenerRig(t, nil)
	planner := rig.registerSession(t, "ses_planner", "Planner")

	requireFound(t, planner, rig.dispatchRequest(t, "the read of a session by its id", planner.id, ""))
	requireSent(t, planner, rig.dispatchRequest(t, "a send", planner.id, ""))
	if text, frame := sendText(t, "a send"), planner.awaitFrame(t); !strings.Contains(frame, text) {
		t.Fatalf("the frame %s received = %q, want the send's message %q", planner.id, frame, text)
	}
}

// A human broadcasts to two sessions the listener Dispatch asks has not refilled into its cache.
// Each selected session is read by id against the session store, so the cold listener answers
// Dispatch's read of each with the session, and both frames Dispatch sends arrive.
func TestDispatchBroadcastResolvesSessionsTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newListenerRig(t, nil)
	planner := rig.registerSession(t, "ses_planner", "Planner")
	tester := rig.registerSession(t, "ses_tester", "Tester")

	text := sendText(t, "a send")
	for _, live := range []*rigSession{planner, tester} {
		requireFound(t, live, rig.dispatchRequest(t, "the read of a session by its id", live.id, ""))
		requireSent(t, live, rig.dispatchRequest(t, "a send", live.id, ""))
	}
	for _, live := range []*rigSession{planner, tester} {
		if frame := live.awaitFrame(t); !strings.Contains(frame, text) {
			t.Fatalf("the frame %s received = %q, want the send's message %q", live.id, frame, text)
		}
	}
}

// stalledReadAnswers holds the cold listener's answer to Dispatch's read of a session by its id
// while its session bucket cannot be read: the test of TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer's
// name in internal/dispatch/outbox has Dispatch read that answer, so Dispatch is held to the wire
// this listener writes. -update writes it (testdata/README.md).
const stalledReadAnswers = "testdata/stalled-session-read-answer.json"

// A read of a session's record that never answers says nothing about whether that session is
// working, and the route that answers Dispatch's read of a session by its id must say so rather
// than invent an absence: an answer Dispatch reads as no live session would have it write a
// broadcast with every recipient excluded, frozen under its idempotency key, and record that
// wording on a mention's attempt.
//
// The cold listener runs on a fake clock, as on one machine's: each read of the stalled bucket ends
// at the listener's own bound (roleHolderReadTimeout) once the clock passes it, moved past only
// once armed at the moment that bound names. Its answer to each of the two reads is no 404 and no
// 200, and is the answer stalledReadAnswers holds, which Dispatch's half reads; the stream then
// holds nothing on either session's agent subject (nothingStoredFor), and nothing reaches either
// session's stand-in before a marker stored after the answers (nothingRelayedTo), which the
// listener relays behind any copy on any subject the session's consumer follows.
func TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	rig := newListenerRig(t, fake)
	planner := rig.registerSession(t, "ses_planner", "Planner")
	tester := rig.registerSession(t, "ses_tester", "Tester")
	stallSessionReads(t, rig.cold.consumers, rig.cold.sessions)

	var answer sentAnswer
	for _, s := range []*rigSession{planner, tester} {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.dispatchRequest(t, "the read of a session by its id", s.id, "") }()
		bound := fake.Now().Add(roleHolderReadTimeout)
		fake.AwaitArmedAt(t, "the cold listener's bound on its read of "+s.id, bound)
		fake.Set(bound)
		recorder := testwait.Receive(t, "the cold listener's answer to Dispatch's read of "+s.id, answered)
		if recorder.Code == http.StatusOK || recorder.Code == http.StatusNotFound {
			t.Fatalf("the cold listener answered Dispatch's read of %s, whose record it could not read, %d %s: want neither a session nor its absence",
				s.id, recorder.Code, recorder.Body.String())
		}
		answer = sentAnswer{Status: recorder.Code, RetryAfter: recorder.Header().Get("Retry-After")}
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer.Body); err != nil {
			t.Fatalf("decode the cold listener's answer %s: %v", recorder.Body.String(), err)
		}
		if reason, ok := answer.Body["error"].(string); ok {
			answer.Body["error"] = strings.ReplaceAll(reason, s.id, dispatchRequestTarget)
		}
	}
	if *update {
		data, err := json.MarshalIndent(answer, "", "  ")
		if err != nil {
			t.Fatalf("encode %s: %v", stalledReadAnswers, err)
		}
		if err := os.WriteFile(stalledReadAnswers, append(data, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", stalledReadAnswers, err)
		}
	} else {
		var held sentAnswer
		data, err := os.ReadFile(stalledReadAnswers)
		if err == nil {
			err = json.Unmarshal(data, &held)
		}
		if err != nil || !reflect.DeepEqual(held, answer) {
			t.Fatalf("the cold listener answered %+v, and %s holds %+v (%v): write it again with -update, and run Dispatch's test of this name",
				answer, stalledReadAnswers, held, err)
		}
	}
	rig.nothingStoredFor(t, planner)
	rig.nothingStoredFor(t, tester)
	rig.nothingRelayedTo(t, planner)
	rig.nothingRelayedTo(t, tester)
}

// An issue's claim is the one thing that says two sessions never work the same issue. Dispatch
// judges its holder by reading it by id against the session store, so a working session whose
// cache entry is still being refilled reads as the session it is, by the title its record carries,
// and only a holder the store has no record of reads as gone. Both sides are here: the cold
// listener answers Dispatch's read of a holder registered through the warm one with that holder,
// and its read of a session that genuinely ended with no live session.
func TestDispatchRefusesAClaimTakeoverWhileTheCacheRefills(t *testing.T) {
	t.Parallel()
	rig := newListenerRig(t, nil)
	holder := rig.registerSession(t, "ses_holder", "Implementer")
	requireFound(t, holder, rig.dispatchRequest(t, "the read of a session by its id", holder.id, ""))

	ended := rig.registerSession(t, "ses_ended", "Agent that stopped")
	rig.endSession(t, ended.id)
	gone := rig.dispatchRequest(t, "the read of a session by its id", ended.id, "")
	var refusal listenerwire.NoLiveSessionRefusal
	if gone.Code != http.StatusNotFound || json.Unmarshal(gone.Body.Bytes(), &refusal) != nil {
		t.Fatalf("the cold listener answered Dispatch's read of %s, whose record the bucket has lost, %d %s: want 404, no live session",
			ended.id, gone.Code, gone.Body.String())
	}
}

// agentWakesStored is every agent wake report for sessionID the stream holds on
// bus.LegionWakeTopic, in the order it stored them, each with the moment the stream stored it.
func (rig *listenerRig) agentWakesStored(t *testing.T, sessionID string) []bus.StoredMessage {
	t.Helper()
	var reports []bus.StoredMessage
	for _, message := range rig.stored(t, bus.LegionWakeTopic) {
		if wakeNamed(wakeReportIn(t, &natsgo.Msg{Data: message.Data}), wakeKindAgent, sessionID) {
			reports = append(reports, message)
		}
	}
	return reports
}

// A person's targeted message to a session that neither the listener's registry nor its
// known-session store holds is queued, not failed: the listener answers Dispatch's delivery read of
// the session (GET /v1/registry/<session_id>, stopped sessions included) with no live session, and
// Dispatch then stores on the session's own subject the envelope the listener's send route would
// have stored (Dispatch's queued copy, dispatchFramesFile), as its NATS client publishes it. That
// makes Dispatch a writer of the session's agent subject, and the listener decides that copy as it
// decides any other there (session.HandleAgentMessage): it finds no record, waits once for its
// agent wait, and then reports one agent wake, which brings a released pod back. It never
// acknowledges the copy in silence, and it logs no deferral, give-up or failure. The session that
// registers again under that id is then handed the copy by its consumer. Two sessions take that
// path here: a released Legion role's, whose interest row still names the listener it registered
// through until the reaper's pass, and one that no interest row names. The agent wait is the NATS
// server's (NakWithDelay), which no clock of this process drives: it is judged by the stream's own
// record of when it stored the copy and the wake.
func TestDispatchQueuesATargetedMessageForASessionNoStoreHolds(t *testing.T) {
	t.Parallel()
	rig := newListenerRig(t, nil)
	queued := loadDispatchFrames(t).QueuedMessage

	// Both cases run in the rig's own test, not in subtests: a subtest's connections get a NATS
	// account of their own (testnats.URL), so the stand-in registerSession starts there would hear
	// nothing the rig's listener relays.
	for _, tc := range []struct {
		session string
		row     bool
	}{
		// A session that no interest row names: each listener decides the copy from its own durable.
		{session: "ses_unknown", row: false},
		// A released Legion role's session, whose interest row names this listener.
		{session: "ses_released", row: true},
	} {
		subject := contracts.LegacyAgentSubject(tc.session)
		if tc.row {
			if _, err := rig.warm.registry.Upsert(store.Interest{SessionID: tc.session, MachineID: rigMachineID}, []string{subject}); err != nil {
				t.Fatalf("register %s's interest naming this listener: %v", tc.session, err)
			}
		}
		if read := rig.dispatchRequest(t, "a delivery's read of a session by its id", tc.session, ""); read.Code != http.StatusNotFound {
			t.Fatalf("the cold listener answered Dispatch's delivery read of %s, which no store holds, %d %s: want 404, no live session, which Dispatch queues the message for",
				tc.session, read.Code, read.Body.String())
		}

		item := contracts.AgentSendEnvelope(tc.session, queued.IdempotencyKey, contracts.Message{
			Source: queued.Source, Text: queued.Text, Payload: queued.Payload, Urgency: queued.Urgency, ExpectsReply: queued.ExpectsReply,
		})
		if _, err := rig.warm.client.PublishReportingDuplicateWithin(testwait.Context(t), item); err != nil {
			t.Fatalf("publish Dispatch's queued copy for %s: %v", tc.session, err)
		}
		stored, err := rig.warm.client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the copy stored on %s: %v", subject, err)
		}
		var copied contracts.Envelope
		if err := json.Unmarshal(stored.Data, &copied); err != nil || copied.EventID != item.EventID {
			t.Fatalf("the stream holds %s on %s, want Dispatch's queued copy %s (%v)", stored.Data, subject, item.EventID, err)
		}

		testwait.Eventually(t, "the listener to report the wake of "+tc.session, func() bool {
			return len(recordsFor(deliveryRecords(t, rig.deliveryLog.String(), "listener agent wake reported"), tc.session)) > 0
		})
		// The listener acknowledges the copy once the stream has stored its wake: the stream then
		// delivers it to the durable no more, so nothing decides it again, and the delivery lines
		// and the wake reports read below are all there will be of it.
		ctx := testwait.Context(t)
		testwait.Until(t, "the listener's durable to acknowledge the copy queued for "+tc.session, func() (string, bool) {
			info, err := rig.warm.client.JS().ConsumerInfo(bus.Stream, rig.warm.consumer, natsgo.Context(ctx))
			if err != nil {
				return "consumer info: " + err.Error(), false
			}
			return fmt.Sprintf("ack floor %d, the copy at %d", info.AckFloor.Stream, stored.Sequence), info.AckFloor.Stream >= stored.Sequence
		})
		logs := rig.deliveryLog.String()
		if reports := recordsFor(deliveryRecords(t, logs, "listener agent wake reported"), tc.session); len(reports) != 1 ||
			reports[0].Level != "INFO" || reports[0].EventID != item.EventID || reports[0].Topic != subject {
			t.Fatalf("want one INFO wake line for the queued copy %s on %s, got %#v:\n%s", item.EventID, subject, reports, logs)
		}
		requireEventLines(t, "the listener's delivery log", logs, item.EventID, aloneEventLines...)
		// One report is the count however late the stream acknowledges it: the delivery's one
		// attempt (storeAgentWake) is bounded on its configuration's still fake (trailingListenersOn)
		// and the bus's wait for the acknowledgement on the client's own still fake
		// (stillRouteListeners), so the two end by no clock, and a late acknowledgement is waited for
		// and stores one report. A bound on the wall clock would end the attempt although the stream
		// stored the report, send the copy back, and store a second report at its next delivery.
		wakes := rig.agentWakesStored(t, tc.session)
		if len(wakes) != 1 {
			t.Fatalf("%d agent wake reports for %s, want one:\n%s", len(wakes), tc.session, logs)
		}
		if waited := wakes[0].Time.Sub(stored.Time); waited < dispatchRigAgentWait {
			t.Errorf("the wake of %s was stored %s after the copy was, want at least the agent wait of %s: the copy waits once first",
				tc.session, waited, dispatchRigAgentWait)
		}

		returned := rig.registerSession(t, tc.session, "Released planner")
		var handed contracts.Envelope
		if frame := returned.awaitFrame(t); json.Unmarshal([]byte(frame), &handed) != nil || handed.EventID != item.EventID {
			t.Fatalf("the session %s that came back was handed %q, want the queued copy %s", tc.session, frame, item.EventID)
		}
	}
}
