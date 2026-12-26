//go:build notice_delivery_replay

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/modelreplay"
)

const (
	noticeReplayModel = "tests/models/notice-delivery/notice_delivery_replay.qnt"
	noticeReplayRole  = "EXAMPLE.notice-delivery-replay"
	noticeReplayUnit  = time.Minute
	noticeReplayText  = "A notice for the role's holder"
)

func TestNoticeDeliveryModelReplay(t *testing.T) {
	runner := modelreplay.Quint(t)
	for _, row := range []struct {
		witness, module, watch string
		samples                int
	}{
		{"keptCopyTaken", "notice_delivery_kept_replay", "keptTaken", 64},
		{"receiptEndedIt", "notice_delivery_stored_replay", "receipted", 64},
		{"storedFrameTakenOver", "notice_delivery_takeover_replay", "takenOver", 256},
		{"keptCopyExpired", "notice_delivery_expiry_replay", "", 64},
	} {
		t.Run(row.witness, func(t *testing.T) {
			options := modelreplay.RunOptions{Main: noticeReplayModel, Module: row.module, Seed: "0x3570", Traces: 1, Samples: row.samples, Steps: 10}
			traces := runner.Run(t, options)
			if len(traces) != options.Traces {
				t.Fatalf("Quint generated %d traces for %s, want %d", len(traces), row.witness, options.Traces)
			}
			trace := traces[0]
			last := trace.States[len(trace.States)-1]
			if !noticeReplayReachedWitness(t, last, row.watch) {
				t.Fatalf("Quint trace %s did not reach %s at seed %s", trace.Name, row.witness, options.Seed)
			}
			t.Logf("Quint witness %s in %s at seed %s", row.witness, trace.Name, options.Seed)
			replayNoticeDelivery(t, trace)
		})
	}
}

func noticeReplayReachedWitness(t *testing.T, state modelreplay.State, watch string) bool {
	t.Helper()
	if watch != "" {
		return noticeTraceValue[modelreplay.Record](t, state, "watch")[watch] == true
	}
	copies := noticeTraceValue[modelreplay.Set](t, state, "copies")
	return len(copies) == 1 && copies[0].(modelreplay.Record)["state"] == "dropped"
}

func noticeTraceValue[T any](t *testing.T, state modelreplay.State, name string) T {
	t.Helper()
	for key, value := range state.Vars {
		if key == name || strings.HasSuffix(key, "::"+name) {
			if typed, ok := value.(T); ok {
				return typed
			}
			t.Fatalf("state %d (%s) has unexpected %s %T: %v", state.Index, state.Action, name, value, value)
		}
	}
	t.Fatalf("state %d (%s) has no %s", state.Index, state.Action, name)
	var zero T
	return zero
}

func replayNoticeDelivery(t *testing.T, trace modelreplay.Trace) {
	t.Helper()
	rig := newCopiesRig(t)
	receiptGate := holdNoticeReplayReceipt(t, rig)
	defer receiptGate.release()
	holderID := "ses_notice_replay_holder"
	var holder *sessionStandIn
	var eventID string
	var keep time.Duration
	var base time.Time
	var keptAtBoundary uint64
	var ended bool
	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		now := noticeTraceValue[*big.Int](t, state, "now").Int64()
		if !base.IsZero() {
			rig.listenerClock.pin(base.Add(time.Duration(now) * noticeReplayUnit))
		}
		role := noticeTraceValue[modelreplay.Record](t, state, "role")
		if role["live"] == false && holder != nil {
			frame := holder.receive(t, 1)[0]
			if frame.item.EventID != eventID {
				return fmt.Errorf("former holder received %s, want the model's stored event %s", frame.item.EventID, eventID)
			}
			holder.reply(frame, bus.RelayReplyReceived)
			rig.crash(t, holderID, holder)
			holder = nil
			holderID = "ses_notice_replay_successor"
		}
		if role["live"] == true && holder == nil {
			holder = startCopiesStandIn(t, rig.url, holderID, nil)
			rig.register(t, holderID, nil)
			rig.claim(t, holderID, noticeReplayRole, false)
		}
		copies := noticeTraceValue[modelreplay.Set](t, state, "copies")
		if len(copies) == 0 {
			return nil
		}
		if len(copies) != 1 {
			return fmt.Errorf("model replay expected one copy, got %v", copies)
		}
		copy := copies[0].(modelreplay.Record)
		if eventID == "" {
			keep = time.Duration(noticeTraceValue[*big.Int](t, state, "requestKeep").Int64()) * noticeReplayUnit
			skew := noticeTraceValue[*big.Int](t, state, "skew").Int64()
			answers := noticeTraceValue[modelreplay.Set](t, state, "answers")
			if len(answers) != 1 || copy["lane"] != "role" || keep <= 0 || !noticeTraceValue[bool](t, state, "keepFor") {
				return fmt.Errorf("model replay lacks a role publish with a timed keep: copy=%v answers=%v keep=%s", copy, answers, keep)
			}
			eventID, base = replayNoticePublish(t, rig, holderID, copy, answers[0].(modelreplay.Record), keep, now, skew)
		}
		if copy["state"] == "kept" && now == copy["until"].(*big.Int).Int64() && keptAtBoundary == 0 {
			keptAtBoundary = replayNoticeAtKeepEnd(t, rig, eventID, keep)
		}
		if copy["state"] == "dropped" && !ended {
			if keptAtBoundary == 0 {
				return fmt.Errorf("model drops event %s without a sweep at its keep deadline", eventID)
			}
			reports := noticeTraceValue[modelreplay.Set](t, state, "reports")
			replayNoticeDrop(t, rig, eventID, keep, keptAtBoundary, reports)
			ended = true
		}
		if copy["state"] == "taken" && !ended {
			if holder == nil {
				return fmt.Errorf("model takes event %s before the listener has a holder", eventID)
			}
			reports := noticeTraceValue[modelreplay.Set](t, state, "reports")
			frame := holder.receive(t, 1)[0]
			if copy["over"] == true {
				wantUntil := base.Add(time.Duration(copy["until"].(*big.Int).Int64()) * noticeReplayUnit)
				replayNoticeTakeover(t, rig, eventID, keep, wantUntil)
			}
			replayNoticeTake(t, rig, holder, frame, holderID, eventID, reports, receiptGate)
			ended = true
		}
		return nil
	})
	if eventID == "" || !ended {
		t.Fatalf("model replay exercised no completed publish and take or drop: event=%q ended=%t", eventID, ended)
	}
}

func replayNoticePublish(t *testing.T, rig *copiesRig, holder string, copy, answer modelreplay.Record, keep time.Duration, now, skew int64) (string, time.Time) {
	t.Helper()
	key := noticeReplayKey(copy)
	request := listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: receiptDaemon, Message: noticeReplayText, DedupeKey: key, Handoff: new(false)},
		Topic:       contracts.RoleTopicPrefix + noticeReplayRole,
		Keep:        new(true),
		KeepFor:     keep.String(),
	}
	body := string(mustJSON(t, request))
	r := postJSON("/v1/messages/publish", body).WithContext(withBrokerCaller(t.Context(), ciphertoken.Caller{
		Session: receiptDaemon, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"EXAMPLE"}, LegionStatus: true,
	}))
	recorder := httptest.NewRecorder()
	rig.listenerClock.pin(time.Now().Add(-time.Duration(skew) * noticeReplayUnit))
	rig.mux.ServeHTTP(recorder, r)

	var wantStatus int
	var subject, wantHolder string
	switch {
	case answer["outcome"] == "held" && copy["state"] == "kept":
		wantStatus = http.StatusAccepted
		subject = bus.KeptRoleForSubject(keep, noticeReplayRole)
	case answer["outcome"] == "stored" && copy["state"] == "stored":
		wantStatus = http.StatusOK
		wantHolder = holder
		subject = contracts.LegacyAgentSubject(holder)
	default:
		t.Fatalf("no replay for model publish answer %v and copy %v", answer, copy)
	}
	var response listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || recorder.Code != wantStatus || response.Kept != (wantStatus == http.StatusAccepted) || response.Holder != wantHolder || response.Duplicate || response.EventID == "" {
		t.Fatalf("publish under %s returned %d %s (%v), want status %d, holder %q and a new event for model outcome %q", key, recorder.Code, recorder.Body.String(), err, wantStatus, wantHolder, answer["outcome"])
	}
	stored := rig.stored(t, subject)
	if len(stored) != 1 || stored[0].item.EventID != response.EventID {
		t.Fatalf("%s holds %v, want a single copy of %s", subject, stored, response.EventID)
	}
	base := stored[0].at.Add(-time.Duration(now+skew) * noticeReplayUnit)
	until := base.Add(time.Duration(copy["until"].(*big.Int).Int64()) * noticeReplayUnit)
	raw, err := rig.harness.client.JS().GetMsg(bus.Stream, stored[0].seq)
	if err != nil {
		t.Fatalf("read stored event %s at sequence %d: %v", response.EventID, stored[0].seq, err)
	}
	if got := raw.Time.Add(bus.KeepOf(raw.Header).For); !got.Equal(until) {
		t.Fatalf("event %s has stream keep end %s, want model window ending at %s", response.EventID, got, until)
	}
	if response.Kept && response.KeptUntil != until.UnixMilli() {
		t.Fatalf("kept answer ends at %d, want model window ending at %d", response.KeptUntil, until.UnixMilli())
	}
	return response.EventID, base
}

func replayNoticeTakeover(t *testing.T, rig *copiesRig, eventID string, keep time.Duration, wantUntil time.Time) {
	t.Helper()
	subject := bus.KeptRoleForSubject(keep, noticeReplayRole)
	copies, err := readStored(testwait.Context(t), rig.harness.client, subject)
	if err != nil {
		t.Fatalf("read %s after the successor claims the role: %v", subject, err)
	}
	if len(copies) != 1 {
		t.Fatalf("%s holds %d copies after takeover, want one for %s", subject, len(copies), eventID)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(copies[0].Data, &item); err != nil || item.EventID != eventID {
		t.Fatalf("takeover copy = %+v (%v), want the original event %s", item, err, eventID)
	}
	retention := copies[0].Keep
	if got := retention.Since.Add(retention.For); got.UnixMilli() != wantUntil.UnixMilli() {
		t.Fatalf("takeover copy ends at %s, want original model keep end %s", got, wantUntil)
	}
}

func replayNoticeAtKeepEnd(t *testing.T, rig *copiesRig, eventID string, keep time.Duration) uint64 {
	t.Helper()
	rig.sweepPass()
	lane := keptLane{role: noticeReplayRole, keepFor: keep}
	head, err := readKeptLaneHead(testwait.Context(t), rig.harness.client, lane)
	if err != nil || head.last == 0 || !head.left || head.cursor.Claiming != 0 {
		t.Fatalf("at its keep deadline %s has lane head %+v (%v), want the copy still available for delivery", eventID, head, err)
	}
	if reports := reportsOn(t, rig.harness.client, receiptReports); len(reports) != 0 {
		t.Fatalf("at the keep deadline for %s the sender has %+v, want no reports", eventID, reports)
	}
	return head.last
}

func replayNoticeDrop(t *testing.T, rig *copiesRig, eventID string, keep time.Duration, sequence uint64, expected modelreplay.Set) {
	t.Helper()
	rig.sweepPass()
	lane := keptLane{role: noticeReplayRole, keepFor: keep}
	head, err := readKeptLaneHead(testwait.Context(t), rig.harness.client, lane)
	if err != nil || head.left || head.cursor != (bus.KeptRoleCursor{Kept: sequence}) {
		t.Fatalf("after expiry %s has lane head %+v (%v), want no deliverable copy and the cursor through sequence %d", eventID, head, err, sequence)
	}
	actual := reportsOn(t, rig.harness.client, receiptReports)
	if len(actual) != len(expected) {
		t.Fatalf("dead letter count after expiry of %s = %d, want model count %d", eventID, len(actual), len(expected))
	}
	wantID := fmt.Sprintf("%s%s.%d", deadLetterKeyPrefix, noticeReplayRole, sequence)
	droppedAt := rig.listenerClock.Now().UnixMilli()
	for i, value := range expected {
		want := value.(modelreplay.Record)
		letter := actual[i]
		if want["lane"] != "role" || want["took"] != false ||
			letter.Source != "envoy" || letter.Topic != receiptReports || letter.SourceSession != "" ||
			letter.SourceEventID != eventID || letter.SourceDedupeKey != noticeReplayKey(want) ||
			letter.DedupeKey != wantID || letter.IssuedAt != droppedAt {
			t.Fatalf("dead letter after expiry = %+v, want model report %v for event %s at %d", letter, want, eventID, droppedAt)
		}
	}
}

type noticeReplayReceiptGate struct {
	armed   chan struct{}
	writing chan struct{}
	written *atomic.Bool
	release context.CancelFunc
}

func holdNoticeReplayReceipt(t *testing.T, rig *copiesRig) noticeReplayReceiptGate {
	t.Helper()
	allowed, release := context.WithCancel(t.Context())
	gate := noticeReplayReceiptGate{armed: make(chan struct{}), writing: make(chan struct{}, 1), written: new(atomic.Bool), release: release}
	publish := rig.relays.cfg.publishDeadLetter
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, topic string, item contracts.Envelope, key string) error {
		select {
		case <-gate.armed:
			select {
			case gate.writing <- struct{}{}:
			default:
			}
			select {
			case <-allowed.Done():
			case <-ctx.Done():
				return ctx.Err()
			}
		default:
			return publish(ctx, topic, item, key)
		}
		err := publish(ctx, topic, item, key)
		if err == nil {
			gate.written.Store(true)
		}
		return err
	}
	return gate
}

type noticeReplayAcker struct {
	bus.SessionAcker
	started, receiptWritten, beforeReceipt *atomic.Bool
}

func (a noticeReplayAcker) Ack() error {
	if !a.receiptWritten.Load() {
		a.beforeReceipt.Store(true)
	}
	a.started.Store(true)
	return a.SessionAcker.Ack()
}

func replayNoticeTake(t *testing.T, rig *copiesRig, holder *sessionStandIn, frame relayedFrame, holderID, eventID string, expected modelreplay.Set, gate noticeReplayReceiptGate) {
	t.Helper()
	if frame.item.EventID != eventID || frame.item.PayloadSummary != noticeReplayText {
		t.Fatalf("the holder received %+v, want the published notice %s", frame.item, eventID)
	}
	stored, err := rig.harness.client.NextStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(holderID), frame.seq)
	if err != nil || stored.Sequence != frame.seq || stored.MsgID == "" {
		t.Fatalf("read the stored frame of %s at %d: got sequence %d, message ID %q, error %v", eventID, frame.seq, stored.Sequence, stored.MsgID, err)
	}
	wantReceiptID := receiptKeyPrefix + noticeReplayRole + "." + stored.MsgID
	holder.reply(frame, bus.RelayReplyReceived)
	fence := rig.noneThroughMarker(t, holder, holderID)
	holder.reply(fence, bus.RelayReplyReceived)
	holder.reply(fence, bus.RelayReplyDone)
	requireUnsettledBefore(t, rig.consumers, holderID, frame.seq, fence.seq)
	if before := reportsOn(t, rig.harness.client, receiptReports); len(before) != 0 {
		t.Fatalf("reports after received and before done for %s: %+v, want none", eventID, before)
	}

	var ackStarted, ackBeforeReceipt atomic.Bool
	withHeldRelayFrame(t, rig.relayRig, frame, func(held *relayFrame) {
		if !held.answered {
			t.Fatalf("relay has not processed received for %s after the fence", eventID)
		}
		held.acker = noticeReplayAcker{
			SessionAcker: held.acker, started: &ackStarted, receiptWritten: gate.written, beforeReceipt: &ackBeforeReceipt,
		}
	})
	close(gate.armed)
	holder.reply(frame, bus.RelayReplyDone)
	withheld := testwait.Until(t, "the relay to start the receipt write or acknowledge "+eventID, func() (bool, bool) {
		select {
		case <-gate.writing:
			return true, true
		default:
			return false, ackStarted.Load()
		}
	})
	if withheld {
		info, err := rig.consumers.Info(testwait.Context(t), holderID)
		if err != nil {
			t.Fatalf("read %s's consumer while the receipt for %s is withheld: %v", holderID, eventID, err)
		}
		if ackStarted.Load() || info.NumAckPending != 1 || info.AckFloor.Stream >= frame.seq {
			t.Fatalf("acknowledgement of %s started=%t, pending=%d, ack floor=%d; want sequence %d still pending while the receipt write is withheld",
				eventID, ackStarted.Load(), info.NumAckPending, info.AckFloor.Stream, frame.seq)
		}
		if before := reportsOn(t, rig.harness.client, receiptReports); len(before) != 0 {
			t.Fatalf("reports while the receipt write for %s is withheld: %+v, want none", eventID, before)
		}
		gate.release()
	}
	awaitAcked(t, rig.consumers, holderID, frame.seq)
	t.Logf("%s acknowledged %s at stream sequence %d", holderID, eventID, frame.seq)

	actual := reportsOn(t, rig.harness.client, receiptReports)
	if len(actual) != len(expected) {
		t.Fatalf("receipt count after session acknowledgement of %s = %d, want model count %d", eventID, len(actual), len(expected))
	}
	if !withheld {
		t.Fatalf("consumer acknowledged %s before the relay reached the receipt write", eventID)
	}
	if ackBeforeReceipt.Load() {
		t.Fatalf("consumer acknowledged %s before the receipt write succeeded", eventID)
	}
	for i, value := range expected {
		want := value.(modelreplay.Record)
		receipt := actual[i]
		if want["lane"] != "role" || want["took"] != true ||
			receipt.Source != "envoy" || receipt.SourceSession != "" || receipt.Topic != receiptReports ||
			receipt.SourceEventID != eventID || receipt.SourceDedupeKey != noticeReplayKey(want) || receipt.DedupeKey != wantReceiptID ||
			!strings.Contains(receipt.Payload, "Session "+holderID+", which holds role "+noticeReplayRole) {
			t.Fatalf("receipt after acknowledgement = %+v, want model report %v for event %s and holder %s", receipt, want, eventID, holderID)
		}
	}
}

func noticeReplayKey(record modelreplay.Record) string {
	return "legion-outbox:" + record["key"].(*big.Int).String()
}
