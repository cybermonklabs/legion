package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReadBelowTheFloorGivesTheSkippedStretchUpInOneNotice keeps a copy no drain ended on a lane
// and, two seconds later, a second copy, with a read floor one second back, so the first copy lies
// below the floor and the second above it. A drain reading the lane's next copy past its cursor
// (0), twice, with no index or with a seeding pass's unseen stretch, and a first pass over the lane,
// cannot read the first copy: each must write exactly one given-up notice whose stretch holds it.
// The control row's floor lies four hours back: the drain answers the first copy, and no notice
// is written.
func TestAReadBelowTheFloorGivesTheSkippedStretchUpInOneNotice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		below  bool
		unseen bool
		pass   bool
	}{
		{name: "control: a drain with no index, floor four hours back"},
		{name: "a drain with no index, the first copy below the floor", below: true},
		{name: "a drain in a seeding pass's unseen stretch, the first copy below the floor", below: true, unseen: true},
		{name: "a first pass over a lane with copies on both sides of the floor", below: true, pass: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg := harness.config
			ctx := testwait.Context(t)
			const role = "drain-floor"
			lane := keptLane{role: role}
			first := keepUnended(t, harness.client, role)
			time.Sleep(2 * time.Second)
			second := keepUnended(t, harness.client, role)
			if row.below {
				cfg.keptFloorAge = time.Second
			}
			if row.unseen {
				stream, err := harness.client.StreamID(ctx)
				if err != nil {
					t.Fatal(err)
				}
				at, err := harness.client.StoredMessageAt(ctx, second)
				if err != nil {
					t.Fatal(err)
				}
				var walk keptCopyWalk
				walk.openLane(lane, keptOpenRange{from: 1, through: second, unseen: true})
				cfg.keptIndex.publish(walk, second, at.Time, stream)
			}
			var answered []uint64
			if row.pass {
				sweepAgain(t, cfg, newKeptRoleSweep())
			} else {
				for range 2 {
					got, err := nextKeptCopy(ctx, cfg, lane, 0)
					if err != nil {
						t.Fatalf("the drain's read of role %s's lane past 0: %v", role, err)
					}
					answered = append(answered, got.Sequence)
				}
			}
			stored, err := readStored(ctx, harness.client, bus.KeptGivenUpSubject(role))
			if err != nil {
				t.Fatal(err)
			}
			var notices []bus.KeptLaneGivenUp
			for _, msg := range stored {
				var notice bus.KeptLaneGivenUp
				if err := json.Unmarshal(msg.Data, &notice); err != nil {
					t.Fatalf("decode the notice at %d: %v", msg.Sequence, err)
				}
				notices = append(notices, notice)
			}
			t.Logf("copies %d and %d; the drain answered %v; given-up notices %+v", first, second, answered, notices)
			if !row.below {
				if len(notices) != 0 || answered[0] != first {
					t.Fatalf("with the floor four hours back the drain answered %v and the listener wrote %+v, want the copy at %d and no notice", answered, notices, first)
				}
				return
			}
			if len(notices) != 1 || notices[0].From > first || notices[0].Through < first || notices[0].Floor <= first {
				t.Fatalf("the listener wrote the given-up notices %+v, want exactly one whose stretch holds the copy at %d below its floor: no read may skip that copy silently", notices, first)
			}
		})
	}
}
