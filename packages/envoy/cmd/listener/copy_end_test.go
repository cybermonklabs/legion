package main

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
)

const copyEndPrevious = "ses_copy_end_previous"

type copyEndTaken struct {
	rig       *copyEndRig
	cfg       listenerDeliveryHandlerConfig
	role      string
	input     contracts.Envelope
	nextEvent string
	after     uint64
}

func takenCopyBytes(t *testing.T, role string, seq uint64, forward contracts.Envelope, withOrigin bool, origin string) int {
	t.Helper()
	key := strings.TrimPrefix(forward.DedupeKey, contracts.RoleForwardDedupePrefix)
	kept := forward
	kept.DedupeKey, kept.HolderEpoch = takenFrameDedupeKey(key, seq), nil
	header := natsgo.Header{natsgo.MsgIdHdr: {takenFrameMsgID(key, role, seq)}, bus.KeptSinceHeader: {strconv.FormatInt(time.Now().UnixMilli(), 10)}}
	if withOrigin {
		originHeader(header, origin)
	}
	return storedBytes(header, marshalListenerEnvelope(t, kept))
}

func newCopyEndTaken(t *testing.T, in copyEndInput, input contracts.Envelope, held, handover bool) copyEndTaken {
	t.Helper()
	rig := newCopyEndRig(t)
	ctx := testwait.Context(t)
	role, _ := roleOfLaneTopic(input.Topic)
	cfg := rig.cfg
	if handover {
		cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
		registerScoped(t, cfg.known, "person:ada@example.com", nil, copyEndPrevious, copyEndHolder)
	}
	if held {
		if _, _, err := rig.harness.registry.SetRole(copyEndHolder, cfg.machineID, role, false); err != nil {
			t.Fatalf("claim %s for its holder: %v", role, err)
		}
	}
	agent := contracts.LegacyAgentSubject(copyEndPrevious)
	forwardOf := func(item contracts.Envelope) (contracts.Envelope, string) {
		handed := roleForward{item: item, sessionID: copyEndPrevious, holderEpoch: 1}
		return handed.forwarded(), handed.msgID(agent)
	}
	seq := rig.nextSeq(t)
	sized := in.size(t, input, func(item contracts.Envelope) int {
		forward, _ := forwardOf(item)
		return takenCopyBytes(t, role, seq, forward, true, agent)
	}, func(item contracts.Envelope) int {
		forward, _ := forwardOf(item)
		return takenCopyBytes(t, role, seq, forward, false, agent)
	})
	body, msgID := forwardOf(sized)
	if got := rig.store(t, agent, body, msgID, bus.Keep{}); got != seq {
		t.Fatalf("the input landed at %d, want %d", got, seq)
	}
	next := listenerCopy(role, sized.SourceSession, "the next copy")
	next.Source = sized.Source
	nextBody, nextID := forwardOf(next)
	after := rig.store(t, agent, nextBody, nextID, bus.Keep{})
	record := bus.TakeoverRecord{Role: role, Previous: copyEndPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	var err error
	if handover {
		err = rig.harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, copyEndPrevious, copyEndHolder), record)
	} else {
		err = rig.harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, copyEndPrevious, id.New()), record)
	}
	if err != nil {
		t.Fatalf("write the record: %v", err)
	}
	return copyEndTaken{rig: rig, cfg: cfg, role: role, input: sized, nextEvent: next.EventID, after: after}
}

func (c copyEndTaken) pass(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	records, err := c.rig.harness.client.TakeoverRecords(ctx, c.role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the record of %s: %v, %v", c.role, records, err)
	}
	result, err := runTakeoverPass(ctx, c.cfg, records[0])
	if err != nil || result.record.Record.Next != c.after+1 {
		t.Fatalf("the pass = %+v, %v; want the input ended and the pass past the next copy at %d", result.record.Record, err, c.after)
	}
	awaitKeptHandoversIdle(t, &c.cfg, c.role)
}

func (c copyEndTaken) read(t *testing.T, reader string) {
	t.Helper()
	if reader == "the takeover pass" {
		c.pass(t)
		return
	}
	if result, acks := c.takeOver(t); !result.handled || !result.ended || acks != 1 {
		t.Fatalf("the relay's take-over of the frame = %+v with %d acks, want it handled and acknowledged once", result, acks)
	}
}

func (c copyEndTaken) takeOver(t *testing.T) (roleFrameResult, int64) {
	t.Helper()
	seq := c.after - 1
	raw, err := c.rig.harness.client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the frame at %d: %v", seq, err)
	}
	acker := &countingAcker{}
	msg := bus.SessionMessage{Subject: raw.Subject, Header: raw.Header, Data: raw.Data, StreamSeq: seq, Delivered: 1, StoredAt: raw.Time, SessionAcker: acker}
	relays := &sessionRelays{cfg: c.cfg, logger: c.cfg.logger}
	result := relays.takeOverFrame(testwait.Context(t), copyEndPrevious, msg, nil)
	return result, int64(acker.acks.Load())
}

func unmarked(kept []storedEnvelope) []storedEnvelope {
	return slices.DeleteFunc(kept, func(stored storedEnvelope) bool {
		return strings.HasPrefix(stored.item.DedupeKey, withdrawnFrameKeyPrefix)
	})
}

func (c copyEndTaken) requireNextKeptAlone(t *testing.T) {
	t.Helper()
	kept := unmarked(storedEnvelopes(t, c.rig.harness.client, bus.KeptRoleSubject(c.role)))
	if len(kept) != 1 || kept[0].item.EventID != c.nextEvent {
		t.Fatalf("role %s's kept lane holds %v, want the next copy alone", c.role, eventsOf(kept))
	}
}

func copyEndTakenRow(held, handover bool) func(t *testing.T, in copyEndInput) {
	return func(t *testing.T, in copyEndInput) {
		taken := newCopyEndTaken(t, in, listenerCopy("copy-end-taken", copyEndSender, "the input"), held, handover)
		taken.pass(t)
		requireLanded(t, "the takeover copy", in, taken.input, taken.nextEvent, storedEnvelopes(t, taken.rig.harness.client, bus.KeptRoleSubject(taken.role)))
		taken.rig.requireTakenEnd(t, "the takeover copy", copyEndSender, taken.input, in)
		requireNoHolderNotice(t, taken.rig.harness.client, "the takeover copy", contracts.LegacyAgentSubject(copyEndHolder))
	}
}

func requireLanded(t *testing.T, what string, in copyEndInput, input contracts.Envelope, next string, landed []storedEnvelope) {
	t.Helper()
	want := []string{next}
	if in.reason == "" {
		want = []string{input.EventID, next}
	}
	landed = unmarked(landed)
	if events := eventsOf(landed); !slices.Equal(events, want) || (in.reason == "" && landed[0].item.Payload != input.Payload) {
		t.Fatalf("%s: %v landed, want %v, a copy at the max whole", what, events, want)
	}
}

func copyEndRelayRow(t *testing.T, in copyEndInput) {
	rig := newCopyEndRig(t)
	ctx := testwait.Context(t)
	const role = "copy-end-relay"
	if _, _, err := rig.harness.registry.SetRole(copyEndHolder, rig.cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s: %v", role, err)
	}
	agent := contracts.LegacyAgentSubject(copyEndPrevious)
	forwardOf := func(item contracts.Envelope) (contracts.Envelope, string) {
		handed := roleForward{item: item, sessionID: copyEndPrevious, holderEpoch: 1}
		return handed.forwarded(), handed.msgID(agent)
	}
	seq := rig.nextSeq(t)
	input := in.size(t, listenerCopy(role, copyEndSender, "the input"), func(item contracts.Envelope) int {
		forward, _ := forwardOf(item)
		return takenCopyBytes(t, role, seq, forward, true, agent)
	}, func(item contracts.Envelope) int {
		forward, _ := forwardOf(item)
		return takenCopyBytes(t, role, seq, forward, false, agent)
	})
	body, msgID := forwardOf(input)
	rig.store(t, agent, body, msgID, bus.Keep{})
	next := listenerCopy(role, copyEndSender, "the next frame")
	nextBody, nextID := forwardOf(next)
	after := rig.store(t, agent, nextBody, nextID, bus.Keep{})
	relays := &sessionRelays{cfg: rig.cfg, logger: rig.cfg.logger}
	for _, at := range []uint64{seq, after} {
		raw, err := rig.harness.client.JS().GetMsg(bus.Stream, at)
		if err != nil {
			t.Fatalf("read the frame at %d: %v", at, err)
		}
		acker := &countingAcker{}
		msg := bus.SessionMessage{Subject: raw.Subject, Header: raw.Header, Data: raw.Data, StreamSeq: at, Delivered: 1, StoredAt: raw.Time, SessionAcker: acker}
		if result := relays.takeOverFrame(ctx, copyEndPrevious, msg, nil); !result.handled || !result.ended || acker.acks.Load() != 1 {
			t.Fatalf("the relay's take-over of the frame at %d = %+v with %d acks, want it handled and acknowledged once", at, result, acker.acks.Load())
		}
	}
	awaitKeptHandoversIdle(t, &rig.cfg, role)
	if lines := linesIn(rig.harness.logs.String(), relayCopyLine, map[string]any{"stream_seq": float64(seq)}); (len(lines) == 1) != (in.reason == "") {
		t.Fatalf("the relay logged %v for the input's frame, want its copy line only where the copy stored", lines)
	}
	requireLanded(t, "the relay's role copy", in, input, next.EventID, storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)))
	rig.requireTakenEnd(t, "the relay's role copy", copyEndSender, input, in)
	requireNoHolderNotice(t, rig.harness.client, "the relay's role copy", contracts.LegacyAgentSubject(copyEndHolder))
}

func copyEndHandedBytes(t *testing.T, successor string, seq uint64, withOrigin bool) func(contracts.Envelope) int {
	return func(item contracts.Envelope) int {
		handed := item
		handed.Topic = contracts.LegacyAgentSubject(successor)
		handed.DedupeKey = takenFrameDedupeKey(item.DedupeKey, seq)
		header := natsgo.Header{natsgo.MsgIdHdr: {handedOverMsgID(successor, item.EventID)}}
		if withOrigin {
			originHeader(header, contracts.LegacyAgentSubject(copyEndPrevious))
		}
		return storedBytes(header, marshalListenerEnvelope(t, handed))
	}
}

func copyEndDirect(t *testing.T, in copyEndInput, input contracts.Envelope, successor string) (*copyEndRig, contracts.Envelope, contracts.Envelope) {
	t.Helper()
	rig := newCopyEndRig(t)
	ctx := testwait.Context(t)
	const role = "copy-end-handed"
	cfg := rig.cfg
	cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, copyEndPrevious, successor)
	if _, _, err := rig.harness.registry.SetRole(successor, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s for the successor: %v", role, err)
	}
	agent := contracts.LegacyAgentSubject(copyEndPrevious)
	seq := rig.nextSeq(t)
	input.Topic = agent
	input = in.size(t, input, copyEndHandedBytes(t, successor, seq, true), copyEndHandedBytes(t, successor, seq, false))
	if got := rig.store(t, agent, input, "", bus.Keep{}); got != seq {
		t.Fatalf("the input landed at %d, want %d", got, seq)
	}
	next := listenerTestEnvelope(agent, contracts.AgentSendDedupeKey(copyEndPrevious, id.New()))
	next.SourceSession, next.PayloadSummary = copyEndSender, "the next direct message"
	after := rig.store(t, agent, next, "", bus.Keep{})
	record := bus.TakeoverRecord{Role: role, Previous: copyEndPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if err := rig.harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, copyEndPrevious, successor), record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	records, err := rig.harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the handover record: %v, %v", records, err)
	}
	result, err := runTakeoverPass(ctx, cfg, records[0])
	if err != nil || result.record.Record.Next != after+1 {
		t.Fatalf("the hand-over pass = %+v, %v; want the pass past the next message at %d", result.record.Record, err, after)
	}
	requireLanded(t, "the hand-over's direct copy", in, input, next.EventID, storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(successor)))
	handedOver := float64(1)
	if in.reason == "" {
		handedOver = 2
	}
	if lines := linesIn(rig.harness.logs.String(), handoverPassLine, nil); len(lines) != 1 || lines[0]["handed_over"] != handedOver {
		t.Fatalf("the hand-over pass logged %v, want one line that counts %v messages handed over", lines, handedOver)
	}
	return rig, input, next
}

func copyEndDirectRow(t *testing.T, in copyEndInput) {
	input := listenerTestEnvelope("", contracts.AgentSendDedupeKey(copyEndPrevious, id.New()))
	input.SourceSession = copyEndSender
	rig, input, _ := copyEndDirect(t, in, input, copyEndHolder)
	rig.requireEnd(t, "the hand-over's direct copy", copyEndSender, input, in)
	requireNoHolderNotice(t, rig.harness.client, "the hand-over's direct copy", contracts.LegacyAgentSubject(copyEndHolder))
}

func copyEndStaleRow(t *testing.T, in copyEndInput) {
	rig := newCopyEndRig(t)
	const role = "copy-end-stale"
	topic, agent := contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(copyEndHolder)
	claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
	_, epoch, err := readRoleClaimHolder(testwait.Context(t), rig.cfg, role)
	if err != nil {
		t.Fatal(err)
	}
	forwardBytes := func(withOrigin bool) func(contracts.Envelope) int {
		return func(item contracts.Envelope) int {
			handed := roleForward{item: item, sessionID: copyEndHolder, holderEpoch: epoch}
			header := natsgo.Header{natsgo.MsgIdHdr: {handed.msgID(agent)}}
			if withOrigin {
				originHeader(header, topic)
			}
			return storedBytes(header, marshalListenerEnvelope(t, handed.forwarded()))
		}
	}
	input := in.size(t, listenerCopy(role, copyEndSender, "the input"), forwardBytes(true), forwardBytes(false))
	next := listenerCopy(role, copyEndSender, "the next copy")
	forwarder := newRoleForwarder(rig.cfg)
	for _, item := range []contracts.Envelope{input, next} {
		forward, ok := resolveRoleForward(rig.cfg, item, topic)
		if !ok {
			t.Fatal("the role's live holder was not resolved")
		}
		forward.resolvedAt = rig.cfg.now().Add(-roles.ForwardFenceAge)
		forwarder.enqueue(forward)
	}
	if !forwarder.wait(testwait.Context(t)) {
		t.Fatal("the refreshed forwards did not settle")
	}
	requireLanded(t, "the stale forward's refresh", in, input, next.EventID, storedEnvelopes(t, rig.harness.client, agent))
	rig.requireEnd(t, "the stale forward's refresh", copyEndSender, input, in)
	requireNoHolderNotice(t, rig.harness.client, "the stale forward's refresh", agent)
}

type copyEndLateLane struct {
	rig                  *copyEndRig
	lane                 keptLane
	input, current, next contracts.Envelope
}

func newCopyEndLateLane(t *testing.T, in copyEndInput, input contracts.Envelope, currentPast bool, change func(cfg *listenerDeliveryHandlerConfig)) copyEndLateLane {
	t.Helper()
	rig := newCopyEndRig(t)
	if change != nil {
		cfg := rig.cfg
		change(&cfg)
		rig.cfg = wireTestRoleForwarder(t, cfg)
	}
	ctx := testwait.Context(t)
	role, _ := roleOfLaneTopic(input.Topic)
	claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
	_, epoch, err := readRoleClaimHolder(ctx, rig.cfg, role)
	if err != nil {
		t.Fatal(err)
	}
	lane, agent := bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(copyEndHolder)
	handed := func(item contracts.Envelope) roleForward {
		return roleForward{item: item, sessionID: copyEndHolder, holderEpoch: epoch}
	}
	late := func(item contracts.Envelope) contracts.Envelope {
		frame := handed(item).forwarded()
		frame.IssuedAt -= (2 * time.Hour).Milliseconds()
		return frame
	}
	seq := rig.nextSeq(t)
	input = in.size(t, input, func(item contracts.Envelope) int {
		return takenCopyBytes(t, role, seq, late(item), true, agent)
	}, func(item contracts.Envelope) int {
		return takenCopyBytes(t, role, seq, late(item), false, agent)
	})
	if got := rig.store(t, agent, late(input), handed(input).msgID(agent), bus.Keep{}); got != seq {
		t.Fatalf("the late frame landed at %d, want %d", got, seq)
	}
	current := input
	current.Payload = ""
	if currentPast {
		at := time.Now().UnixMilli()
		current = sized(t, current, copyEndCap, func(item contracts.Envelope) int {
			forward := handed(item).forwarded()
			forward.KeptAt = &at
			header := natsgo.Header{natsgo.MsgIdHdr: {handed(item).msgID(agent)}, bus.KeptSinceHeader: {strconv.FormatInt(at, 10)}}
			return storedBytes(originHeader(header, lane), marshalListenerEnvelope(t, forward))
		})
	}
	rig.store(t, lane, current, bus.KeptMsgID(bus.MsgIDKey(current).String(), role), bus.Keep{})
	next := listenerCopy(role, input.SourceSession, "the next copy")
	next.Source = input.Source
	rig.store(t, lane, next, bus.KeptMsgID(bus.MsgIDKey(next).String(), role), bus.Keep{})
	release, held := rig.cfg.roleKeepDrains.hold(ctx, role)
	if !held {
		t.Fatalf("take role %s's drain guard", role)
	}
	t.Cleanup(release)
	return copyEndLateLane{rig: rig, lane: keptLane{role: role}, input: input, current: current, next: next}
}

func (l copyEndLateLane) walk(t *testing.T, now func() time.Time) (roleKeepDrainResult, error) {
	t.Helper()
	ctx := testwait.Context(t)
	head, err := readKeptLaneHead(ctx, l.rig.harness.client, l.lane)
	if err != nil {
		t.Fatal(err)
	}
	return walkKeptRole(ctx, l.rig.cfg, l.lane, copyEndHolder, copyEndLive, head, now, reportsInline)
}

func copyEndLateFrame(t *testing.T, in copyEndInput, input contracts.Envelope, currentPast bool) (*copyEndRig, contracts.Envelope, contracts.Envelope, contracts.Envelope) {
	t.Helper()
	late := newCopyEndLateLane(t, in, input, currentPast, nil)
	if result, err := late.walk(t, time.Now); err != nil || result.end != roleKeepLaneDrained {
		t.Fatalf("the walk past the late frame = %+v, %v; want the lane drained", result, err)
	}
	return late.rig, late.input, late.current, late.next
}

func copyEndLateFrameRow(t *testing.T, in copyEndInput) {
	rig, input, current, next := copyEndLateFrame(t, in, listenerCopy("copy-end-late", copyEndSender, "the input"), false)
	agent := contracts.LegacyAgentSubject(copyEndHolder)
	sent := storedEnvelopes(t, rig.harness.client, agent)
	if in.reason == "" {
		if len(sent) != 2 || sent[1].item.EventID != next.EventID {
			t.Fatalf("the holder's subject holds %v, want the late frame, which stands, and the next copy", eventsOf(sent))
		}
		kept := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject("copy-end-late"))
		if last := kept[len(kept)-1]; last.item.EventID != input.EventID || last.item.Payload != input.Payload {
			t.Fatalf("the kept lane holds %v, want the late frame's takeover copy at the max last, whole", eventsOf(kept))
		}
		if got := rig.count(t, `test_role_kept_copy_superseded{reason="origin_too_large"}`) + rig.count(t, `test_role_kept_copy_superseded{reason="too_large"}`); got != 0 {
			t.Fatalf("the late frame's takeover copy at the max counts %d under envoy_role_kept_copy_superseded_total, want none", got)
		}
		return
	}
	if events := eventsOf(sent); len(sent) != 3 || sent[1].item.EventID != current.EventID || sent[1].item.Payload != "" || sent[2].item.EventID != next.EventID {
		t.Fatalf("the holder's subject holds %v, want the late frame, the current copy forwarded past it and the next copy", events)
	}
	rig.requireSuperseded(t, "the late frame's takeover copy", copyEndSender, input, in.reason)
	requireNoHolderNotice(t, rig.harness.client, "the late frame's takeover copy", agent)
}

func copyEndLateFrameCurrentPastRow(t *testing.T, in copyEndInput) {
	rig, input, _, next := copyEndLateFrame(t, in, listenerCopy("copy-end-late-past", copyEndSender, "the input"), true)
	agent := contracts.LegacyAgentSubject(copyEndHolder)
	if sent := storedEnvelopes(t, rig.harness.client, agent); len(sent) != 2 || sent[1].item.EventID != next.EventID {
		t.Fatalf("the holder's subject holds %v, want the late frame and the next copy", eventsOf(sent))
	}
	if got := rig.count(t, `test_role_kept_copy_superseded{reason="`+in.reason+`"}`); got != 1 {
		t.Fatalf("the late frame's takeover copy counts %d under envoy_role_kept_copy_superseded_total, want 1", got)
	}
	rig.requireDeadLetter(t, "the current copy past the max under the late frame's key", copyEndSender, input, "origin_too_large")
	if letter := sentTo(t, rig.harness.client, copyEndSender)[0]; !strings.Contains(letter.Payload, "may have reached a holder") {
		t.Fatalf("the dead letter reads %q beside a whole late frame on the holder's subject, want it to say that a holder may have the message", letter.Payload)
	}
	requireNoHolderNotice(t, rig.harness.client, "the late frame's takeover copy", agent)
}

type copyEndLane struct {
	rig   *copyEndRig
	lane  keptLane
	input contracts.Envelope
	next  contracts.Envelope
}

func newCopyEndLane(t *testing.T, rig *copyEndRig, in copyEndInput, input contracts.Envelope, lane string, keep bus.Keep) copyEndLane {
	t.Helper()
	ctx := testwait.Context(t)
	role, _ := roleOfLaneTopic(input.Topic)
	claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
	_, epoch, err := readRoleClaimHolder(ctx, rig.cfg, role)
	if err != nil {
		t.Fatal(err)
	}
	agent := contracts.LegacyAgentSubject(copyEndHolder)
	seq := rig.nextSeq(t)
	at := time.Now()
	forwardBytes := func(withOrigin bool) func(contracts.Envelope) int {
		return func(item contracts.Envelope) int {
			handed := roleForward{item: item, sessionID: copyEndHolder, holderEpoch: epoch}
			forward := handed.forwarded()
			keptAt := at.UnixMilli()
			forward.KeptAt = &keptAt
			header := natsgo.Header{natsgo.MsgIdHdr: {handed.msgID(agent)}, bus.KeptSinceHeader: {strconv.FormatInt(keptAt, 10)}}
			if keep.For > 0 {
				header.Set(bus.KeptKeepForHeader, keep.For.String())
				header.Set(bus.KeptKeepKeyHeader, keep.Key)
			}
			if withOrigin {
				originHeader(header, lane)
			}
			return storedBytes(header, marshalListenerEnvelope(t, forward))
		}
	}
	input = in.size(t, input, forwardBytes(true), forwardBytes(false))
	if got := rig.store(t, lane, input, bus.KeptMsgID(bus.MsgIDKey(input).String(), role), keep); got != seq {
		t.Fatalf("the input landed at %d, want %d", got, seq)
	}
	next := listenerCopy(role, input.SourceSession, "the next copy")
	next.Source = input.Source
	rig.store(t, lane, next, bus.KeptMsgID(bus.MsgIDKey(next).String(), role), keep)
	return copyEndLane{rig: rig, lane: keptLane{role: role, keepFor: keep.For}, input: input, next: next}
}

func (l copyEndLane) walk(t *testing.T, now func() time.Time) (roleKeepDrainResult, error) {
	t.Helper()
	ctx := testwait.Context(t)
	head, err := readKeptLaneHead(ctx, l.rig.harness.client, l.lane)
	if err != nil {
		t.Fatal(err)
	}
	return walkKeptRole(ctx, l.rig.cfg, l.lane, copyEndHolder, copyEndLive, head, now, reportsInline)
}

func copyEndDrain(t *testing.T, in copyEndInput, input contracts.Envelope, lane string, keep bus.Keep) (*copyEndRig, contracts.Envelope, contracts.Envelope) {
	t.Helper()
	rig := newCopyEndRig(t)
	kept := newCopyEndLane(t, rig, in, input, lane, keep)
	result, err := kept.walk(t, time.Now)
	ended, forwarded := 1, 1
	if in.reason == "" {
		ended, forwarded = 0, 2
	}
	if err != nil || result.end != roleKeepLaneDrained || result.ended != ended || result.forwarded != forwarded {
		t.Fatalf("the walk = %+v, %v; want %d ended and %d forwarded", result, err, ended, forwarded)
	}
	requireLanded(t, "the kept drain's forward", in, kept.input, kept.next.EventID, storedEnvelopes(t, rig.harness.client, contracts.LegacyAgentSubject(copyEndHolder)))
	return rig, kept.input, kept.next
}

func copyEndDrainRow(t *testing.T, in copyEndInput) {
	const role = "copy-end-drain"
	rig, input, _ := copyEndDrain(t, in, listenerCopy(role, copyEndSender, "the input"), bus.KeptRoleSubject(role), bus.Keep{})
	rig.requireEnd(t, "the kept drain's forward", copyEndSender, input, in)
	requireNoHolderNotice(t, rig.harness.client, "the kept drain's forward", contracts.LegacyAgentSubject(copyEndHolder))
}

// TestEveryOtherCopyPathEndsACopyPastTheMaxThroughTheOneEnd holds the takeover pass, the relay, the
// successor's hand-over, the stale forward's refresh and the kept drain to the one end, in the band
// and past the max without the origin header, and each to store no message of Envoy's on the
// holder's subject; a copy at exactly the max is stored whole on each. A late frame whose message
// still reaches the holder through its current copy ends with no dead letter; where that current
// copy is past the max too, its own end sends the one.
func TestEveryOtherCopyPathEndsACopyPastTheMaxThroughTheOneEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		run      func(t *testing.T, in copyEndInput)
		pastOnly bool
	}{
		{name: "the takeover pass's copy with a holder", run: copyEndTakenRow(true, false)},
		{name: "the takeover pass's copy with no holder", run: copyEndTakenRow(false, false)},
		{name: "the relay's role copy", run: copyEndRelayRow},
		{name: "the successor hand-over's role copy", run: copyEndTakenRow(true, true)},
		{name: "the successor hand-over's direct copy", run: copyEndDirectRow},
		{name: "the stale forward's refresh", run: copyEndStaleRow},
		{name: "the forward retry's late frame", run: copyEndLateFrameRow},
		{name: "the forward retry's late frame, its current copy past the max too", run: copyEndLateFrameCurrentPastRow, pastOnly: true},
		{name: "the kept drain's forward", run: copyEndDrainRow},
	} {
		inputs := copyEndInputs
		if row.pastOnly {
			inputs = copyEndPastInputs
		}
		for _, in := range inputs {
			t.Run(row.name+"/"+in.name, func(t *testing.T) {
				t.Parallel()
				row.run(t, in)
			})
		}
	}
}

// TestAHandOverPastTheMaxEvenWithoutTheOriginHeaderEndsAndTheCopiesBehindItArrive holds a successor
// whose id is long, so it takes past the max a copy that fit on the replaced session's subject: the
// hand-over ends that copy through the one end and goes on. A takeover record, which names no
// successor, moves no direct copy: one that a hand-over would take past the max stays where it is,
// with no letter and no ERROR line, and the role copy behind it arrives.
func TestAHandOverPastTheMaxEvenWithoutTheOriginHeaderEndsAndTheCopiesBehindItArrive(t *testing.T) {
	t.Parallel()
	past := copyEndInputs[2]
	successor := "ses_copy_end_successor_" + strings.Repeat("n", 200)
	for _, kind := range []string{"session", "daemon", "dispatch", "unanswered"} {
		t.Run("a direct copy of a "+kind+" sender", func(t *testing.T) {
			t.Parallel()
			input := listenerTestEnvelope("", contracts.AgentSendDedupeKey(copyEndPrevious, id.New()))
			switch kind {
			case "session":
				input.SourceSession = copyEndSender
			case "daemon":
				input.SourceSession = receiptDaemon
			case "dispatch":
				input.Source, input.DedupeKey, input.SourceEventID = "dispatch", "dispatch-"+id.New(), "4242"
			case "unanswered":
				input.Source, input.DedupeKey = "dispatch", bus.PublishDedupePrefix+id.New()
			}
			rig, input, _ := copyEndDirect(t, past, input, successor)
			if stored := storedBytes(natsgo.Header{}, marshalListenerEnvelope(t, input)); stored > copyEndCap {
				t.Fatalf("UNKNOWN: the direct copy takes %d bytes on the replaced session's own subject, past the max of %d", stored, copyEndCap)
			}
			requireNoHolderNotice(t, rig.harness.client, "the hand-over", contracts.LegacyAgentSubject(successor))
			switch kind {
			case "session", "daemon":
				rig.requireDeadLetter(t, "a "+kind+" sender's direct copy", input.SourceSession, input, "too_large")
				letter := sentTo(t, rig.harness.client, input.SourceSession)[0]
				if !strings.Contains(letter.PayloadSummary, "session "+copyEndPrevious) {
					t.Fatalf("the dead letter's summary %q does not name session %s, which the copy was sent to", letter.PayloadSummary, copyEndPrevious)
				}
			default:
				untold := "no_sender"
				if kind == "dispatch" {
					untold = "dispatch_no_notice"
				}
				requireUnaccounted(t, rig, "too_large", untold, input)
			}
		})
	}
	t.Run("the hand-over's role copy", func(t *testing.T) {
		t.Parallel()
		taken := newCopyEndTaken(t, past, listenerCopy("copy-end-stall", copyEndSender, "the input"), true, true)
		taken.pass(t)
		taken.requireNextKeptAlone(t)
		taken.rig.requireDeadLetter(t, "the hand-over's role copy", copyEndSender, taken.input, "too_large")
	})
	t.Run("the takeover pass's role copy", func(t *testing.T) {
		t.Parallel()
		taken := newCopyEndTaken(t, past, listenerCopy("copy-end-stall", copyEndSender, "the input"), true, false)
		taken.pass(t)
		taken.requireNextKeptAlone(t)
		taken.rig.requireDeadLetter(t, "the takeover pass's role copy", copyEndSender, taken.input, "too_large")
	})
	t.Run("a direct copy under a takeover record", func(t *testing.T) {
		t.Parallel()
		rig := newCopyEndRig(t)
		ctx := testwait.Context(t)
		const role = "copy-end-taken-direct"
		agent := contracts.LegacyAgentSubject(copyEndPrevious)
		seq := rig.nextSeq(t)
		input := listenerTestEnvelope(agent, contracts.AgentSendDedupeKey(copyEndPrevious, id.New()))
		input.SourceSession = copyEndSender
		input = past.size(t, input, copyEndHandedBytes(t, successor, seq, true), copyEndHandedBytes(t, successor, seq, false))
		if got := rig.store(t, agent, input, "", bus.Keep{}); got != seq {
			t.Fatalf("the input landed at %d, want %d", got, seq)
		}
		next := listenerCopy(role, copyEndSender, "the next role copy")
		forward := roleForward{item: next, sessionID: copyEndPrevious, holderEpoch: 1}
		after := rig.store(t, agent, forward.forwarded(), forward.msgID(agent), bus.Keep{})
		record := bus.TakeoverRecord{Role: role, Previous: copyEndPrevious, ClaimedAt: rig.cfg.now().UnixMilli(), FloorMissed: true}
		if err := rig.harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, copyEndPrevious, id.New()), record); err != nil {
			t.Fatalf("write the takeover record: %v", err)
		}
		records, err := rig.harness.client.TakeoverRecords(ctx, role)
		if err != nil || len(records) != 1 {
			t.Fatalf("read the takeover record: %v, %v", records, err)
		}
		if result, err := runTakeoverPass(ctx, rig.cfg, records[0]); err != nil || result.record.Record.Next != after+1 {
			t.Fatalf("the takeover pass = %+v, %v; want it past the role copy at %d", result.record.Record, err, after)
		}
		awaitKeptHandoversIdle(t, &rig.cfg, role)
		if kept := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)); len(kept) != 1 || kept[0].item.EventID != next.EventID {
			t.Fatalf("the kept lane holds %v, want the role copy alone", eventsOf(kept))
		}
		if letters := sentTo(t, rig.harness.client, copyEndSender); len(letters) != 0 {
			t.Fatalf("the sender's subject holds %+v, want nothing: the direct copy was not moved", letters)
		}
		if lines := linesIn(rig.harness.logs.String(), bus.KeptCopyEndedLine, map[string]any{"event_id": input.EventID}); len(lines) != 0 {
			t.Fatalf("the direct copy's end was logged %v, want no end", lines)
		}
		if held := storedEnvelopes(t, rig.harness.client, agent); len(held) != 2 || held[0].item.EventID != input.EventID || held[0].item.Payload != input.Payload {
			t.Fatalf("the replaced session's subject holds %v, want the direct copy where it was stored, whole", eventsOf(held))
		}
	})
}

func requireUnaccounted(t *testing.T, rig *copyEndRig, reason, kind string, input contracts.Envelope) {
	t.Helper()
	series := `test_role_kept_expired_unaccounted{reason="` + reason + `",kind="` + kind + `"}`
	if got := rig.count(t, series); got != 1 {
		t.Fatalf("%s counts %d, want 1; metrics:\n%s", series, got, metricsBody(t, rig.harness))
	}
	lines := linesIn(rig.harness.logs.String(), bus.KeptCopyEndedLine, map[string]any{"level": "ERROR", "event_id": input.EventID, "reason": reason, "kind": kind})
	if len(lines) != 1 {
		t.Fatalf("the log holds %d ERROR lines of the end of %s under reason %s and kind %s, want 1:\n%s", len(lines), input.EventID, reason, kind, rig.harness.logs.String())
	}
	if input.Source == "dispatch" && lines[0]["source_event_id"] != input.SourceEventID {
		t.Fatalf("the ERROR line names Dispatch's event %v, want %s", lines[0]["source_event_id"], input.SourceEventID)
	}
	if notices := storedEnvelopes(t, rig.harness.client, bus.KeptExpiredSubjectPrefix+">"); len(notices) != 0 {
		t.Fatalf("the expiry lane holds %d notices, want none", len(notices))
	}
	if got := rig.count(t, deadLettersSeries(reason)); got != 0 {
		t.Fatalf("%s counts %d, want no dead letter", deadLettersSeries(reason), got)
	}
}

// TestACopyAHookedPublishRefusesUnderATighterLimitEndsWithTheReasonOfThatLimit holds the store
// call's answer to a publish function with a limit of its own: the copy fits the client's max and
// not the publish's, and its dead letter names the reason of the publish's limit.
func TestACopyAHookedPublishRefusesUnderATighterLimitEndsWithTheReasonOfThatLimit(t *testing.T) {
	t.Parallel()
	const tighter = copyEndCap / 2
	for _, in := range []copyEndInput{
		{name: "in the band of the tighter limit", over: 1, reason: "origin_too_large"},
		{name: "past the tighter limit without the origin header", pastWithout: true, reason: "too_large"},
	} {
		t.Run(in.name, func(t *testing.T) {
			t.Parallel()
			rig := newCopyEndRig(t)
			limited := setupPublishTestClientOn(t, rig.url, bus.WithMaxPayloadCap(tighter))
			cfg := rig.cfg
			cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				return limited.PublishStoredAckKeptFor(ctx, subject, item, msgID, keep)
			}
			rig.cfg = wireTestRoleForwarder(t, cfg)
			const role = "copy-end-hooked"
			topic := contracts.RoleTopicPrefix + role
			kept := func(withOrigin bool) func(contracts.Envelope) int {
				return func(item contracts.Envelope) int {
					header := natsgo.Header{natsgo.MsgIdHdr: {bus.KeptMsgID(bus.MsgIDKey(item).String(), role)}}
					if withOrigin {
						originHeader(header, topic)
					}
					return storedBytes(header, marshalListenerEnvelope(t, item))
				}
			}
			item := listenerCopy(role, copyEndSender, "the input")
			if in.pastWithout {
				item = sized(t, item, tighter+1, kept(false))
			} else {
				item = sized(t, item, tighter+in.over, kept(true))
			}
			rig.deliver(t, topic, item)
			awaitKeptHandoversIdle(t, &rig.cfg, role)
			if kept := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)); len(kept) != 0 {
				t.Fatalf("the kept lane holds %v, want nothing of a copy the publish refused", eventsOf(kept))
			}
			rig.requireDeadLetter(t, "a keep its hooked publish refused", copyEndSender, item, in.reason)
		})
	}
}
