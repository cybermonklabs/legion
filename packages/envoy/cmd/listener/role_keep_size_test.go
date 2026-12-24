package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnOriginSizedKeptPublishReachesItsHolderAsANoticeWithoutBlockingTheLane(t *testing.T) {
	t.Parallel()
	rig, _ := newRelayRigOnFakeClock(t)
	withPublishRoute(t, rig.deps)
	const holder, sender, firstLine = "ses_kept_size_holder", "ses_kept_size_sender", "a kept message\n"
	keep := func(role, key, text string) keptPublishAnswer {
		t.Helper()
		body := mustJSON(t, map[string]any{"topic": "notifications.role." + role, "source": "agent", "source_session": sender, "dedupe_key": key, "message": text})
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/publish", string(body)))
		var answer keptPublishAnswer
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusAccepted || !answer.Kept {
			t.Fatalf("publish %s: %d %.300s (%v), want 202 kept", role, recorder.Code, recorder.Body.String(), err)
		}
		return answer
	}
	text := firstLine + strings.Repeat("m", 512)
	keep("bk-f", "band-f", text)
	standIn := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	rig.post(t, "/v1/roles/set", `{"session_id":"`+holder+`","role":"bk-f"}`)
	calibration := standIn.receive(t, 1)[0]
	requireRelayedWhole(t, rig.harness.client, calibration, text)
	stored, err := rig.harness.client.JS().GetMsg(bus.Stream, calibration.seq)
	if err != nil {
		t.Fatal(err)
	}
	oldHeader := stored.Header
	oldHeader.Del("Envoy-Origin-Subject")
	overhead := len(stored.Data) - len(text)
	oldHeaderBytes := bus.MessageBytes(&natsgo.Msg{Header: oldHeader})
	maxPayload := int(rig.harness.client.PayloadLimit())
	standIn.reply(calibration, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, calibration.seq)

	text = firstLine + strings.Repeat("m", maxPayload-1-oldHeaderBytes-overhead-len(firstLine))
	large := keep("bk-b", "band-b", text)
	next := keep("bk-b", "next-b", "the next kept copy")
	awaitKeptHandoversIdle(t, rig.deps.delivery, "bk-b")
	entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
	ctx := testwait.Context(t)
	if _, _, err := rig.harness.registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{SessionID: holder, MachineID: "test-machine", Role: "bk-b"}); err != nil {
		t.Fatal(err)
	}
	head, err := readKeptLaneHead(ctx, rig.harness.client, keptLane{role: "bk-b"})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := walkKeptRole(ctx, *rig.deps.delivery, keptLane{role: "bk-b"}, holder, entry, head, time.Now, reportsInline); err != nil || result.end != roleKeepLaneDrained {
		t.Fatalf("drain of the 202-kept copy = %+v, %v, want its notice and the next copy delivered", result, err)
	}
	frames := standIn.receive(t, 2)
	var payload relayTooLargePayload
	if err := json.Unmarshal([]byte(frames[0].item.Payload), &payload); err != nil || frames[0].item.Source != "envoy" ||
		payload.Reason != "too_large" || payload.EventID != large.EventID || frames[0].item.Topic != "notifications.role.bk-b" {
		t.Fatalf("first frame = %+v, payload = %+v (%v), want the holder's notice of %s", frames[0].item, payload, err, large.EventID)
	}
	if relayNoticeClaimed(frames[0].msg.Data) {
		t.Fatal("the stored holder notice claims to be the relay's replacement of a stored oversized frame")
	}
	if payload.FrameSize != int64(maxPayload+46) {
		t.Errorf("oversized forward = %d bytes, want %d: the old forward fits by one byte and the origin line adds 47", payload.FrameSize, maxPayload+46)
	}
	if frames[1].item.EventID != next.EventID || frames[1].item.PayloadSummary != "the next kept copy" {
		t.Fatalf("second frame = %+v, want the next kept copy %s whole", frames[1].item, next.EventID)
	}
	for _, frame := range frames {
		standIn.reply(frame, bus.RelayReplyDone)
	}
	awaitAcked(t, rig.consumers, holder, frames[1].seq)
	awaitKeptHandoversIdle(t, rig.deps.delivery, "bk-b")
	letters := sentTo(t, rig.harness.client, sender)
	if len(letters) != 1 || letters[0].SourceEventID != large.EventID || !strings.Contains(letters[0].Payload, "too large") {
		t.Fatalf("sender's letters = %+v, want one explaining that %s was too large", letters, large.EventID)
	}
	t.Logf("202-kept forward of %d bytes became a stored holder notice, the sender received its dead letter, and the next copy arrived whole", payload.FrameSize)
}

func TestAHeaderlessKeptCopyTooLargeToForwardEndsWithoutBlockingTheLane(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"session", "dispatch", "unanswered", "daemon"} {
		t.Run(kind, func(t *testing.T) {
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			ctx := testwait.Context(t)
			const role, holder = "bk-b", "ses_old_kept_holder"
			item := listenerCopy(role, "ses_old_kept_sender", "an old kept copy")
			keep := bus.Keep{}
			switch kind {
			case "dispatch":
				item = outboxCopy(role, "", "an old Dispatch copy")
			case "unanswered":
				item.SourceSession = ""
			case "daemon":
				item.SourceSession, keep.Receipts = receiptDaemon, true
			}
			claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
			_, epoch, err := readRoleClaimHolder(ctx, harness.config, role)
			if err != nil {
				t.Fatal(err)
			}
			forward := roleForward{item: item, sessionID: holder, holderEpoch: epoch}
			body := forward.forwarded()
			at := time.Now().UnixMilli()
			body.KeptAt = &at
			body.Payload = "x"
			oldHeaders := natsgo.Header{natsgo.MsgIdHdr: {forward.msgID(contracts.LegacyAgentSubject(holder))}, "Envoy-Keep-Since": {strconv.FormatInt(at, 10)}}
			if keep.Receipts {
				oldHeaders.Set("Envoy-Keep-Receipts", "true")
			}
			limit := int(harness.client.PayloadLimit())
			item.Payload = strings.Repeat("x", limit-bus.MessageBytes(&natsgo.Msg{Header: oldHeaders})-len(marshalListenerEnvelope(t, body)))
			ack, err := harness.client.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role), keep)
			if err != nil {
				t.Fatalf("store the pre-upgrade copy: %v", err)
			}
			raw, err := harness.client.JS().GetMsg(bus.Stream, ack.Sequence)
			if err != nil || raw.Header.Get("Envoy-Origin-Subject") != "" {
				t.Fatalf("pre-upgrade copy's headers = %v (%v), want no origin header", raw, err)
			}
			next := listenerCopy(role, "ses_old_kept_sender", "after the oversized copy")
			nextAck, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), next, bus.KeptMsgID(next.DedupeKey, role))
			if err != nil {
				t.Fatal(err)
			}
			head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: role})
			if err != nil {
				t.Fatal(err)
			}
			cfg := harness.config
			if kind == "session" {
				publish := cfg.publishDeadLetter
				attempts := 0
				cfg.publishDeadLetter = func(ctx context.Context, subject string, letter contracts.Envelope, msgID string) error {
					attempts++
					if attempts == 1 {
						return errors.New("the sender's dead letter was not acknowledged")
					}
					return publish(ctx, subject, letter, msgID)
				}
				first, err := walkKeptRole(ctx, cfg, keptLane{role: role}, holder,
					session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}, head, time.Now, reportsInline)
				if err == nil || first.end != roleKeepDrainFailed {
					t.Fatalf("the first walk = %+v, %v, want the holder notice stored and the sender's dead letter left to retry", first, err)
				}
				head, err = readKeptLaneHead(ctx, harness.client, keptLane{role: role})
				if err != nil || head.cursor.DeadLetter != "too_large" {
					t.Fatalf("the interrupted copy's cursor = %+v, %v, want a terminal too_large claim", head.cursor, err)
				}
			}
			now := func() time.Time { return time.Now().Add(bus.KeptRoleClaimWindow + time.Second) }
			result, err := walkKeptRole(ctx, cfg, keptLane{role: role}, holder,
				session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}, head, now, reportsInline)
			if err != nil || result.end != roleKeepLaneDrained {
				t.Fatalf("drain of the pre-upgrade copy = %+v, %v, want the oversized copy ended and its lane drained", result, err)
			}
			frames := sentTo(t, harness.client, holder)
			if len(frames) != 2 || frames[0].Source != "envoy" || frames[0].SourceEventID != item.EventID || frames[1].EventID != next.EventID || frames[1].Payload != next.Payload {
				t.Fatalf("holder's frames = %+v, want a notice of %s followed by %s whole", frames, item.EventID, next.EventID)
			}
			if key := frames[0].DedupeKey; key != "envoy.kept-too-large."+frames[0].EventID || len(frames[0].EventID) != 32 {
				t.Fatalf("holder notice identity = (%q, %q), want the stable kept notice ID and key", frames[0].EventID, key)
			}
			cursor, err := harness.client.ReadKeptRoleCursor(ctx, role)
			if err != nil || cursor.Cursor.Kept != nextAck.Sequence {
				t.Fatalf("cursor = %+v, %v, want progress through %d", cursor, err, nextAck.Sequence)
			}
			notice, err := harness.client.NextStoredMessage(ctx, contracts.LegacyAgentSubject(holder), 1)
			if err != nil || notice.Keep.Receipt.ID != "" || notice.Keep.Receipts {
				t.Fatalf("holder notice keep = %+v, %v, want no success receipt for an undelivered message", notice.Keep, err)
			}
			switch kind {
			case "dispatch":
				notice, err := harness.client.LastStoredMessage(ctx, bus.KeptExpiredSubject(role))
				var expiry bus.KeptCopyExpiry
				if err != nil || json.Unmarshal(notice.Data, &expiry) != nil || expiry.EventID != item.EventID || expiry.Sequence != ack.Sequence {
					t.Fatalf("Dispatch expiry = %+v (%v), want the oversized copy at %d", expiry, err, ack.Sequence)
				}
			case "session", "daemon":
				letters := sentTo(t, harness.client, item.SourceSession)
				if kind == "daemon" {
					letters = reportsOn(t, harness.client, receiptReports)
				}
				if len(letters) != 1 || letters[0].SourceEventID != item.EventID || !strings.Contains(letters[0].Payload, "too large") {
					t.Fatalf("sender's letters = %+v, want one too-large dead letter for %s", letters, item.EventID)
				}
			}
			t.Logf("headerless %s copy %d ended, holder received its notice, and copy %d followed whole", kind, ack.Sequence, nextAck.Sequence)
		})
	}
}
