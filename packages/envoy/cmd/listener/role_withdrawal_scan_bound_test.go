package main

import (
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read for a frame's withdrawal mark keeps its bound (keptScanBound) and drops nothing in
// silence: one that reads its whole bound of the role's kept lane past the frame without finding
// the frame's message counts the frame as standing, and says so once at WARN, naming the role, the
// frame's sequence, its event id and the bound, since a mark further along is missed. The control
// is a read whose bound reaches past the lane's last copy: it finds no mark and says nothing.
func TestAWithdrawalReadThatReadsItsWholeBoundSaysSo(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "withdrawal-read-bound"
		copies = 4
	)
	ctx := testwait.Context(t)
	for i := range copies {
		item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "a kept copy "+strconv.Itoa(i))
		if err := harness.client.PublishStoredAs(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role)); err != nil {
			t.Fatalf("store kept copy %d: %v", i, err)
		}
	}
	for _, row := range []struct {
		name   string
		bound  int
		warned int
	}{
		{"a bound the lane's copies outrun", copies - 1, 1},
		{"control: a bound past the lane's last copy", copies + 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := harness.config
			cfg.keptScanMax = row.bound
			frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+"withdrawal-read-bound-"+strconv.Itoa(row.bound))
			withdrawn, err := noRecordWithdrawal(ctx, cfg, frame, 0, role)
			if withdrawn || err != nil {
				t.Fatalf("the read found the frame withdrawn %t (%v), want it standing with no error", withdrawn, err)
			}
			lines := linesIn(harness.logs.String(), roleWithdrawalScanBoundLine, map[string]any{"event_id": frame.EventID})
			if len(lines) != row.warned {
				t.Fatalf("%d lines say the read reached its bound, want %d:\n%s", len(lines), row.warned, harness.logs.String())
			}
			for _, line := range lines {
				if line["level"] != "WARN" || line["role"] != role || line["frame_sequence"] != float64(0) || line["bound"] != float64(row.bound) {
					t.Fatalf("the bound's line is %v, want it at WARN naming role %s, frame_sequence 0 and bound %d", line, role, row.bound)
				}
			}
		})
	}
}
