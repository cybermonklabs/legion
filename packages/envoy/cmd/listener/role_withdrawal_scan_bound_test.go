package main

import (
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pending is how many frames s holds an unsettled read of.
func (s *withdrawalScans) pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.scans)
}

// A read for a frame's withdrawal mark keeps its bound (keptScanBound), and a bound reached is no
// answer: one that reads its whole bound of the role's kept lane past the frame without finding
// the frame's message or the lane's end settles nothing (errLateFrameUnsettled) and says so once at
// WARN, naming the role, the frame's sequence, its event id, the bound and where the next read
// starts, and leaves its place for the next read; that next read goes on from there, reaches the
// lane's end and finds the frame standing, with no WARN, and drops the place. The control is a
// read whose bound reaches past the lane's last copy: it finds no mark at once, says nothing and
// leaves nothing.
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
		name string
		// bound is the read's bound, and reads how many reads it takes to reach the lane's end.
		bound, reads int
	}{
		{"a bound the lane's copies outrun", copies - 1, 2},
		{"control: a bound past the lane's last copy", copies + 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := harness.config
			cfg.keptScanMax = row.bound
			frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+"withdrawal-read-bound-"+strconv.Itoa(row.bound))
			for read := 1; read <= row.reads; read++ {
				withdrawn, err := noRecordWithdrawal(ctx, cfg, frame, 0, role)
				lines := linesIn(harness.logs.String(), roleWithdrawalScanBoundLine, map[string]any{"event_id": frame.EventID})
				if read < row.reads {
					if withdrawn || !errors.Is(err, errLateFrameUnsettled) {
						t.Fatalf("read %d found the frame withdrawn %t (%v), want it unsettled: it ran out its bound", read, withdrawn, err)
					}
					if len(lines) != read || lines[read-1]["level"] != "WARN" || lines[read-1]["role"] != role ||
						lines[read-1]["frame_sequence"] != float64(0) || lines[read-1]["bound"] != float64(row.bound) || lines[read-1]["next_sequence"] == nil {
						t.Fatalf("lines %v after read %d, want one WARN for each read that ran out its bound, naming role %s, frame_sequence 0, bound %d and next_sequence:\n%s",
							lines, read, role, row.bound, harness.logs.String())
					}
					if got := cfg.withdrawalScans.pending(); got != 1 {
						t.Fatalf("the scans hold %d frames after read %d ran out its bound, want 1", got, read)
					}
					continue
				}
				if withdrawn || err != nil {
					t.Fatalf("read %d found the frame withdrawn %t (%v), want it standing with no error: it reached the lane's end", read, withdrawn, err)
				}
				if len(lines) != row.reads-1 {
					t.Fatalf("%d lines say a read reached its bound, want %d:\n%s", len(lines), row.reads-1, harness.logs.String())
				}
				if got := cfg.withdrawalScans.pending(); got != 0 {
					t.Fatalf("the scans hold %d frames once the read settled, want none", got)
				}
			}
		})
	}
}

// The place a read for a frame's withdrawal mark left is dropped once a whole duplicate window
// (contracts.DeliveryDuplicateWindow) has passed since it was left, when another read leaves one,
// so the scans hold only the reads left within one window: the stream no longer answers a forward
// under that frame's id as its duplicate. A later read of the dropped frame starts at the frame
// again, and stops where its first read stopped.
func TestAWithdrawalReadsPlaceIsDroppedOnceTheDuplicateWindowHasPassed(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "withdrawal-read-window"
		copies = 4
	)
	ctx := testwait.Context(t)
	for i := range copies {
		item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "a kept copy "+strconv.Itoa(i))
		if err := harness.client.PublishStoredAs(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role)); err != nil {
			t.Fatalf("store kept copy %d: %v", i, err)
		}
	}
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	cfg := harness.config
	cfg.now = func() time.Time { return time.Unix(0, now.Load()) }
	cfg.keptScanMax = copies - 1
	first := listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+"withdrawal-read-window-first")
	second := listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+"withdrawal-read-window-second")
	read := func(frame contracts.Envelope) map[string]any {
		t.Helper()
		if withdrawn, err := noRecordWithdrawal(ctx, cfg, frame, 0, role); withdrawn || !errors.Is(err, errLateFrameUnsettled) {
			t.Fatalf("the read of %s found the frame withdrawn %t (%v), want it unsettled: it ran out its bound", frame.EventID, withdrawn, err)
		}
		lines := linesIn(harness.logs.String(), roleWithdrawalScanBoundLine, map[string]any{"event_id": frame.EventID})
		return lines[len(lines)-1]
	}

	left := read(first)
	now.Add(int64(contracts.DeliveryDuplicateWindow))
	read(second)
	if got := cfg.withdrawalScans.pending(); got != 1 {
		t.Fatalf("the scans hold %d frames, want 1: the first's place was left a whole duplicate window ago", got)
	}
	if again := read(first); again["next_sequence"] != left["next_sequence"] {
		t.Fatalf("the first frame's read once its place was dropped stopped before %v, want %v: it starts at the frame again", again["next_sequence"], left["next_sequence"])
	}
}
