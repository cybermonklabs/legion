package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestATakeoverStartThatFindsNoOwnMessageReturnsZero(t *testing.T) {
	t.Parallel()
	const role, previous, successor = "start-none", "ses_start_none_old", "ses_start_none_new"
	harness := newListenerDeliveryHarness(t)
	ctx := testwait.Context(t)
	cfg := harness.config
	cfg.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, previous, successor)
	if _, _, err := harness.registry.SetRole(successor, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim the role for the successor: %v", err)
	}
	other := contracts.LegacyAgentSubject("ses_start_none_bystander")
	for range 3 {
		if _, err := harness.client.JS().Publish(other, marshalListenerEnvelope(t, listenerTestEnvelope(other, contracts.AgentSendDedupeKey("ses_start_none_bystander", id.New())))); err != nil {
			t.Fatalf("store a bystander's message: %v", err)
		}
	}
	_, last, err := harness.client.StreamIDAndLastSequence(ctx)
	if err != nil || last == 0 {
		t.Fatalf("UNKNOWN: the stream's last sequence is %d (%v), want the bystander's messages stored", last, err)
	}
	claimedAt := cfg.now().Add(-handoverRecordLife - time.Minute)
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: claimedAt.UnixMilli(), FloorMissed: true}
	if err := harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, previous, successor), record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	records, err := harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the handover record: %v, %v", records, err)
	}
	if floor, known, err := harness.client.SessionReadFloor(ctx, previous); err != nil || known {
		t.Fatalf("UNKNOWN: the previous session's floor is %d, known=%v, error=%v; want no consumer or resume floor, so the start reaches its scan", floor, known, err)
	}
	result, err := runTakeoverPass(ctx, cfg, records[0])
	if err != nil {
		t.Fatalf("run the handover pass: %v", err)
	}
	if got := result.record.Record; !got.Finished || got.Next != 0 || !result.done {
		t.Errorf("the pass settled finished %t, next %d, done %t; want it finished at once with next 0, not the stream's end %d + 1", got.Finished, got.Next, result.done, last)
	}
}
