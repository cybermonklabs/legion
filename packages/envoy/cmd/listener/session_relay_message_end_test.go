package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// refusedMessageEndRecord is the message of the one structured record each refused message's end,
// and each undeliverable mark of a message with no refusal, writes today (reportDelivery).
const refusedMessageEndRecord = "refused_message_end"

// dispatchDeliveryData is a stored Dispatch envelope whose payload is the targeted frame Dispatch
// sends one session: a message's (message.created, a message delivery line) or a comment
// mention's (comment.created, a comment delivery line naming the comment), at attempt. The frame
// holds the fields the frame contract requires (contracts.DispatchPayloadIsEvent), which the row
// checks before it uses it.
func dispatchDeliveryData(t *testing.T, sessionID, resource, id string, attempt int) []byte {
	t.Helper()
	author := map[string]any{"kind": "user", "id": "alice"}
	var event, delivery map[string]any
	switch resource {
	case "message":
		event = map[string]any{"issue_key": "CORE-1", "type": "message.created", "actor": author, "payload": map[string]any{
			"id": id, "body": "are you there?", "target": sessionID, "in_reply_to": nil, "author": author,
			"issue_key": "CORE-1", "deliveries": []any{}, "created_at": "2026-12-17T00:00:00Z",
		}}
		delivery = map[string]any{"attempt": attempt, "mode": "steer"}
	case "comment":
		event = map[string]any{"issue_key": "CORE-1", "type": "comment.created", "actor": author, "payload": map[string]any{
			"id": id, "artifact_id": nil, "artifact_name": "spec", "body": "@" + sessionID + " look", "reply_to": nil,
			"ask_id": nil, "author": author, "created_at": "2026-12-17T00:00:00Z", "mentions": []any{}, "deliveries": []any{},
			"issue_key": "CORE-1",
		}}
		delivery = map[string]any{"attempt": attempt, "mode": "aside", "comment_id": id, "target": sessionID}
	default:
		t.Fatalf("no Dispatch delivery of resource %q", resource)
	}
	payload, err := json.Marshal(map[string]any{"event": event, "delivery": delivery})
	if err != nil {
		t.Fatalf("encode the frame: %v", err)
	}
	if !contracts.DispatchPayloadIsEvent(payload) {
		t.Fatalf("control: the frame contract does not read %s as a targeted Dispatch frame", payload)
	}
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "dispatch-delivery-"+id)
	item.Source = "dispatch"
	item.Payload = string(payload)
	return marshalListenerEnvelope(t, item)
}

// heldUnitFrameOf is heldUnitFrame for a frame that carries data, the stored message's bytes.
func heldUnitFrameOf(m *sessionRelays, run *relayRun, token, streamID string, seq, delivered uint64, data []byte) *countingAcker {
	acker := heldUnitFrame(m, run, token, streamID, seq, delivered)
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	m.frames[token].data = data
	return acker
}

// awaitUndeliverableAcked waits for acker's ack, which markUndeliverable makes off the reply
// callback, and for every undeliverable message m marked to be done.
func awaitUndeliverableAcked(t *testing.T, m *sessionRelays, acker *countingAcker) {
	t.Helper()
	testwait.Until(t, "the undeliverable message to be acked", func() (int32, bool) {
		return acker.acks.Load(), acker.acks.Load() > 0
	})
	if !m.undeliverables.wait(testwait.Context(t)) || !m.lines.wait(testwait.Context(t)) {
		t.Fatal("the relay is still ending a message off its reply callback")
	}
}

// requireRefusalTimes fails the test unless record carries first_refusal_at and last_refusal_at,
// wall-clock milliseconds within [from, to], the first no later than the last.
func requireRefusalTimes(t *testing.T, record map[string]any, from, to int64) {
	t.Helper()
	first, firstOK := record["first_refusal_at"].(float64)
	last, lastOK := record["last_refusal_at"].(float64)
	if !firstOK || !lastOK || int64(first) < from || int64(last) > to || first > last {
		t.Fatalf("the record carries first_refusal_at %v and last_refusal_at %v, want wall-clock milliseconds within [%d, %d], the first no later than the last:\n%v",
			record["first_refusal_at"], record["last_refusal_at"], from, to, record)
	}
}

// A refused message's end, and the undeliverable mark of a message no session refused, each emit
// one refused_message_end event, which the relay's one emitter writes today as a structured
// record: the session, the stored message, the Dispatch delivery it is (absent for any other
// message), the refusal classes in the measurement's order, the wall-clock times of the first and
// last refusal (absent when none was heard), and the end, as the per-message line names it. A
// message that ends both ways, refused and then given up on, emits one event.
func TestRefusedMessageEndEvent(t *testing.T) {
	t.Parallel()
	t.Run("a message refused twice and then taken", func(t *testing.T) {
		t.Parallel()
		m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
		const sessionID = "ses_message_end_taken"
		const messageID = "0b7c4c1e-6a4e-4f0e-9d0e-6a1b2c3d4e5f"
		run := &relayRun{sessionID: sessionID, startID: 1}
		data := dispatchDeliveryData(t, sessionID, "message", messageID, 2)
		from := time.Now().UnixMilli()
		heldUnitFrameOf(m, run, "TOKENOFTHEFIRSTREFUSAL000007", "stream-1", 7, 1, data)
		replyUnit(m, sessionID, "TOKENOFTHEFIRSTREFUSAL000007", "refused:busy")
		replyUnit(m, sessionID, "TOKENOFTHEFIRSTREFUSAL000007", relayReplyNak)
		heldUnitFrameOf(m, run, "TOKENOFTHESECONDREFUSAL00007", "stream-1", 7, 2, data)
		replyUnit(m, sessionID, "TOKENOFTHESECONDREFUSAL00007", "refused:switch")
		replyUnit(m, sessionID, "TOKENOFTHESECONDREFUSAL00007", relayReplyNak)
		heldUnitFrameOf(m, run, "TOKENOFTHETAKENFRAME00000007", "stream-1", 7, 3, data)
		replyUnit(m, sessionID, "TOKENOFTHETAKENFRAME00000007", relayReplyDone)
		if !m.lines.wait(testwait.Context(t)) {
			t.Fatal("the relay is still writing its lines off the reply callback")
		}
		to := time.Now().UnixMilli()

		records := linesIn(logs.String(), refusedMessageEndRecord, nil)
		if len(records) != 1 {
			t.Fatalf("%d refused_message_end records, want 1:\n%v", len(records), records)
		}
		requireRecord(t, records[0], map[string]any{"session_id": sessionID, "stream_id": "stream-1", "stream_seq": float64(7), "classes": "busy+switch", "end": "done"})
		requireRefusalTimes(t, records[0], from, to)
		if got, want := records[0]["dispatch_delivery"], map[string]any{"resource": "message", "id": messageID, "attempt": float64(2)}; !jsonEqualValues(got, want) {
			t.Fatalf("the record's dispatch_delivery is %#v, want %#v", got, want)
		}
	})
	t.Run("a message refused past the bound", func(t *testing.T) {
		t.Parallel()
		m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
		const sessionID = "ses_message_end_undeliverable"
		run := &relayRun{sessionID: sessionID, startID: 1}
		from := time.Now().UnixMilli()
		acker := heldUnitFrame(m, run, "TOKENOFTHEBOUNDPASSED0000008", "stream-1", 8, 1)
		replyUnit(m, sessionID, "TOKENOFTHEBOUNDPASSED0000008", "refused:busy")
		replyUnit(m, sessionID, "TOKENOFTHEBOUNDPASSED0000008", "undeliverable")
		replyUnit(m, sessionID, "TOKENOFTHEBOUNDPASSED0000008", relayReplyDone)
		awaitUndeliverableAcked(t, m, acker)
		to := time.Now().UnixMilli()

		records := linesIn(logs.String(), refusedMessageEndRecord, nil)
		if len(records) != 1 {
			t.Fatalf("%d refused_message_end records, want 1: the undeliverable mark of a refused message is that message's end:\n%v", len(records), records)
		}
		requireRecord(t, records[0], map[string]any{"session_id": sessionID, "stream_id": "stream-1", "stream_seq": float64(8), "classes": "busy", "end": "undeliverable"})
		requireRefusalTimes(t, records[0], from, to)
		if delivery, named := records[0]["dispatch_delivery"]; named {
			t.Fatalf("the record of a message that is no Dispatch delivery names dispatch_delivery %v", delivery)
		}
	})
	t.Run("a late message no session refused, marked undeliverable", func(t *testing.T) {
		t.Parallel()
		m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
		const sessionID = "ses_message_end_late"
		run := &relayRun{sessionID: sessionID, startID: 1}
		acker := heldUnitFrame(m, run, "TOKENOFTHELATEMESSAGE0000009", "stream-1", 9, 1)
		replyUnit(m, sessionID, "TOKENOFTHELATEMESSAGE0000009", "undeliverable")
		replyUnit(m, sessionID, "TOKENOFTHELATEMESSAGE0000009", relayReplyDone)
		awaitUndeliverableAcked(t, m, acker)

		records := linesIn(logs.String(), refusedMessageEndRecord, nil)
		if len(records) != 1 {
			t.Fatalf("%d refused_message_end records, want 1:\n%v", len(records), records)
		}
		requireRecord(t, records[0], map[string]any{"session_id": sessionID, "stream_id": "stream-1", "stream_seq": float64(9), "classes": "", "end": "undeliverable"})
		for _, absent := range []string{"first_refusal_at", "last_refusal_at", "dispatch_delivery"} {
			if value, named := records[0][absent]; named {
				t.Fatalf("the record of a message no session refused names %s %v", absent, value)
			}
		}
	})
	t.Run("a Dispatch comment delivery names its item and attempt", func(t *testing.T) {
		t.Parallel()
		m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
		const sessionID = "ses_message_end_comment"
		const commentID = "5d2f9a8e-1c3b-4e7a-8f6d-2a9b0c1d2e3f"
		run := &relayRun{sessionID: sessionID, startID: 1}
		data := dispatchDeliveryData(t, sessionID, "comment", commentID, 3)
		heldUnitFrameOf(m, run, "TOKENOFTHECOMMENTREFUSED0010", "stream-1", 10, 1, data)
		replyUnit(m, sessionID, "TOKENOFTHECOMMENTREFUSED0010", "refused:startup_deferral")
		replyUnit(m, sessionID, "TOKENOFTHECOMMENTREFUSED0010", relayReplyDone)
		if !m.lines.wait(testwait.Context(t)) {
			t.Fatal("the relay is still writing its lines off the reply callback")
		}

		records := linesIn(logs.String(), refusedMessageEndRecord, nil)
		if len(records) != 1 {
			t.Fatalf("%d refused_message_end records, want 1:\n%v", len(records), records)
		}
		requireRecord(t, records[0], map[string]any{"classes": "startup_deferral", "end": "done"})
		if got, want := records[0]["dispatch_delivery"], map[string]any{"resource": "comment", "id": commentID, "attempt": float64(3)}; !jsonEqualValues(got, want) {
			t.Fatalf("the record's dispatch_delivery is %#v, want %#v", got, want)
		}
	})
	t.Run("a run with no refusal and no undeliverable emits none", func(t *testing.T) {
		t.Parallel()
		m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
		const sessionID = "ses_message_end_none"
		run := &relayRun{sessionID: sessionID, startID: 1}
		data := dispatchDeliveryData(t, sessionID, "message", "9e8d7c6b-5a4f-4e3d-8c2b-1a0f9e8d7c6b", 1)
		heldUnitFrameOf(m, run, "TOKENOFTHETAKENDISPATCH00011", "stream-1", 11, 1, data)
		heldUnitFrame(m, run, "TOKENOFTHETAKENPLAIN00000012", "stream-1", 12, 1)
		for _, token := range []string{"TOKENOFTHETAKENDISPATCH00011", "TOKENOFTHETAKENPLAIN00000012"} {
			replyUnit(m, sessionID, token, relayReplyReceived)
			replyUnit(m, sessionID, token, relayReplyProgress)
			replyUnit(m, sessionID, token, relayReplyDone)
		}
		if !m.lines.wait(testwait.Context(t)) || !m.undeliverables.wait(testwait.Context(t)) {
			t.Fatal("the relay is still writing its lines off the reply callback")
		}
		if records := linesIn(logs.String(), refusedMessageEndRecord, nil); len(records) != 0 {
			t.Fatalf("a run with no refusal and no undeliverable wrote %d refused_message_end records, want none:\n%v", len(records), records)
		}
	})
}

// jsonEqualValues reports whether got, a value a JSON record decoded, equals want.
func jsonEqualValues(got any, want map[string]any) bool {
	object, ok := got.(map[string]any)
	if !ok || len(object) != len(want) {
		return false
	}
	for key, value := range want {
		if object[key] != value {
			return false
		}
	}
	return true
}
