package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// This file depends only on fixtures the merge base also has, so the same bytes measure the
// merge base's writes: emptyIndexBaseWrites holds what they measured there.

// indexMarkedSend goes through the mounted HTTP handler under the same authenticated principal
// as Dispatch's sends. It deliberately builds a fresh envelope for every HTTP operation.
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

// publishedEnvelope is the envelope the publish route builds from body, a /v1/messages/publish
// request, under the dedupe key it gives the request's idempotency key.
func publishedEnvelope(t *testing.T, body string) contracts.Envelope {
	t.Helper()
	var request listenerwire.PublishRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	return contracts.MessageEnvelope(listenerMessage(request.MessageBody, contracts.ExpectsReply("")), request.Topic, bus.PublishDedupePrefix+request.IdempotencyKey)
}

// withRoleTopic is body, a /v1/messages/publish request, sent to role's lane instead.
func withRoleTopic(t *testing.T, body, role string) string {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	fields["topic"] = contracts.RoleTopicPrefix + role
	return string(mustJSON(t, fields))
}

// forwardOnCoreLane publishes item on its topic through the rig's core connection and waits until
// the listener's role lane reported the forward's outcome and finished it.
func forwardOnCoreLane(t *testing.T, rig *crashRig, item contracts.Envelope) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := rig.lane.Publish(item.Topic, mustJSON(t, item)); err != nil {
		t.Fatal(err)
	}
	if err := rig.lane.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the core role forward to report its outcome", func() bool {
		logs := rig.harness.logs.String()
		return strings.Contains(logs, `"msg":"listener role forwarded"`) || strings.Contains(logs, `"msg":"listener role forward failed"`)
	})
	if !rig.cfg().roleForwards.wait(ctx) {
		t.Fatal("the core role forward did not finish")
	}
}

// emptyIndexWriteReaders are the real reader entry points whose healthy writes the withdrawal
// index must leave as they were, and emptyIndexWriteStates the frames each one reads.
var (
	emptyIndexWriteReaders = []string{"HTTP confirmed repeat", "HTTP cold repeat", "HTTP held echo", "Dispatch marked send", "held role forward", "kept walk", "own holder relay", "moved holder relay", "takeover copying"}
	emptyIndexWriteStates  = []string{"prompt", "legacy late", "KeptAt"}
)

// emptyIndexWriteStreams are the streams a reader operation can store a write in: the
// notification stream, which holds every agent, kept, cursor and takeover subject, and the
// listener's buckets.
var emptyIndexWriteStreams = []string{bus.Stream, "KV_envoy_roles", "KV_envoy_sessions", "KV_envoy_interests"}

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
		rig.deps.confirmed.RecordStored(item.DedupeKey, holder, original.Sequence)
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
		// A copy the lane's late-site check stores starts the kept drain (lateFrameWithdrawn), whose
		// forward and cursor writes the row counts only once the drain is idle.
		rig.idle(rig.cfg(), role)
	case "kept walk":
		runKeptRoleDrain(ctx, rig.cfg(), role)
		rig.idle(rig.cfg(), role)
	case "own holder relay", "moved holder relay":
		stand := rig.relayed(holder, answerDone)
		rig.throughHandover(stand, holder, role)
		rig.idle(rig.cfg(), role)
		awaitAcked(t, rig.consumers, holder, original.Sequence)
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

// emptyIndexWriteMarks is the last sequence of each stream there is.
func emptyIndexWriteMarks(t *testing.T, rig *crashRig) map[string]uint64 {
	t.Helper()
	marks := map[string]uint64{}
	for _, stream := range emptyIndexWriteStreams {
		info, err := rig.harness.client.JS().StreamInfo(stream, nats.Context(testwait.Context(t)))
		if errors.Is(err, nats.ErrStreamNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		marks[stream] = info.State.LastSeq
	}
	return marks
}

// emptyIndexWritesSince counts each message stored after marks, by stream and subject. A
// message a later one on its subject already replaced is counted under its stream alone.
func emptyIndexWritesSince(t *testing.T, rig *crashRig, marks map[string]uint64) map[string]int {
	t.Helper()
	js := rig.harness.client.JS()
	writes := map[string]int{}
	for stream, from := range marks {
		info, err := js.StreamInfo(stream, nats.Context(testwait.Context(t)))
		if err != nil {
			t.Fatal(err)
		}
		for seq := from + 1; seq <= info.State.LastSeq; seq++ {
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
