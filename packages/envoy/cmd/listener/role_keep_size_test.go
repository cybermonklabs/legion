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
	"github.com/sjawhar/envoy/internal/id"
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
			if len(frames) != 2 || frames[0].Source != "envoy" || frames[1].EventID != next.EventID || frames[1].Payload != next.Payload {
				t.Fatalf("holder's frames = %+v, want a notice of %s followed by %s whole", frames, item.EventID, next.EventID)
			}
			named := item.EventID
			if kind == "dispatch" {
				named = frames[0].EventID
			}
			if frames[0].SourceEventID != named {
				t.Fatalf("holder notice names %q, want %q: a Dispatch copy whose project the private rule cannot read is named by no text of its own", frames[0].SourceEventID, named)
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

func requireTooLargeNotice(t *testing.T, what string, notice contracts.Envelope, eventID string, limit int64) {
	t.Helper()
	var payload relayTooLargePayload
	if err := json.Unmarshal([]byte(notice.Payload), &payload); err != nil || notice.Source != "envoy" || payload.Reason != "too_large" ||
		payload.EventID != eventID || payload.MaxPayload != limit || payload.FrameSize <= limit {
		t.Fatalf("%s = %+v, payload = %+v (%v), want a notice that %s took more than the limit of %d bytes", what, notice, payload, err, eventID, limit)
	}
}

func TestAHandoverStoreTooLargeOnlyForTheSuccessorsIDReachesItAsANoticeAndTheNextCopyFollows(t *testing.T) {
	t.Parallel()
	const limit = 8 << 10
	const role, previous = "handover-size", "ses_handover_size_old"
	successor := "ses_handover_size_new_" + strings.Repeat("n", 200)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithMaxPayloadCap(limit)))
	ctx := testwait.Context(t)
	cfg := harness.config
	cfg.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, previous, successor)
	if _, _, err := harness.registry.SetRole(successor, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim the role for the successor: %v", err)
	}
	origin := "notifications.agent.ACME." + previous
	large := listenerTestEnvelope(origin, contracts.AgentSendDedupeKey(previous, id.New()))
	large.Payload = "x"
	handedBytes := func(to string, header natsgo.Header) int {
		handed := large
		handed.Topic = contracts.LegacyAgentSubject(to)
		handed.DedupeKey = takenFrameDedupeKey(large.DedupeKey, 1)
		header.Set(natsgo.MsgIdHdr, handedOverMsgID(to, large.EventID))
		return bus.MessageBytes(&natsgo.Msg{Header: header, Data: marshalListenerEnvelope(t, handed)})
	}
	large.Payload = strings.Repeat("x", 1+limit+1-handedBytes(successor, natsgo.Header{originWire: {origin}}))
	if bytes := handedBytes(strings.Repeat("o", len(previous)), natsgo.Header{}); bytes > limit {
		t.Fatalf("UNKNOWN: a copy handed to a successor whose id is as long as %s's, with no origin line, takes %d bytes, past the limit of %d", previous, bytes, limit)
	}
	if _, err := harness.client.PublishStoredAck(ctx, origin, large, ""); err != nil {
		t.Fatalf("store the message to %s, which fits the limit on its own subject: %v", previous, err)
	}
	next := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), contracts.AgentSendDedupeKey(previous, id.New()))
	next.PayloadSummary = "the next message to " + previous
	nextAck, err := harness.client.PublishStoredAck(ctx, next.Topic, next, "")
	if err != nil {
		t.Fatalf("store the next message to %s: %v", previous, err)
	}
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if err := harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, previous, successor), record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	records, err := harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the handover record: %v, %v", records, err)
	}

	handed := contracts.LegacyAgentSubject(successor)
	stored := records[0]
	var held []storedEnvelope
	for pass := 1; pass <= 2; pass++ {
		result, err := runTakeoverPass(ctx, cfg, stored)
		if err != nil || result.record.Record.Next != nextAck.Sequence+1 {
			t.Fatalf("handover pass %d = %+v, %v; want the oversized copy ended and the pass past %d", pass, result.record.Record, err, nextAck.Sequence)
		}
		held = storedEnvelopes(t, harness.client, handed)
		if len(held) != 2 {
			t.Fatalf("after handover pass %d the successor's subject holds %d messages, want its notice and the next copy", pass, len(held))
		}
		stored = result.record
		stored.Record.Next, stored.Record.FloorMissed = 0, true
	}
	requireTooLargeNotice(t, "the successor's first message", held[0].item, large.EventID, limit)
	if copied := held[1].item; copied.EventID != next.EventID || copied.PayloadSummary != next.PayloadSummary {
		t.Fatalf("the successor's second message = %+v, want the next message %s whole", copied, next.EventID)
	}
	requireOrigin(t, "the successor's notice", originsOf(t, harness.client, handed, held[0].item.EventID), origin)
}

func TestATakeoverRoleCopyTooLargeOnlyForItsKeepHeadersReachesTheHolderAsANoticeAndTheNextCopyFollows(t *testing.T) {
	t.Parallel()
	const limit = 8 << 10
	const role, previous, holder, sender = "takeover-size", "ses_takeover_size_old", "ses_takeover_size_new", "ses_takeover_size_sender"
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithMaxPayloadCap(limit)))
	ctx := testwait.Context(t)
	cfg := harness.config
	if _, _, err := harness.registry.SetRole(holder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim the role for its new holder: %v", err)
	}
	agent := contracts.LegacyAgentSubject(previous)
	forwardOf := func(summary string) (contracts.Envelope, string) {
		forward := roleForward{item: listenerCopy(role, sender, summary), sessionID: previous, holderEpoch: 1}
		return forward.forwarded(), forward.msgID(agent)
	}
	large, largeID := forwardOf("a role message near the limit")
	large.Payload = "x"
	info, err := harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	seq := info.State.LastSeq + 1
	keptBytes := func(header natsgo.Header) int {
		key := strings.TrimPrefix(large.DedupeKey, contracts.RoleForwardDedupePrefix)
		kept := large
		kept.DedupeKey, kept.HolderEpoch = takenFrameDedupeKey(key, seq), nil
		header.Set(natsgo.MsgIdHdr, takenFrameMsgID(key, role, seq))
		return bus.MessageBytes(&natsgo.Msg{Header: header, Data: marshalListenerEnvelope(t, kept)})
	}
	since := strconv.FormatInt(time.Now().UnixMilli(), 10)
	large.Payload = strings.Repeat("x", 1+limit+1-keptBytes(natsgo.Header{bus.KeptSinceHeader: {since}, originWire: {agent}}))
	if bytes := keptBytes(natsgo.Header{}); bytes > limit {
		t.Fatalf("UNKNOWN: the kept copy with no keep time and no origin line takes %d bytes, past the limit of %d", bytes, limit)
	}
	ack, err := harness.client.PublishStoredAck(ctx, agent, large, largeID)
	if err != nil || ack.Sequence != seq {
		t.Fatalf("store an earlier build's forward to %s, with no origin line, which fits the limit there: %+v, %v; want it at %d", previous, ack, err, seq)
	}
	next, nextID := forwardOf("the next role message")
	nextAck, err := harness.client.PublishStoredAck(ctx, agent, next, nextID)
	if err != nil {
		t.Fatalf("store the next forward to %s: %v", previous, err)
	}
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if err := harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}
	records, err := harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record: %v, %v", records, err)
	}

	stored := records[0]
	for pass := 1; pass <= 2; pass++ {
		result, err := runTakeoverPass(ctx, cfg, stored)
		if err != nil || result.record.Record.Next != nextAck.Sequence+1 {
			t.Fatalf("takeover pass %d = %+v, %v; want the oversized copy ended and the pass past %d", pass, result.record.Record, err, nextAck.Sequence)
		}
		stored = result.record
		stored.Record.Next, stored.Record.FloorMissed = 0, true
	}
	notices := sentTo(t, harness.client, holder)
	if len(notices) != 1 {
		t.Fatalf("the holder's subject holds %d messages after two passes, want its one notice", len(notices))
	}
	requireTooLargeNotice(t, "the holder's notice", notices[0], large.EventID, limit)
	requireOrigin(t, "the holder's notice", originsOf(t, harness.client, contracts.LegacyAgentSubject(holder), notices[0].EventID), agent)
	letters := sentTo(t, harness.client, sender)
	if len(letters) != 1 || letters[0].Source != "envoy" || letters[0].SourceEventID != large.EventID {
		t.Fatalf("the sender's letters = %+v, want one dead letter for %s", letters, large.EventID)
	}
	kept := storedEnvelopes(t, harness.client, bus.KeptRoleSubject(role))
	if len(kept) != 1 || kept[0].item.EventID != next.EventID {
		t.Fatalf("the kept lane holds %+v, want the next copy alone", kept)
	}

	head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: role})
	if err != nil {
		t.Fatal(err)
	}
	entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
	if result, err := walkKeptRole(ctx, cfg, keptLane{role: role}, holder, entry, head, time.Now, reportsInline); err != nil || result.end != roleKeepLaneDrained {
		t.Fatalf("drain of the kept lane = %+v, %v, want the next copy forwarded", result, err)
	}
	frames := sentTo(t, harness.client, holder)
	if len(frames) != 2 || frames[1].EventID != next.EventID || frames[1].PayloadSummary != next.PayloadSummary {
		t.Fatalf("the holder's messages = %+v, want its notice and then the next copy %s whole", frames, next.EventID)
	}
}

func TestARelayCopyTooLargeOnlyForItsKeepHeadersReachesTheHolderAsANoticeAndTheNextFrameFollows(t *testing.T) {
	t.Parallel()
	const limit = 8 << 10
	const role, former, holder, sender = "relay-copy-size", "ses_relay_copy_size_old", "ses_relay_copy_size_new", "ses_relay_copy_size_sender"
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithMaxPayloadCap(limit)))
	ctx := testwait.Context(t)
	cfg := harness.config
	if _, _, err := harness.registry.SetRole(holder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim the role for its holder: %v", err)
	}
	agent := contracts.LegacyAgentSubject(former)
	forwardOf := func(summary string) (contracts.Envelope, string) {
		forward := roleForward{item: listenerCopy(role, sender, summary), sessionID: former, holderEpoch: 1}
		return forward.forwarded(), forward.msgID(agent)
	}
	large, largeID := forwardOf("a role frame near the limit")
	large.Payload = "x"
	info, err := harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	seq := info.State.LastSeq + 1
	keptBytes := func(header natsgo.Header) int {
		key := strings.TrimPrefix(large.DedupeKey, contracts.RoleForwardDedupePrefix)
		kept := large
		kept.DedupeKey, kept.HolderEpoch = takenFrameDedupeKey(key, seq), nil
		header.Set(natsgo.MsgIdHdr, takenFrameMsgID(key, role, seq))
		return bus.MessageBytes(&natsgo.Msg{Header: header, Data: marshalListenerEnvelope(t, kept)})
	}
	since := strconv.FormatInt(time.Now().UnixMilli(), 10)
	large.Payload = strings.Repeat("x", 1+limit+1-keptBytes(natsgo.Header{bus.KeptSinceHeader: {since}, originWire: {agent}}))
	if bytes := keptBytes(natsgo.Header{}); bytes > limit {
		t.Fatalf("UNKNOWN: the kept copy with no keep time and no origin line takes %d bytes, past the limit of %d", bytes, limit)
	}
	ack, err := harness.client.PublishStoredAck(ctx, agent, large, largeID)
	if err != nil || ack.Sequence != seq {
		t.Fatalf("store an earlier build's forward to %s, with no origin line, which fits the limit there: %+v, %v; want it at %d", former, ack, err, seq)
	}
	next, nextID := forwardOf("the next role frame")
	nextAck, err := harness.client.PublishStoredAck(ctx, agent, next, nextID)
	if err != nil {
		t.Fatalf("store the next forward to %s: %v", former, err)
	}

	relays := &sessionRelays{cfg: cfg, logger: cfg.logger}
	for _, at := range []uint64{ack.Sequence, nextAck.Sequence} {
		raw, err := harness.client.JS().GetMsg(bus.Stream, at)
		if err != nil {
			t.Fatalf("read the frame at %d: %v", at, err)
		}
		acker := &countingAcker{}
		msg := bus.SessionMessage{Subject: raw.Subject, Header: raw.Header, Data: raw.Data, StreamSeq: at, Delivered: 1, StoredAt: raw.Time, SessionAcker: acker}
		if result := relays.takeOverFrame(ctx, former, msg, nil); !result.handled || !result.ended || acker.acks.Load() != 1 || acker.naks.Load() != 0 {
			t.Fatalf("the relay's take-over of the frame at %d = %+v with %d acks and %d naks, want it copied away and acknowledged once", at, result, acker.acks.Load(), acker.naks.Load())
		}
	}
	awaitKeptHandoversIdle(t, &cfg, role)
	letters := sentTo(t, harness.client, sender)
	if len(letters) != 1 || letters[0].Source != "envoy" || letters[0].SourceEventID != large.EventID {
		t.Fatalf("the sender's letters = %+v, want one dead letter for %s", letters, large.EventID)
	}
	kept := storedEnvelopes(t, harness.client, bus.KeptRoleSubject(role))
	if len(kept) != 1 || kept[0].item.EventID != next.EventID {
		t.Fatalf("the kept lane holds %+v, want the next frame's copy alone", kept)
	}
	head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: role})
	if err != nil {
		t.Fatal(err)
	}
	entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
	if result, err := walkKeptRole(ctx, cfg, keptLane{role: role}, holder, entry, head, time.Now, reportsInline); err != nil || result.end != roleKeepLaneDrained {
		t.Fatalf("drain of the kept lane = %+v, %v, want the next frame's copy forwarded", result, err)
	}
	frames := sentTo(t, harness.client, holder)
	if len(frames) != 2 || frames[1].EventID != next.EventID || frames[1].PayloadSummary != next.PayloadSummary {
		t.Fatalf("the holder's messages = %+v, want the notice and then the next frame %s whole", frames, next.EventID)
	}
	requireTooLargeNotice(t, "the holder's first message", frames[0], large.EventID, limit)
	requireOrigin(t, "the holder's notice", originsOf(t, harness.client, contracts.LegacyAgentSubject(holder), frames[0].EventID), agent)
}

func TestARoleLaneMessageTooLargeToKeepOnlyForItsOriginReachesTheNextHolderAsANoticeAndTheNextCopyFollows(t *testing.T) {
	t.Parallel()
	const limit = 8 << 10
	const role, holder, sender = "lane-keep-size", "ses_lane_keep_size_holder", "ses_lane_keep_size_sender"
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithMaxPayloadCap(limit)))
	ctx := testwait.Context(t)
	cfg := harness.config
	origin := contracts.RoleTopicPrefix + role
	large := listenerCopy(role, sender, "a role-lane message near the limit")
	large.Payload = "x"
	keptBytes := func(header natsgo.Header) int {
		header.Set(natsgo.MsgIdHdr, bus.KeptMsgID(bus.MsgIDKey(large).String(), role))
		return bus.MessageBytes(&natsgo.Msg{Header: header, Data: marshalListenerEnvelope(t, large)})
	}
	large.Payload = strings.Repeat("x", 1+limit+1-keptBytes(natsgo.Header{originWire: {origin}}))
	if bytes := keptBytes(natsgo.Header{}); bytes > limit {
		t.Fatalf("UNKNOWN: the kept copy with no origin line takes %d bytes, past the limit of %d", bytes, limit)
	}
	for range 2 {
		if !keepRoleLaneMessage(cfg, role, large, origin, roleKeptUnclaimed, "") {
			t.Fatalf("the keep of a message too large to keep whole for the unheld role failed; the listener log says why:\n%s", harness.logs.String())
		}
	}
	next := listenerCopy(role, sender, "the next role-lane message")
	if !keepRoleLaneMessage(cfg, role, next, origin, roleKeptUnclaimed, "") {
		t.Fatalf("the keep of the next message failed; the listener log says why:\n%s", harness.logs.String())
	}
	awaitKeptHandoversIdle(t, &cfg, role)
	kept := storedEnvelopes(t, harness.client, bus.KeptRoleSubject(role))
	if len(kept) != 2 || kept[1].item.EventID != next.EventID {
		t.Fatalf("the kept lane holds %+v, want one notice of %s and then the next copy", kept, large.EventID)
	}
	requireTooLargeNotice(t, "the kept lane's first copy", kept[0].item, large.EventID, limit)
	letters := sentTo(t, harness.client, sender)
	if len(letters) != 1 || letters[0].Source != "envoy" || letters[0].SourceEventID != large.EventID {
		t.Fatalf("the sender's letters = %+v, want one dead letter for %s", letters, large.EventID)
	}

	if _, _, err := harness.registry.SetRole(holder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim the role for its next holder: %v", err)
	}
	head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: role})
	if err != nil {
		t.Fatal(err)
	}
	entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
	if result, err := walkKeptRole(ctx, cfg, keptLane{role: role}, holder, entry, head, time.Now, reportsInline); err != nil || result.end != roleKeepLaneDrained {
		t.Fatalf("drain of the kept lane = %+v, %v, want the notice and the next copy forwarded", result, err)
	}
	frames := sentTo(t, harness.client, holder)
	if len(frames) != 2 || frames[1].EventID != next.EventID || frames[1].PayloadSummary != next.PayloadSummary {
		t.Fatalf("the holder's messages = %+v, want the notice and then the next copy %s whole", frames, next.EventID)
	}
	requireTooLargeNotice(t, "the holder's first message", frames[0], large.EventID, limit)
	requireOrigin(t, "the holder's notice", originsOf(t, harness.client, contracts.LegacyAgentSubject(holder), frames[0].EventID), origin)
}

func TestAKeptTooLargeNoticeOfAPrivateDispatchEventCarriesNoneOfItsTexts(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"INFRA", "PRIV"} {
		t.Run(project, func(t *testing.T) {
			t.Parallel()
			const role, holder, secret = "kept-notice-scope", "ses_kept_notice_scope", "PRIV-SECRET the private comment's summary"
			rig := newGateRig(t)
			private := newPrivateProjects(nil, nil)
			private.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: private.now(), known: true})
			rig.relays.private = private
			rig.relays.privateWithheld = newPrivateWithheldCounter(rig.harness.metrics)
			ctx := testwait.Context(t)
			client := rig.harness.client
			origin := contracts.RoleTopicPrefix + role
			privateComment := func(body string) contracts.Envelope {
				var item contracts.Envelope
				if err := json.Unmarshal(routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", body)), origin, ""), &item); err != nil {
					t.Fatal(err)
				}
				item.EventID, item.DedupeKey, item.PayloadSummary = "dispatch-kept-notice-scope", "dispatch-kept-notice-scope", secret
				return item
			}
			storedBytes := func(item contracts.Envelope) int {
				header := natsgo.Header{natsgo.MsgIdHdr: {bus.KeptMsgID(item.DedupeKey, role)}, originWire: {origin}}
				return bus.MessageBytes(&natsgo.Msg{Header: header, Data: marshalListenerEnvelope(t, item)})
			}
			large := privateComment(strings.Repeat("s", 1+int(client.PayloadLimit())-storedBytes(privateComment("s"))))
			keep := bus.ForwardKeep(origin, bus.Keep{})
			if _, err := client.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(role), large, bus.KeptMsgID(large.DedupeKey, role), keep); err != nil {
				t.Fatalf("keep the private comment at the limit: %v", err)
			}
			next := listenerCopy(role, "", "a public message after the private comment")
			if _, err := client.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(role), next, bus.KeptMsgID(next.DedupeKey, role), keep); err != nil {
				t.Fatalf("keep the public message: %v", err)
			}
			standIn := startCopiesStandIn(t, rig.url, holder, answerDone)
			token := rig.personPodToken(holder, gatePerson, project)
			rig.registerOn(t, token, holder)
			if recorder := rig.postOn(t, token, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+role+`"}`); recorder.Code != http.StatusOK {
				t.Fatalf("%s claims %s: status %d %s; want 200", holder, role, recorder.Code, recorder.Body.String())
			}
			frames := receiveFrames(t, standIn, 2)
			notice, after := frames[0], frames[1]
			var payload relayTooLargePayload
			if err := json.Unmarshal([]byte(notice.item.Payload), &payload); err != nil || notice.item.Source != "envoy" || payload.Reason != "too_large" {
				t.Fatalf("the %s holder's first frame = %+v (%v), want the notice of the private comment too large to forward", project, notice.item, err)
			}
			if strings.Contains(string(notice.msg.Data), secret) || strings.Contains(string(notice.msg.Data), large.EventID) {
				t.Fatalf("the %s holder's notice carries the private comment's summary or event id: %s", project, notice.msg.Data)
			}
			if after.item.EventID != next.EventID {
				t.Fatalf("the %s holder's second frame = %+v, want the public message %s", project, after.item, next.EventID)
			}
		})
	}
}
