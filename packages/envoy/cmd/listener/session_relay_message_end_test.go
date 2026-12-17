package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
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
	awaitRelayWrites(t, m)
}

// awaitRelayWrites waits for every line, undeliverable mark and refusal-ledger write m started off
// its reply callback.
func awaitRelayWrites(t *testing.T, m *sessionRelays) {
	t.Helper()
	if !m.undeliverables.wait(testwait.Context(t)) || !m.refusalWrites.wait(testwait.Context(t)) || !m.lines.wait(testwait.Context(t)) {
		t.Fatal("the relay is still writing off its reply callback")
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

// A stored message emits one refused_message_end event, however many of its copies end: two live
// copies of one message, the first refused and both answered undeliverable, emit one event, which
// carries the refusal's class. The control is two messages, one answered so on each, which emit
// two.
func TestRefusedMessageEndEventIsOneForTwoLiveCopies(t *testing.T) {
	t.Parallel()
	for _, sameMessage := range []bool{false, true} {
		name := "two messages"
		if sameMessage {
			name = "two live copies of one message"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
			const sessionID = "ses_message_end_copies"
			run := &relayRun{sessionID: sessionID, startID: 1}
			seq := uint64(8)
			if sameMessage {
				seq = 7
			}
			first := heldUnitFrame(m, run, "TOKENOFTHEFIRSTCOPY000000007", "stream-1", 7, 1)
			second := heldUnitFrame(m, run, "TOKENOFTHESECONDCOPY00000007", "stream-1", seq, 2)
			replyUnit(m, sessionID, "TOKENOFTHEFIRSTCOPY000000007", "refused:busy")
			replyUnit(m, sessionID, "TOKENOFTHEFIRSTCOPY000000007", relayReplyUndeliverable)
			replyUnit(m, sessionID, "TOKENOFTHESECONDCOPY00000007", relayReplyUndeliverable)
			awaitUndeliverableAcked(t, m, first)
			awaitUndeliverableAcked(t, m, second)

			records := linesIn(logs.String(), refusedMessageEndRecord, nil)
			want := 2
			if sameMessage {
				want = 1
			}
			if len(records) != want {
				t.Fatalf("%d refused_message_end records, want %d:\n%v", len(records), want, records)
			}
			refused := linesIn(logs.String(), refusedMessageEndRecord, map[string]any{"stream_seq": float64(7)})
			if len(refused) != 1 || refused[0]["classes"] != "busy" {
				t.Fatalf("the records of the message at 7 are %v, want one with class busy", refused)
			}
		})
	}
}

// A message whose first undeliverable mark is left, its run ended before the dead letter was
// stored, and whose next copy's mark stores it, emits one refused_message_end event, at the stored
// mark, carrying the class the first copy's refusal named: the refusal's entry stays until the
// mark's final result, and a left one ends nothing.
func TestRefusedMessageEndEventIsOneForALeftThenStoredMark(t *testing.T) {
	t.Parallel()
	m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	m.term = endlessTerm()
	const sessionID = "ses_message_end_left"
	firstCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := &relayRun{sessionID: sessionID, startID: 1, ctx: firstCtx}
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "message-end-left")
	item.SourceSession = "ses_message_end_left_from"
	data := marshalListenerEnvelope(t, item)
	m.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
		cancel()
		return context.Canceled
	}
	firstAcker := heldUnitFrameOf(m, first, "TOKENOFTHELEFTCOPY0000000007", "stream-1", 7, 1, data)
	m.frames["TOKENOFTHELEFTCOPY0000000007"].subject = item.Topic
	replyUnit(m, sessionID, "TOKENOFTHELEFTCOPY0000000007", "refused:busy")
	replyUnit(m, sessionID, "TOKENOFTHELEFTCOPY0000000007", relayReplyUndeliverable)
	if !m.undeliverables.wait(testwait.Context(t)) || !m.lines.wait(testwait.Context(t)) {
		t.Fatal("the first mark did not end")
	}
	if firstAcker.acks.Load() != 0 {
		t.Fatal("the first mark acked the message with no dead letter stored")
	}
	if records := linesIn(logs.String(), refusedMessageEndRecord, nil); len(records) != 0 {
		t.Fatalf("a left mark emitted %v, want nothing", records)
	}

	next := &relayRun{sessionID: sessionID, startID: 2, ctx: context.Background()}
	m.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error { return nil }
	nextAcker := heldUnitFrameOf(m, next, "TOKENOFTHESTOREDCOPY00000007", "stream-1", 7, 2, data)
	m.frames["TOKENOFTHESTOREDCOPY00000007"].subject = item.Topic
	replyUnit(m, sessionID, "TOKENOFTHESTOREDCOPY00000007", relayReplyUndeliverable)
	awaitUndeliverableAcked(t, m, nextAcker)

	records := linesIn(logs.String(), refusedMessageEndRecord, nil)
	if len(records) != 1 {
		t.Fatalf("%d refused_message_end records, want 1:\n%v", len(records), records)
	}
	requireRecord(t, records[0], map[string]any{"stream_seq": float64(7), "classes": "busy", "end": "undeliverable"})
	if _, timed := records[0]["first_refusal_at"]; !timed {
		t.Fatalf("the record names no first_refusal_at: the first copy's refusal was lost:\n%v", records[0])
	}
	if ended := linesIn(logs.String(), refusedFrameEndLine, nil); len(ended) != 1 || ended[0]["end"] != "undeliverable" {
		t.Fatalf("the refused-frame lines are %v, want one ended undeliverable at the stored mark", ended)
	}
}

// A Dispatch delivery's attempt is read as the frame contract reads an integer
// (contracts.DispatchPayloadIsEvent): 2, 2.0 and 2e0 are each attempt 2.
func TestRefusedMessageEndEventReadsTheAttemptAsTheContractDoes(t *testing.T) {
	t.Parallel()
	const sessionID, messageID = "ses_message_end_attempt", "0b7c4c1e-6a4e-4f0e-9d0e-6a1b2c3d4e5f"
	var item contracts.Envelope
	if err := json.Unmarshal(dispatchDeliveryData(t, sessionID, "message", messageID, 2), &item); err != nil {
		t.Fatalf("decode the Dispatch delivery: %v", err)
	}
	for _, number := range []string{"2", "2.0", "2e0"} {
		t.Run(number, func(t *testing.T) {
			t.Parallel()
			payload := strings.Replace(item.Payload, `"attempt":2`, `"attempt":`+number, 1)
			if !contracts.DispatchPayloadIsEvent([]byte(payload)) {
				t.Fatalf("control: the frame contract refuses the frame with attempt %s", number)
			}
			if got := dispatchDeliveryOfPayload("dispatch", payload); got != (relayDispatchDelivery{resource: "message", id: messageID, attempt: 2}) {
				t.Fatalf("the frame with attempt %s reads as %+v, want message %s at attempt 2", number, got, messageID)
			}
		})
	}
}

// The undeliverable mark of a refused message whose dead letter is still being stored when the
// session leaves the relay is that message's end: the leave writes the message's line with its
// loss reason and emits no event, and the mark, once stored, emits the message's one event, end
// undeliverable, with the class the machine's ledger holds. The control is the same with no leave,
// whose mark ends the message's line too.
func TestRefusedMessageEndEventIsOneWhenTheSessionLeavesDuringItsMark(t *testing.T) {
	t.Parallel()
	for _, leaves := range []bool{false, true} {
		name := "the session stays"
		if leaves {
			name = "the session leaves while the dead letter is stored"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
			m.term = endlessTerm()
			const sessionID, token = "ses_message_end_leave", "TOKENOFTHEMARKINFLIGHT000007"
			run := &relayRun{sessionID: sessionID, startID: 1, ctx: context.Background()}
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "message-end-leave")
			item.SourceSession = "ses_message_end_leave_from"
			entered, release := make(chan struct{}), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(release) })
			t.Cleanup(letGo)
			m.cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
				close(entered)
				<-release
				return nil
			}
			acker := heldUnitFrameOf(m, run, token, "stream-1", 7, 1, marshalListenerEnvelope(t, item))
			m.frames[token].subject = item.Topic
			replyUnit(m, sessionID, token, "refused:busy")
			replyUnit(m, sessionID, token, relayReplyUndeliverable)
			testwait.Receive(t, "the dead letter's publish to start", entered)
			if !m.refusalWrites.wait(testwait.Context(t)) {
				t.Fatal("the refusal was not written to the ledger")
			}
			wantEnd := relayReplyUndeliverable
			if leaves {
				gone, cancel := context.WithCancelCause(context.Background())
				cancel(relayCancelNotOurs)
				m.settleRefusals(gone, run, false, relayCancelUnknown)
				wantEnd = relayCancelNotOurs.String()
			}
			letGo()
			awaitUndeliverableAcked(t, m, acker)

			records := linesIn(logs.String(), refusedMessageEndRecord, nil)
			if len(records) != 1 {
				t.Fatalf("%d refused_message_end records, want 1:\n%v", len(records), records)
			}
			requireRecord(t, records[0], map[string]any{"stream_seq": float64(7), "classes": "busy", "end": "undeliverable"})
			if _, timed := records[0]["first_refusal_at"]; !timed {
				t.Fatalf("the record names no first_refusal_at:\n%v", records[0])
			}
			if ended := linesIn(logs.String(), refusedFrameEndLine, nil); len(ended) != 1 || ended[0]["end"] != wantEnd {
				t.Fatalf("the refused-frame lines are %v, want one ended %s", ended, wantEnd)
			}
		})
	}
}

// A session leaving the relay is no end of its refused messages: the leave writes each one's line
// with its loss reason and emits no refused_message_end event, and the pod that relays the session
// next ends the message with the history the pod before it wrote to the machine's ledger. Here a
// second relay set shares the first's ledger, as two pods of one machine share the listener state
// bucket, and ends the message on a done of the copy the server delivered to it again.
func TestRefusedMessageEndEventIsNoneAtAHandOver(t *testing.T) {
	t.Parallel()
	old, oldLogs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	next, nextLogs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	next.cfg.refusals = old.cfg.refusals
	const sessionID = "ses_message_end_hand_over"
	from := time.Now().UnixMilli()
	oldRun := &relayRun{sessionID: sessionID, startID: 1}
	heldUnitFrame(old, oldRun, "TOKENOFTHEOLDPODSFRAME000007", "stream-1", 7, 1)
	replyUnit(old, sessionID, "TOKENOFTHEOLDPODSFRAME000007", "refused:busy")
	awaitRelayWrites(t, old)
	gone, cancel := context.WithCancelCause(context.Background())
	cancel(relayCancelTermEnded)
	old.settleRefusals(gone, oldRun, false, relayCancelUnknown)
	awaitRelayWrites(t, old)
	handedOver := time.Now().UnixMilli()

	nextRun := &relayRun{sessionID: sessionID, startID: 1}
	heldUnitFrame(next, nextRun, "TOKENOFTHENEXTPODSFRAME00007", "stream-1", 7, 2)
	replyUnit(next, sessionID, "TOKENOFTHENEXTPODSFRAME00007", relayReplyDone)
	awaitRelayWrites(t, next)

	if records := linesIn(oldLogs.String(), refusedMessageEndRecord, nil); len(records) != 0 {
		t.Fatalf("the pod the session left emitted %v at its leave, want nothing", records)
	}
	if ended := linesIn(oldLogs.String(), refusedFrameEndLine, nil); len(ended) != 1 || ended[0]["end"] != "term_ended" {
		t.Fatalf("the pod the session left wrote the refused-frame lines %v, want one ended term_ended", ended)
	}
	records := linesIn(nextLogs.String(), refusedMessageEndRecord, nil)
	if len(records) != 1 {
		t.Fatalf("the next pod emitted %d refused_message_end records, want 1:\n%v", len(records), records)
	}
	requireRecord(t, records[0], map[string]any{"stream_seq": float64(7), "classes": "busy", "end": "done"})
	requireRefusalTimes(t, records[0], from, handedOver)
}

// A message whose entry a refusal past the cap dropped is ended from the machine's ledger: its
// refusal was written there as the relay heard it, and the done of the frame that heard it, though
// on its first delivery, as a client that gives a refused frame to its host again sends it, reads
// the record and emits the message's one event with its history. The eviction itself emits
// nothing.
func TestRefusedMessageEndEventReadsTheLedgerForAnEvictedMessage(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	m, logs := newUnitRelays(fake)
	const sessionID, token = "ses_message_end_evicted", "TOKENOFTHEEVICTEDMESSAGE0007"
	run := &relayRun{sessionID: sessionID, startID: 1}
	from := time.Now().UnixMilli()
	heldUnitFrame(m, run, token, "stream-1", 7, 1)
	replyUnit(m, sessionID, token, "refused:busy")
	awaitRelayWrites(t, m)
	refused := time.Now().UnixMilli()
	fake.Advance(time.Second)
	for i := range relayRefusalsMax {
		filler := fmt.Sprintf("TOKENOFAFILLER%014d", i)
		heldUnitFrame(m, run, filler, "stream-1", uint64(100+i), 1)
		replyUnit(m, sessionID, filler, "refused:switch")
	}
	awaitRelayWrites(t, m)
	if evicted := linesIn(logs.String(), refusedFrameEndLine, map[string]any{"stream_seq": float64(7)}); len(evicted) != 1 || evicted[0]["end"] != relayRefusalEndEvicted {
		t.Fatalf("the refused-frame lines of the message at 7 are %v, want one ended %s", evicted, relayRefusalEndEvicted)
	}
	if records := linesIn(logs.String(), refusedMessageEndRecord, nil); len(records) != 0 {
		t.Fatalf("the eviction emitted %v, want nothing", records)
	}

	replyUnit(m, sessionID, token, relayReplyDone)
	awaitRelayWrites(t, m)
	records := linesIn(logs.String(), refusedMessageEndRecord, nil)
	if len(records) != 1 {
		t.Fatalf("%d refused_message_end records, want the evicted message's one:\n%v", len(records), records)
	}
	requireRecord(t, records[0], map[string]any{"stream_seq": float64(7), "classes": "busy", "end": "done"})
	requireRefusalTimes(t, records[0], from, refused)
}

// failingRefusals is a refusal ledger that can be neither read nor written.
type failingRefusals struct{}

func (failingRefusals) Change(dedupe.RefusalKey, dedupe.RefusalChange) (dedupe.RefusalRecord, bool, error) {
	return dedupe.RefusalRecord{}, false, errors.New("the row's ledger is down")
}

// A relay whose refusal ledger fails emits a refused message's end from what it heard itself, the
// one case two pods can each emit a message's end: it logs the ledger unavailable at WARN and
// counts the emit on envoy_relay_refusal_events_unshared_total. A done whose message it holds no
// entry of has nothing of its own to emit, and emits and counts nothing.
func TestRefusedMessageEndEventFromLocalDataWhenTheLedgerFails(t *testing.T) {
	t.Parallel()
	m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	m.cfg.refusals = failingRefusals{}
	met := metrics.New()
	m.cfg.relayRefusalEventsUnshared = met.NewCounter("test_relay_refusal_events_unshared", "test")
	const sessionID = "ses_message_end_unshared"
	run := &relayRun{sessionID: sessionID, startID: 1}
	heldUnitFrame(m, run, "TOKENOFTHEUNSHAREDEND0000007", "stream-1", 7, 1)
	replyUnit(m, sessionID, "TOKENOFTHEUNSHAREDEND0000007", "refused:busy")
	replyUnit(m, sessionID, "TOKENOFTHEUNSHAREDEND0000007", relayReplyDone)
	heldUnitFrame(m, run, "TOKENOFTHEUNHELDREDELIVERY08", "stream-1", 8, 2)
	replyUnit(m, sessionID, "TOKENOFTHEUNHELDREDELIVERY08", relayReplyDone)
	awaitRelayWrites(t, m)

	records := linesIn(logs.String(), refusedMessageEndRecord, nil)
	if len(records) != 1 {
		t.Fatalf("%d refused_message_end records, want the one of the message the relay heard refused:\n%v", len(records), records)
	}
	requireRecord(t, records[0], map[string]any{"stream_seq": float64(7), "classes": "busy", "end": "done"})
	if _, timed := records[0]["first_refusal_at"]; !timed {
		t.Fatalf("the record names no first_refusal_at:\n%v", records[0])
	}
	if got := counterValue(t, string(met.Text("test_relay_refusal_events_unshared")), "test_relay_refusal_events_unshared"); got != 1 {
		t.Fatalf("envoy_relay_refusal_events_unshared_total counts %d, want 1", got)
	}
	warned := linesIn(logs.String(), ledgerUnavailableLine, map[string]any{"operation": "refused_message_end", "stream_seq": float64(7)})
	if len(warned) != 1 || warned[0]["level"] != "WARN" {
		t.Fatalf("the relay logged %v for the message it emitted, want one WARN", warned)
	}
}

// racingRefusalBucket is the listener state bucket whose reads, once armed, each wait until two
// have been made, so the next two changes of one key both read it before either writes.
type racingRefusalBucket struct {
	bus.KeyValue
	mu    sync.Mutex
	armed bool
	reads int
	both  chan struct{}
}

func (b *racingRefusalBucket) arm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed, b.reads, b.both = true, 0, make(chan struct{})
}

func (b *racingRefusalBucket) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := b.KeyValue.Get(key)
	b.mu.Lock()
	if !b.armed {
		b.mu.Unlock()
		return entry, err
	}
	b.reads++
	reads, both := b.reads, b.both
	if reads == 2 {
		close(both)
		b.armed = false
	}
	b.mu.Unlock()
	<-both
	return entry, err
}

// Two pods that end one message at once emit its one event: each holds an entry of the message,
// each hears a done on its own copy, and both read the machine's record before either writes it.
// The write of the one that loses finds the record changed, reads it again, finds it emitted, and
// emits nothing. The stream holds the one event, on the session's subject of the refused-message
// end lane under the message's id.
func TestRefusedMessageEndEventIsOneWhenTwoPodsEndAMessageAtOnce(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	client, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect to the stream: %v", err)
	}
	t.Cleanup(client.Close)
	kv, err := openRefusals(t.Context(), conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the refusals bucket: %v", err)
	}
	bucket := &racingRefusalBucket{KeyValue: kv}
	shared := dedupe.NewKVRefusals(bucket, bus.ListenerDurable("test-machine"))
	const sessionID = "ses_message_end_race"
	pods := make([]*sessionRelays, 2)
	logs := make([]*logtest.Buffer, 2)
	tokens := []string{"TOKENOFPODASCOPYOFMESSAGE007", "TOKENOFPODBSCOPYOFMESSAGE007"}
	for i := range pods {
		pods[i], logs[i] = newUnitRelays(clocktest.New(time.Unix(0, 0)))
		pods[i].cfg.refusals = shared
		pods[i].cfg.publishRefusedMessageEnd = client.PublishStoredAs
		heldUnitFrame(pods[i], &relayRun{sessionID: sessionID, startID: 1}, tokens[i], "stream-1", 7, uint64(i+1))
		replyUnit(pods[i], sessionID, tokens[i], "refused:busy")
		awaitRelayWrites(t, pods[i])
	}
	bucket.arm()
	var wg sync.WaitGroup
	for i := range pods {
		wg.Go(func() { replyUnit(pods[i], sessionID, tokens[i], relayReplyDone) })
	}
	wg.Wait()
	var records []map[string]any
	for i := range pods {
		awaitRelayWrites(t, pods[i])
		records = append(records, linesIn(logs[i].String(), refusedMessageEndRecord, nil)...)
	}
	// The stream first: its message id keeps one event of a message, so it holds one even where
	// two pods emit, and the log records below show whether the ledger kept them to one.
	stored, err := readStored(testwait.Context(t), client, bus.RefusedMessageEndSubjectPrefix+">")
	if err != nil {
		t.Fatalf("read the refused-message end lane: %v", err)
	}
	if len(stored) != 1 || stored[0].Subject != bus.RefusedMessageEndSubject(dedupe.SessionToken(sessionID)) || stored[0].MsgID != refusedMessageEndMsgID(sessionID, "stream-1", 7) {
		t.Fatalf("the lane holds %d events %+v, want the one event on %s under %q", len(stored), stored, bus.RefusedMessageEndSubject(dedupe.SessionToken(sessionID)), refusedMessageEndMsgID(sessionID, "stream-1", 7))
	}
	if len(records) != 1 {
		t.Fatalf("the two pods emitted %d refused_message_end records, want 1:\n%v", len(records), records)
	}
	requireRecord(t, records[0], map[string]any{"stream_seq": float64(7), "classes": "busy", "end": "done"})
}

// heldFirstRefusals is a refusal ledger whose first change waits for release, and which counts the
// changes that wrote a record.
type heldFirstRefusals struct {
	dedupe.Refusals
	release chan struct{}
	entered chan struct{}
	calls   atomic.Int32
	writes  atomic.Int32
}

func newHeldFirstRefusals() *heldFirstRefusals {
	return &heldFirstRefusals{Refusals: dedupe.NewMemoryRefusals(refusalsMaxAge, time.Now), release: make(chan struct{}), entered: make(chan struct{})}
}

func (l *heldFirstRefusals) Change(key dedupe.RefusalKey, change dedupe.RefusalChange) (dedupe.RefusalRecord, bool, error) {
	if l.calls.Add(1) == 1 {
		close(l.entered)
		<-l.release
	}
	record, written, err := l.Refusals.Change(key, change)
	if written {
		l.writes.Add(1)
	}
	return record, written, err
}

// A client stuck in a reply loop costs the refusal ledger a bounded number of writes: the relay
// keeps at most one write of a message's refusals in flight, and the refusals that arrive meanwhile
// only update what the next write carries. A thousand refused:<class> replies on one frame, while
// the first write is held, make two writes, and the record holds every class and the latest time.
func TestRefusalLedgerWritesOfOneMessageAreCoalesced(t *testing.T) {
	t.Parallel()
	m, _ := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	ledger := newHeldFirstRefusals()
	m.cfg.refusals = ledger
	const sessionID, token = "ses_refusal_loop", "TOKENOFTHEREFUSALLOOP0000007"
	heldUnitFrame(m, &relayRun{sessionID: sessionID, startID: 1}, token, "stream-1", 7, 1)
	replyUnit(m, sessionID, token, "refused:busy")
	testwait.Receive(t, "the first ledger write to start", ledger.entered)
	for i := range 999 {
		replyUnit(m, sessionID, token, relayRefusedClassPrefix+relayRefusalClasses[(i+1)%len(relayRefusalClasses)])
	}
	lastSent := time.Now().UnixMilli()
	close(ledger.release)
	awaitRelayWrites(t, m)

	if writes := ledger.writes.Load(); writes > 3 {
		t.Fatalf("a thousand refusals of one message made %d ledger writes, want at most 3", writes)
	}
	record, _, err := ledger.Refusals.Change(dedupe.RefusalKey{StreamID: "stream-1", Seq: 7, SessionID: sessionID}, func(current dedupe.RefusalRecord, _ bool) (dedupe.RefusalRecord, bool) {
		return current, false
	})
	if err != nil || !slices.Equal(record.Classes, relayRefusalClasses) || record.LastRefusalAt < lastSent {
		t.Fatalf("the record is %+v (%v), want every class and a last refusal at or after %d", record, err, lastSent)
	}
}

// An end waits for the refusal write of its message in flight: a message whose entry a refusal past
// the cap dropped, ended while its refusal's write is held, emits its event once that write lands,
// with the refusal it carries. An end that did not wait would find no record and emit nothing.
func TestRefusedMessageEndEventWaitsForTheRefusalWriteInFlight(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	m, logs := newUnitRelays(fake)
	ledger := newHeldFirstRefusals()
	m.cfg.refusals = ledger
	const sessionID, token = "ses_end_waits", "TOKENOFTHEWRITEINFLIGHT00007"
	run := &relayRun{sessionID: sessionID, startID: 1}
	heldUnitFrame(m, run, token, "stream-1", 7, 1)
	replyUnit(m, sessionID, token, "refused:busy")
	testwait.Receive(t, "the refusal's ledger write to start", ledger.entered)
	fake.Advance(time.Second)
	for i := range relayRefusalsMax {
		filler := fmt.Sprintf("TOKENOFAFILLER%014d", i)
		heldUnitFrame(m, run, filler, "stream-1", uint64(100+i), 1)
		replyUnit(m, sessionID, filler, "refused:switch")
	}
	if !m.lines.wait(testwait.Context(t)) {
		t.Fatal("the eviction line was not written")
	}
	replyUnit(m, sessionID, token, relayReplyDone)
	close(ledger.release)
	awaitRelayWrites(t, m)

	records := linesIn(logs.String(), refusedMessageEndRecord, map[string]any{"stream_seq": float64(7)})
	if len(records) != 1 {
		t.Fatalf("%d refused_message_end records of the message at 7, want 1:\n%v", len(records), records)
	}
	requireRecord(t, records[0], map[string]any{"classes": "busy", "end": "done"})
}

// A message refused at a pod's stop and taken by the session's next process long after ends with
// its history, whatever the gap within the stream's duplicate window: the ledger keeps a record
// for refusalsMaxAge. A record 21 minutes and 71 hours old each give one event with the refusal's
// class and time. The control is a ledger aged as the listener state bucket's keys were, 20
// minutes, whose record is gone at 21 minutes and gives no event.
func TestRefusedMessageEndEventAfterALongGap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		age    time.Duration
		gap    time.Duration
		events int
	}{
		{name: "21 minutes", age: refusalsMaxAge, gap: 21 * time.Minute, events: 1},
		{name: "71 hours", age: refusalsMaxAge, gap: 71 * time.Hour, events: 1},
		{name: "21 minutes in a ledger aged 20 minutes", age: listenerStateMaxAge, gap: 21 * time.Minute, events: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Unix(0, 0))
			ledger := dedupe.NewMemoryRefusals(row.age, fake.Now)
			old, _ := newUnitRelays(fake)
			next, nextLogs := newUnitRelays(fake)
			old.cfg.refusals, next.cfg.refusals = ledger, ledger
			const sessionID = "ses_message_end_long_gap"
			oldRun := &relayRun{sessionID: sessionID, startID: 1}
			heldUnitFrame(old, oldRun, "TOKENOFTHEFRAMEATTHESTOP0007", "stream-1", 7, 1)
			replyUnit(old, sessionID, "TOKENOFTHEFRAMEATTHESTOP0007", "refused:shutdown")
			awaitRelayWrites(t, old)
			stopped, cancel := context.WithCancelCause(context.Background())
			cancel(relayCancelListenerStopping)
			old.settleRefusals(stopped, oldRun, false, relayCancelUnknown)
			awaitRelayWrites(t, old)

			fake.Advance(row.gap)
			heldUnitFrame(next, &relayRun{sessionID: sessionID, startID: 1}, "TOKENOFTHEFRAMEFROMTHENEXT07", "stream-1", 7, 2)
			replyUnit(next, sessionID, "TOKENOFTHEFRAMEFROMTHENEXT07", relayReplyDone)
			awaitRelayWrites(t, next)

			records := linesIn(nextLogs.String(), refusedMessageEndRecord, nil)
			if len(records) != row.events {
				t.Fatalf("the next process's pod emitted %d refused_message_end records %s after the refusal, want %d:\n%v", len(records), row.gap, row.events, records)
			}
			if row.events == 1 {
				requireRecord(t, records[0], map[string]any{"stream_seq": float64(7), "classes": "shutdown", "end": "done"})
				if _, timed := records[0]["first_refusal_at"]; !timed {
					t.Fatalf("the record names no first_refusal_at:\n%v", records[0])
				}
			}
		})
	}
}

// refusedMessageEndMsgID is the Nats-Msg-Id of the stored refused_message_end event of the message
// at seq on streamID, relayed to sessionID.
func refusedMessageEndMsgID(sessionID, streamID string, seq uint64) string {
	return "envoy.refused_message_end." + sessionID + "." + streamID + "." + strconv.FormatUint(seq, 10)
}

// publishedEvent is one publish a relay made of a refused_message_end event.
type publishedEvent struct {
	subject string
	item    contracts.Envelope
	msgID   string
}

// recordPublishes has m's publish of each refused_message_end event recorded and answered err.
func recordPublishes(m *sessionRelays, err error) func() []publishedEvent {
	var mu sync.Mutex
	var published []publishedEvent
	m.cfg.publishRefusedMessageEnd = func(_ context.Context, subject string, item contracts.Envelope, msgID string) error {
		mu.Lock()
		defer mu.Unlock()
		published = append(published, publishedEvent{subject: subject, item: item, msgID: msgID})
		return err
	}
	return func() []publishedEvent {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(published)
	}
}

// The one emitter publishes each refused_message_end event as a stored message on the session's
// subject of the refused-message end lane, under a message id the session, the stream and the
// sequence make, as an envelope from Envoy whose payload is the event's fields, the same the log
// record names.
func TestRefusedMessageEndEventIsPublishedAsAStoredMessage(t *testing.T) {
	t.Parallel()
	m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
	published := recordPublishes(m, nil)
	const sessionID, token = "ses_published", "TOKENOFTHEPUBLISHEDEVENT0007"
	const messageID = "0b7c4c1e-6a4e-4f0e-9d0e-6a1b2c3d4e5f"
	heldUnitFrameOf(m, &relayRun{sessionID: sessionID, startID: 1}, token, "stream-1", 7, 1, dispatchDeliveryData(t, sessionID, "message", messageID, 2))
	replyUnit(m, sessionID, token, "refused:busy")
	replyUnit(m, sessionID, token, relayReplyDone)
	awaitRelayWrites(t, m)

	events := published()
	if len(events) != 1 {
		t.Fatalf("the relay published %d refused_message_end events, want 1: %+v", len(events), events)
	}
	event := events[0]
	wantSubject := bus.RefusedMessageEndSubject(dedupe.SessionToken(sessionID))
	if event.subject != wantSubject || event.msgID != refusedMessageEndMsgID(sessionID, "stream-1", 7) {
		t.Fatalf("the event went to %s under %q, want %s under %q", event.subject, event.msgID, wantSubject, refusedMessageEndMsgID(sessionID, "stream-1", 7))
	}
	if event.item.Source != "envoy" || event.item.Topic != wantSubject || event.item.DedupeKey != event.msgID || event.item.EventID != keyedEventID(event.msgID) || event.item.Validate() != nil {
		t.Fatalf("the event's envelope is %+v (%v), want a valid one from envoy on %s keyed %q", event.item, event.item.Validate(), wantSubject, event.msgID)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(event.item.Payload), &payload); err != nil {
		t.Fatalf("decode the event's payload %q: %v", event.item.Payload, err)
	}
	records := linesIn(logs.String(), refusedMessageEndRecord, nil)
	if len(records) != 1 {
		t.Fatalf("%d refused_message_end records, want 1", len(records))
	}
	for _, field := range []string{"session_id", "stream_id", "stream_seq", "dispatch_delivery", "classes", "first_refusal_at", "last_refusal_at", "end"} {
		if !jsonEqualAny(payload[field], records[0][field]) {
			t.Errorf("the payload's %s is %#v, want the log record's %#v", field, payload[field], records[0][field])
		}
	}
	requireRecord(t, payload, map[string]any{"session_id": sessionID, "classes": "busy", "end": "done"})
}

// jsonEqualAny reports whether two values JSON decoded are equal.
func jsonEqualAny(a, b any) bool {
	ra, errA := json.Marshal(a)
	rb, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(ra) == string(rb)
}

// An event whose publish fails keeps its log record, and is counted on
// envoy_relay_refusal_events_unpublished_total with one WARN line, by cause: denied for a publish
// the NATS grant refuses, failed for any other.
func TestARefusedMessageEndEventWhosePublishFailsIsCountedByCause(t *testing.T) {
	t.Parallel()
	for cause, err := range map[string]error{
		"denied": fmt.Errorf("publish: %w", bus.ErrPublishDenied),
		"failed": errors.New("the row's stream is down"),
	} {
		t.Run(cause, func(t *testing.T) {
			t.Parallel()
			m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
			recordPublishes(m, err)
			met := metrics.New()
			m.cfg.relayRefusalEventsUnpublished = met.NewCounter("test_relay_refusal_events_unpublished", "test")
			const sessionID, token = "ses_unpublished", "TOKENOFTHEUNPUBLISHEDEND0007"
			heldUnitFrame(m, &relayRun{sessionID: sessionID, startID: 1}, token, "stream-1", 7, 1)
			replyUnit(m, sessionID, token, "refused:busy")
			replyUnit(m, sessionID, token, relayReplyDone)
			awaitRelayWrites(t, m)

			if records := linesIn(logs.String(), refusedMessageEndRecord, nil); len(records) != 1 {
				t.Fatalf("%d refused_message_end records, want the log record kept", len(records))
			}
			series := `test_relay_refusal_events_unpublished{cause="` + cause + `"}`
			if got := counterValue(t, string(met.Text("test_relay_refusal_events_unpublished")), series); got != 1 {
				t.Fatalf("%s counts %d, want 1", series, got)
			}
			warned := linesIn(logs.String(), refusedMessageEndUnpublishedLine, map[string]any{"session_id": sessionID, "stream_seq": float64(7), "cause": cause})
			if len(warned) != 1 || warned[0]["level"] != "WARN" {
				t.Fatalf("the relay logged %v, want one WARN naming the cause %s", warned, cause)
			}
		})
	}
}

// An end the relay makes itself (role_kept_lane, edge_withheld, too_large) of a message this pod
// holds no entry of reads the machine's ledger, as a done does, when the message comes again (a
// delivery count of 2 or more): one refused on another pod emits its one event, with that pod's
// refusal and the relay's end. A message on its first delivery reads nothing, and a redelivered
// message no session refused finds no record and emits nothing.
func TestARelayMadeEndOfAMessageThisPodHoldsNoEntryOfReadsTheLedger(t *testing.T) {
	t.Parallel()
	for _, end := range []string{relayRefusalEndKeptLane, relayRefusalEndEdgeWithheld, relayRefusalEndTooLarge} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			other, _ := newUnitRelays(clocktest.New(time.Unix(0, 0)))
			m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
			m.cfg.refusals = other.cfg.refusals
			const sessionID = "ses_relay_made_end"
			heldUnitFrame(other, &relayRun{sessionID: sessionID, startID: 1}, "TOKENOFTHEOTHERPODSFRAME0007", "stream-1", 7, 1)
			replyUnit(other, sessionID, "TOKENOFTHEOTHERPODSFRAME0007", "refused:switch")
			awaitRelayWrites(t, other)

			m.endRefusal(sessionID, "stream-1", 7, 2, nil, end)
			m.endRefusal(sessionID, "stream-1", 8, 2, nil, end)
			m.endRefusal(sessionID, "stream-1", 9, 1, nil, end)
			awaitRelayWrites(t, m)

			records := linesIn(logs.String(), refusedMessageEndRecord, nil)
			if len(records) != 1 {
				t.Fatalf("%d refused_message_end records, want the one of the message refused on the other pod:\n%v", len(records), records)
			}
			requireRecord(t, records[0], map[string]any{"stream_seq": float64(7), "classes": "switch", "end": end})
			if _, timed := records[0]["first_refusal_at"]; !timed {
				t.Fatalf("the record names no first_refusal_at:\n%v", records[0])
			}
		})
	}
}

// With the ledger down and no entry of the message here, an eviction having dropped it, a done of a
// frame that heard the client's classes, or its summary, emits from what this pod heard on that
// frame and counts the event unshared: another pod may emit the same message's end, which the spec
// allows, where emitting none would lose the event. A done of a frame that heard nothing, on a
// redelivery, has nothing of its own and emits nothing.
func TestALedgerDownEndOfAnEvictedMessageEmitsWhatThisPodHeard(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		heard   string
		classes string
	}{
		{name: "a refusal's class", heard: "refused:busy", classes: "busy"},
		{name: "a refusal summary", heard: "refusal:taken:30000:29000:5:startup_deferral", classes: "startup_deferral"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, logs := newUnitRelays(clocktest.New(time.Unix(0, 0)))
			m.cfg.refusals = failingRefusals{}
			met := metrics.New()
			m.cfg.relayRefusalEventsUnshared = met.NewCounter("test_relay_refusal_events_unshared", "test")
			const sessionID, token = "ses_ledger_down_evicted", "TOKENOFTHEEVICTEDHEARDFRAME7"
			run := &relayRun{sessionID: sessionID, startID: 1}
			heldUnitFrame(m, run, token, "stream-1", 7, 1)
			replyUnit(m, sessionID, token, row.heard)
			for i := range relayRefusalsMax + 1 {
				filler := fmt.Sprintf("TOKENOFAFILLER%014d", i)
				heldUnitFrame(m, run, filler, "stream-1", uint64(100+i), 1)
				replyUnit(m, sessionID, filler, "refused:switch")
			}
			awaitRelayWrites(t, m)
			heldUnitFrame(m, run, "TOKENOFAREDELIVERYHEARDNONE9", "stream-1", 9, 2)
			replyUnit(m, sessionID, token, relayReplyDone)
			replyUnit(m, sessionID, "TOKENOFAREDELIVERYHEARDNONE9", relayReplyDone)
			awaitRelayWrites(t, m)

			records := linesIn(logs.String(), refusedMessageEndRecord, map[string]any{"session_id": sessionID})
			ended := slices.DeleteFunc(records, func(record map[string]any) bool {
				return record["stream_seq"] != float64(7) && record["stream_seq"] != float64(9)
			})
			if len(ended) != 1 {
				t.Fatalf("%d refused_message_end records of the messages at 7 and 9, want the one of 7:\n%v", len(ended), ended)
			}
			requireRecord(t, ended[0], map[string]any{"stream_seq": float64(7), "classes": row.classes, "end": "done"})
			if got := counterValue(t, string(met.Text("test_relay_refusal_events_unshared")), "test_relay_refusal_events_unshared"); got != 1 {
				t.Fatalf("envoy_relay_refusal_events_unshared_total counts %d, want 1", got)
			}
		})
	}
}
