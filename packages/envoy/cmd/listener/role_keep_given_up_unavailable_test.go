package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// TestAGiveUpWithNoKeptNoticesStreamLeavesTheCursorAndStoresNothing keeps one copy no drain ended,
// lets the floor pass it, and runs two passes while the hub holds no kept-notices stream, as before
// the topology Job made it or after a whole-store loss. The drain must leave the lane's cursor where
// it was, store the given-up notice nowhere (no kept-notices stream to hold it, and nothing on the
// notification stream's old given-up subject), and count the refusal, a series exported at 0 before
// the first walk. Once the stream is made from its row, the next passes must store the notice there
// exactly once and move the cursor to its end. A build that moves the cursor while the stream is
// missing fails the first check.
func TestAGiveUpWithNoKeptNoticesStreamLeavesTheCursorAndStoresNothing(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	ctx := testwait.Context(t)
	js := harness.client.JS()
	if err := js.DeleteStream(topology.KeptNoticesStream); err != nil {
		t.Fatalf("take the kept-notices stream away: %v", err)
	}
	const role = "given-up-no-stream"
	stuck := keepUnended(t, harness.client, role)
	time.Sleep(2 * time.Second)
	cfg.keptFloorAge = time.Second
	if _, err := js.Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(ctx)); err != nil {
		t.Fatalf("store a message past the copy: %v", err)
	}
	cfg.roleKeptNoticesUnavailable = newRoleKeptNoticesUnavailable(harness.metrics)
	unavailable := func() int64 {
		t.Helper()
		return counterValue(t, metricsBody(t, harness), roleKeptNoticesUnavailableMetric)
	}
	if before := unavailable(); before != 0 {
		t.Fatalf("before the first walk %s reads %d, want the series exported at 0", roleKeptNoticesUnavailableMetric, before)
	}
	before, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's cursor: %v", role, err)
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)
	after, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's cursor: %v", role, err)
	}
	if after.Cursor.Kept != before.Cursor.Kept || after.Cursor.GivenUp != "" {
		t.Fatalf("with no kept-notices stream the cursor moved from %+v to %+v, want it left before the copy at %d", before.Cursor, after.Cursor, stuck)
	}
	old, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: bus.KeptTopicPrefix + "given-up.>"}, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the notification stream's given-up subjects: %v", err)
	}
	if len(old.State.Subjects) != 0 {
		t.Fatalf("with no kept-notices stream the notice went to the notification stream: %v", old.State.Subjects)
	}
	if counted := unavailable(); counted < 1 {
		t.Fatalf("%s reads %d after a give-up with no kept-notices stream, want at least one", roleKeptNoticesUnavailableMetric, counted)
	}

	if err := bustest.ProvisionKeptNotices(js, 1); err != nil {
		t.Fatalf("make the kept-notices stream from its row: %v", err)
	}
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)
	notices := givenUpNoticesOf(t, harness.client, role)
	if len(notices) != 1 || notices[0].From > stuck || notices[0].Through < stuck {
		t.Fatalf("once the stream exists role %s holds the given-up notices %+v, want one whose stretch holds the copy at %d", role, notices, stuck)
	}
	moved, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's cursor: %v", role, err)
	}
	if moved.Cursor.Kept != notices[0].Through {
		t.Fatalf("once the notice was stored the cursor is %+v, want it at the stretch's end %d", moved.Cursor, notices[0].Through)
	}
}
