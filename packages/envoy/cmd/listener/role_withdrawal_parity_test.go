package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func indexMarkedSend(t *testing.T, rig *crashRig, target, role, key string) *httptest.ResponseRecorder {
	t.Helper()
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	body := messageJSON(t, map[string]any{"target_session": target, "role": role, "source": "dispatch", "message": "the named role event", "idempotency_key": key, "expects_reply": "optional"}, nil)
	request := postJSON("/v1/messages/send", body)
	request = readingKeyTaken(request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal)))
	response := httptest.NewRecorder()
	rig.mux.ServeHTTP(response, request)
	return response
}

func publishedEnvelope(t *testing.T, body string) contracts.Envelope {
	t.Helper()
	var request listenerwire.PublishRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	return contracts.MessageEnvelope(listenerMessage(request.MessageBody, contracts.ExpectsReply("")), request.Topic, bus.PublishDedupePrefix+request.IdempotencyKey)
}

func withRoleTopic(t *testing.T, body, role string) string {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["topic"] = contracts.RoleTopicPrefix + role
	return string(mustJSON(t, fields))
}

func forwardOnCoreLane(t *testing.T, rig *crashRig, item contracts.Envelope) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := rig.lane.Publish(item.Topic, mustJSON(t, item)); err != nil {
		t.Fatal(err)
	}
	if err := rig.lane.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the measured core role forward to report its outcome", func() (int, bool) {
		reported := len(linesIn(rig.harness.logs.String(), "listener role forwarded", map[string]any{"event_id": item.EventID}))
		failed := len(linesIn(rig.harness.logs.String(), "listener role forward failed", map[string]any{"event_id": item.EventID}))
		return reported + failed, reported+failed > 0
	})
	if !rig.cfg().roleForwards.wait(ctx) {
		t.Fatal("the core role forward did not finish")
	}
}

var (
	emptyIndexWriteReaders = []string{"HTTP confirmed repeat", "HTTP cold repeat", "HTTP held echo", "Dispatch marked send", "held role forward", "kept walk", "own holder relay", "moved holder relay", "takeover copying"}
	emptyIndexWriteStates  = []string{"prompt", "legacy late", "KeptAt"}
)

// emptyIndexWrites drives one healthy reader operation over a stream with no withdrawal fact and
// returns every message it stored, counted by stream and subject. The rig's stream is its own
// account's, so every write counted is this operation's. Each operation is awaited to its own
// end (its answer, the lane's outcome, the drain, or the consumer's acknowledgement floor) before
// the stream is read, so a late write is not missed.
func emptyIndexWrites(t *testing.T, reader, state string) map[string]int {
	t.Helper()
	rig := newCrashRig(t)
	const holder, next, role = "ses_parity_old", "ses_parity_new", "write-parity"
	rig.gone(holder)
	rig.gone(next)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.claim(rig.away, holder, role)
	ctx := testwait.Context(t)
	sender := crashSender
	if reader == "HTTP held echo" {
		sender = next
	}
	body := keyedRoleMessage(t, role, sender, "the parity event")
	item := publishedEnvelope(t, body)
	forward := roleForward{item: item, sessionID: holder}
	subject := contracts.LegacyAgentSubject(holder)
	frame, msgID := forward.forwarded(), forward.msgID(subject)
	if reader == "Dispatch marked send" {
		item = contracts.AgentSendEnvelope(holder, "parity-key", contracts.Message{Source: "dispatch", Text: "the named role event"})
		item.Role = role
		frame, msgID = item, bus.ForwardMsgID(item.DedupeKey, subject)
	}
	switch state {
	case "legacy late":
		frame.IssuedAt -= lateFrameAge.Milliseconds()
	case "KeptAt":
		at := contracts.NowMillis()
		frame.KeptAt = &at
	}
	original, err := rig.cfg().client.PublishStoredAck(ctx, subject, frame, msgID)
	if err != nil {
		t.Fatal(err)
	}
	if reader == "HTTP held echo" || reader == "moved holder relay" || reader == "takeover copying" {
		rig.claim(rig.away, next, role)
	}
	switch reader {
	case "HTTP confirmed repeat", "HTTP held echo":
		rig.deps.confirmed.RecordStored(bus.MsgIDKey(item), holder, original.Sequence)
		rig.deps.confirmed.RecordForward(forwardRequest(item), holder, original.Sequence)
	case "kept walk":
		if _, err := rig.cfg().client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role)); err != nil {
			t.Fatal(err)
		}
	}
	before := emptyIndexWriteMarks(t, rig)
	switch reader {
	case "HTTP confirmed repeat", "HTTP cold repeat", "HTTP held echo":
		if answer := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body); answer.Code != http.StatusOK {
			t.Fatalf("healthy %s answered %d %s", reader, answer.Code, answer.Body.String())
		}
		if reader != "HTTP held echo" {
			rig.idle(rig.cfg(), role)
		}
	case "Dispatch marked send":
		if answer := indexMarkedSend(t, rig, holder, role, "parity-key"); answer.Code != http.StatusOK {
			t.Fatalf("healthy marked send answered %d %s", answer.Code, answer.Body.String())
		}
	case "held role forward":
		forwardOnCoreLane(t, rig, item)
		if failed := linesIn(rig.harness.logs.String(), "listener role forward failed", map[string]any{"event_id": item.EventID}); len(failed) != 0 {
			t.Fatalf("the healthy core role forward failed: %v", failed)
		}
	case "kept walk":
		runKeptRoleDrain(ctx, rig.cfg(), role)
		rig.idle(rig.cfg(), role)
	case "own holder relay":
		stand := rig.relayed(holder, answerDone)
		delivered := stand.receive(t, 1)[0]
		if delivered.item.EventID != frame.EventID {
			t.Fatalf("the holder received event %s, want the stored event %s", delivered.item.EventID, frame.EventID)
		}
		awaitAcked(t, rig.consumers, holder, original.Sequence)
		rig.idle(rig.cfg(), role)
	case "moved holder relay":
		rig.relayed(holder, answerDone)
		awaitAcked(t, rig.consumers, holder, original.Sequence)
		kept := rig.awaitStored(bus.KeptRoleSubject(role), frame.EventID, "the relay's actual kept copy")
		testwait.Until(t, "the drain's cursor past the relay's kept copy", func() (bus.StoredKeptRoleCursor, bool) {
			cursor, err := rig.cfg().client.ReadKeptRoleCursor(ctx, role)
			if err != nil {
				t.Fatal(err)
			}
			return cursor, cursor.Cursor.Kept >= kept.seq && cursor.Cursor.Claiming == 0
		})
		rig.idle(rig.cfg(), role)
	case "takeover copying":
		records, err := rig.cfg().client.TakeoverRecords(ctx, role)
		if err != nil || len(records) != 1 {
			t.Fatalf("takeover records: %+v %v", records, err)
		}
		if _, err := runTakeoverPass(ctx, rig.cfg(), records[0]); err != nil {
			t.Fatal(err)
		}
		runKeptRoleDrain(ctx, rig.cfg(), role)
		rig.idle(rig.cfg(), role)
	}
	return emptyIndexWritesSince(t, rig, before)
}

func emptyIndexWriteMarks(t *testing.T, rig *crashRig) map[string]uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(rig.harness.client.Connection(), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	streams := js.StreamNames(ctx)
	marks := map[string]uint64{}
	for stream := range streams.Name() {
		info, err := rig.harness.client.JS().StreamInfo(stream, nats.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		marks[stream] = info.State.LastSeq
	}
	if err := streams.Err(); err != nil {
		t.Fatal(err)
	}
	return marks
}

// emptyIndexWritesSince counts each message stored after marks, by stream and subject. A
// message a later one on its subject already replaced is counted under its stream alone.
func emptyIndexWritesSince(t *testing.T, rig *crashRig, marks map[string]uint64) map[string]int {
	t.Helper()
	js := rig.harness.client.JS()
	writes := map[string]int{}
	for stream, last := range emptyIndexWriteMarks(t, rig) {
		from := marks[stream]
		for seq := from + 1; seq <= last; seq++ {
			message, err := js.GetMsg(stream, seq, nats.Context(testwait.Context(t)))
			if errors.Is(err, nats.ErrMsgNotFound) {
				writes[stream+" (replaced)"]++
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			writes[stream+" "+message.Subject]++
		}
	}
	return writes
}
