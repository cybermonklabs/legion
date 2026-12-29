package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMandatoryKeptMetadataCannotLeaveATakeoverStalledAtThePayloadLimit(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "max_payload: 8192\n", []string{"-js"}, true)
	reader := setupPublishTestClientOn(t, uri)
	harness := newListenerDeliveryHarnessOn(t, reader)
	writer := keyedReaderWriter(t, uri)
	cfg := harness.config
	cfg.keepPublish = writer.PublishStoredAckKeptFor
	ctx := testwait.Context(t)
	const role, previous, successor = "metadata-size-role", "ses_metadata_previous", "ses_metadata_successor"
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: "ses_metadata_sender", Text: "small"}, contracts.RoleTopicPrefix+role, "publish.metadata-size")
	forward := (roleForward{item: item, sessionID: previous}).forwarded()
	subject := contracts.LegacyAgentSubject(previous)
	ack, err := writer.PublishStoredAck(ctx, subject, forward, bus.KeyedMsgID(forward, subject))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keepTakenRoleFrame(ctx, cfg, originCopyTakeover, role, forward, ack.Sequence, bus.Keep{}); err != nil {
		t.Fatal(err)
	}
	copy, err := reader.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	missing := int(writer.PayloadLimit()) - len(copy.Data) - len(copy.HeaderBlock) + 1
	if missing <= 0 {
		t.Fatal("the calibration copy already fills the stream")
	}
	forward.EventID += "-large"
	forward.DedupeKey += "-large"
	forward.Payload = strings.Repeat("p", missing)
	logical := bus.KeyedMsgID(forward, subject)
	if err := writer.RelayFrameTooLarge(subject, forward, logical, bus.Keep{}); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("new acceptance does not reserve predictable copy bytes: %v", err)
	}
	if _, err := writer.PublishStoredAck(ctx, subject, forward, logical); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("new publication bypassed the same reserve: %v", err)
	}
	large, err := reader.JS().PublishMsg(&natsgo.Msg{Subject: subject, Header: natsgo.Header{natsgo.MsgIdHdr: {logical}}, Data: marshalListenerEnvelope(t, forward)})
	if err != nil {
		t.Fatalf("store a pre-compatible retained frame without the new reserve: %v", err)
	}
	next := item
	next.EventID, next.DedupeKey = item.EventID+"-next", item.DedupeKey+"-next"
	nextForward := (roleForward{item: next, sessionID: previous}).forwarded()
	nextAck, err := writer.PublishStoredAck(ctx, subject, nextForward, bus.KeyedMsgID(nextForward, subject))
	if err != nil {
		t.Fatal(err)
	}
	claimRoleFor(t, harness.registry, harness.sessions, successor, role, nil)
	recordSubject := bus.TakeoverSubject(role, previous, "size-proof")
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), Next: large.Sequence, FloorMissed: true}
	if err := reader.WriteTakeoverRecord(ctx, recordSubject, record); err != nil {
		t.Fatal(err)
	}
	records, err := reader.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the real pass cursor: %+v, %v", records, err)
	}
	stored := records[0]
	reportFailure := errors.New("report transport unavailable")
	cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error { return reportFailure }
	_, err = runTakeoverPass(ctx, cfg, stored)
	if !errors.Is(err, reportFailure) {
		t.Fatalf("a failed report did not hold the pass: %v", err)
	}
	records, err = reader.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 || records[0].Record.Next != large.Sequence {
		t.Fatalf("failed reporting advanced past the retained frame: %+v, %v", records, err)
	}
	callerKeyCount(t, reader, contracts.LegacyAgentSubject(item.SourceSession), 0)
	cfg.publishDeadLetter = writer.PublishStoredAs
	result, err := runTakeoverPass(ctx, cfg, records[0])
	if err != nil || result.record.Record.Next <= nextAck.Sequence {
		t.Fatalf("the actual pass did not continue through the fitting frame: %+v, %v", result.record.Record, err)
	}
	letters := storedEnvelopes(t, reader, contracts.LegacyAgentSubject(item.SourceSession))
	if len(letters) != 1 || letters[0].item.SourceEventID != forward.EventID || !strings.Contains(letters[0].item.Payload, "metadata") {
		t.Fatalf("sender was not told the actual copy-size refusal: %+v", letters)
	}
	if err := drainKeptRole(ctx, cfg, role, time.Now); err != nil {
		t.Fatal(err)
	}
	frames := storedEnvelopes(t, reader, contracts.LegacyAgentSubject(successor))
	if len(frames) != 2 {
		t.Fatalf("following fitting frame never reached its consumer: %+v", frames)
	}
	for _, frame := range frames {
		if frame.item.EventID == forward.EventID {
			t.Fatal("the refused retained frame was delivered without required metadata")
		}
	}
	found := false
	for _, frame := range frames {
		found = found || frame.item.EventID == next.EventID
	}
	if !found {
		t.Fatal("the following fitting frame is missing")
	}
}
