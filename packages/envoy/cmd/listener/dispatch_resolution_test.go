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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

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
// name in internal/dispatch/api has Dispatch read that answer, so Dispatch is held to the wire
// this listener writes. -update writes it (testdata/README.md).
const stalledReadAnswers = "testdata/stalled-session-read-answer.json"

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

func TestDispatchQueuesATargetedMessageForASessionNoStoreHolds(t *testing.T) {
	t.Parallel()
	rig := newListenerRig(t, nil)
	queued := loadDispatchFrames(t).QueuedMessage

	for _, tc := range []struct {
		session string
		row     bool
	}{
		{session: "ses_unknown", row: false},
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

func TestSharedListenerProjectsAnUnprovenLegacyReply(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, subject), http.StatusOK, "one-project subscription")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, subject), http.StatusOK, "subscription with both projects")
	const commentBody = "This reply stays visible."
	const oldQuote = "triage"
	if _, err := rig.harness.client.JS().Publish(subject, dispatchFrame(t, "a reply on ALPHA-1 quoting PRIV-2's move, naming no source project")); err != nil {
		t.Fatal(err)
	}
	check := func(frame relayedFrame, authorized bool) {
		t.Helper()
		var read struct {
			Payload struct {
				Body       string `json:"body"`
				ReplyBlock *struct {
					Text  string  `json:"text"`
					Quote *string `json:"quote"`
				} `json:"reply_block"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(frame.item.Payload), &read); err != nil {
			t.Fatal(err)
		}
		got := read.Payload
		if got.Body != commentBody || got.ReplyBlock == nil ||
			strings.Contains(got.ReplyBlock.Text, "PRIV-2") != authorized ||
			(got.ReplyBlock.Quote != nil && *got.ReplyBlock.Quote == oldQuote) != authorized {
			t.Errorf("both-projects reader %t: %s", authorized, frame.item.Payload)
		}
	}
	check(testwait.Receive(t, "legacy quote for the authorized session", allowed.frames), true)
	check(testwait.Receive(t, "legacy frame for the one-project session", limited.frames), false)
}
