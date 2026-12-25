package main

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATakeoverGivesUpTheStretchBelowTheReadFloorInItsRecord stores a role message on the
// replaced session's subject, about 27 MB of filler, closes every block but the first and the
// last, stores a second role message there, and writes a takeover record whose next start is past
// the first message. The floor lies two messages from the stream's end, at the second message.
// The control reads the subject by subject from the record's start, and the closed blocks keep it
// from the second message. The passes must read the subject by subject from the floor on and from
// nowhere below it, store the stretch from the record's start to below the floor in the record,
// with the start moved to the floor, count one on the floor's counter, and copy the second message,
// not the first, to the role's kept lane.
func TestATakeoverGivesUpTheStretchBelowTheReadFloorInItsRecord(t *testing.T) {
	server, url := testnats.Start(t)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
	cfg, client := harness.config, harness.client
	ctx := testwait.Context(t)
	const role, previous, taker = "takeover-below-the-floor", "ses_takeover_floor_previous", "ses_takeover_floor_taker"
	agent := contracts.LegacyAgentSubject(previous)
	store := func(name string) (uint64, string) {
		t.Helper()
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, name+"."+id.New())
		ack, err := client.JS().Publish(agent, marshalListenerEnvelope(t, item), natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("store %s on %s: %v", name, agent, err)
		}
		return ack.Sequence, item.EventID
	}
	early, _ := store("early")
	filler := make([]byte, 900_000)
	for range 30 {
		if _, err := client.JS().Publish(sweepBlockFiller, filler, natsgo.Context(ctx)); err != nil {
			t.Fatalf("store filler: %v", err)
		}
	}
	blocks := server.StreamBlocks(t, bus.Stream)
	if len(blocks) < 4 {
		t.Fatalf("the stream holds %d blocks, want at least 4: the early message's, two of filler and the one a write goes to", len(blocks))
	}
	server.Stop(t)
	testnats.CloseBlocks(t, blocks[1:len(blocks)-1])
	server.Start(t)
	testwait.Until(t, "the listener's client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})
	late, lateEvent := store("late")
	if _, _, err := harness.registry.SetRole(taker, "test-machine", role, false); err != nil {
		t.Fatalf("%s claims %s: %v", taker, role, err)
	}
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: time.Now().UnixMilli(), Next: early + 1}
	if err := client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}
	info, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	cfg.keptFloorAge, cfg.keptFloorBytes = time.Hour, 2*info.State.Bytes/info.State.Msgs+1

	t.Run("control: a read by subject from the record's start does not reach the late message past the closed blocks", func(t *testing.T) {
		if found, err := readBySubjectRaw(t, client, agent, early+1); err == nil && found == late {
			t.Fatalf("the read by subject from %d found the late message at %d past the closed blocks: the blocks are not the ones the walk loads", early+1, late)
		}
	})
	wire := watchReadsBySubject(t, url, agent)

	gaveUp := func() int64 {
		t.Helper()
		return max(counterValue(t, metricsBody(t, harness), "test_takeover_floor_gave_up"), 0)
	}
	before := gaveUp()
	records, err := client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover records of %s: %d (%v), want the one written", role, len(records), err)
	}
	passCtx, cancel := context.WithTimeout(ctx, roleKeepHandoverWindow)
	defer cancel()
	if _, err := runTakeoverPasses(passCtx, cfg, records); err != nil {
		t.Fatalf("the passes of %s's record answered %v", role, err)
	}
	if sent := wire.since(client); len(sent) == 0 || slices.Min(sent) != late {
		t.Fatalf("the passes read %s by subject from %v, want reads from the floor at %d on and none below it", agent, sent, late)
	}
	after, err := client.TakeoverRecords(ctx, role)
	if err != nil || len(after) != 1 {
		t.Fatalf("read the takeover records of %s after the passes: %d (%v)", role, len(after), err)
	}
	got := after[0].Record
	t.Logf("the early message is at %d, the late one at %d; the record after the passes is %+v", early, late, got)
	if got.GivenUpFrom != early+1 || got.GivenUpThrough != late-1 || got.Next <= late {
		t.Fatalf("the record after the passes is %+v, want the stretch %d-%d given up and its start past the late message at %d", got, early+1, late-1, late)
	}
	if counted := gaveUp() - before; counted != 1 {
		t.Fatalf("the floor's counter moved by %d, want 1", counted)
	}
	lane, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: bus.KeptRoleSubject(role)}, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	kept, err := client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read role %s's kept lane: %v", role, err)
	}
	var copied contracts.Envelope
	if err := json.Unmarshal(kept.Data, &copied); err != nil || copied.EventID != lateEvent || lane.State.Subjects[bus.KeptRoleSubject(role)] != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, the last of event %q (%v), want the late message's %s alone", role, lane.State.Subjects[bus.KeptRoleSubject(role)], copied.EventID, err, lateEvent)
	}
}
