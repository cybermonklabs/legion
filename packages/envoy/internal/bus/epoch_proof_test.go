package bus_test

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAnotherEpochProvesASequenceGoneOnlyWhereTheNewerStreamCannotHoldIt binds a sequence of the nine-sequence
// stream with hole 2 to an epoch other than the one its leader answers, after the sequence's exact GET answered
// not-found. The session relay acknowledges a CI-copy reference as ci_copy_absent where the read is absent or wraps
// bus.ErrNewerStreamLacksSequence (cmd/listener/relay_ci_copy.go). An epoch is only a creation time, so only a newer epoch
// whose whole final state is valid, does not report the sequence lost, and places it below its first, among its listed
// deletions or above its last may read so; an older epoch, a lost sequence, an in-range unlisted sequence and an
// invalid state stay unresolved without that error, for the relay's retry.
func TestAnotherEpochProvesASequenceGoneOnlyWhereTheNewerStreamCannotHoldIt(t *testing.T) {
	t.Parallel()
	state := func(r map[string]any) map[string]any { return r["state"].(map[string]any) }
	keep := func(map[string]any) {}
	prefix := func(r map[string]any) {
		s := state(r)
		s["first_seq"], s["messages"], s["num_deleted"], s["deleted"] = 5, 5, 0, []uint64{}
	}
	lost := func(r map[string]any) { state(r)["lost"] = map[string]any{"msgs": []uint64{4}, "bytes": 100} }
	for _, row := range []struct {
		name string
		// older is set where the leader answers an older epoch than the reference's, and clear for a newer one.
		older  bool
		target uint64
		// deleted deletes the target from the stream before the read.
		deleted bool
		// unreadable keeps the target in the stream and makes its exact GET answer not-found until healed.
		unreadable bool
		change     func(map[string]any)
		settles    bool
	}{
		{name: "an older epoch listing the sequence deleted", older: true, target: 4, deleted: true, change: keep},
		{name: "an older epoch whose first is past the sequence", older: true, target: 4, deleted: true, change: prefix},
		{name: "an older epoch ending below the sequence", older: true, target: 10, change: keep},
		{name: "a newer epoch whose deleted list leaves out a deletion its count names", target: 4, deleted: true,
			change: func(r map[string]any) { state(r)["deleted"] = []uint64{4} }},
		{name: "a newer epoch whose messages exceed its span", target: 4, deleted: true,
			change: func(r map[string]any) { prefix(r); state(r)["messages"] = 6 }},
		{name: "a newer epoch listing a deletion past its tail", target: 10,
			change: func(r map[string]any) { state(r)["deleted"] = []uint64{12} }},
		{name: "a newer epoch holding the sequence in range and unlisted", target: 4, unreadable: true, change: keep},
		{name: "a newer epoch reporting the sequence lost and listed deleted", target: 4, deleted: true, change: lost},
		{name: "a newer epoch reporting the sequence lost below its first", target: 4, deleted: true,
			change: func(r map[string]any) { prefix(r); lost(r) }},
		{name: "an empty stream at a newer epoch", target: 1, unreadable: true, settles: true, change: func(r map[string]any) {
			s := state(r)
			s["first_seq"], s["last_seq"], s["messages"], s["num_deleted"], s["deleted"] = 0, 0, 0, 0, []uint64{}
		}},
		{name: "a newer epoch listing the sequence deleted", target: 4, deleted: true, settles: true, change: keep},
		{name: "a newer epoch whose first is past the sequence", target: 4, deleted: true, settles: true, change: prefix},
		{name: "a newer epoch ending below the sequence", target: 10, settles: true, change: keep},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExactAbsenceRig(t)
			if row.deleted {
				if err := rig.js.DeleteMsg(bus.Stream, row.target); err != nil {
					t.Fatalf("UNKNOWN: delete sequence %d: %v", row.target, err)
				}
			}
			if row.unreadable {
				rig.fault.Fail(bustest.SequenceRead, "", -1)
			}
			rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
				if !detailed {
					return data, nil
				}
				return bustest.ExactAbsenceCase{Name: row.name, Change: row.change}.Rewrite(data)
			})
			binding := bus.SequenceBinding{Epoch: rig.epoch - 1}
			if row.older {
				binding.Epoch = rig.epoch + 1
			}
			read := func() bus.SequenceResult {
				t.Helper()
				results := rig.client.ReadSequencePresence(testwait.Context(t), bus.Stream, binding, []bus.SequenceTarget{{Sequence: row.target}})
				if len(results) != 1 || results[0].Sequence != row.target {
					t.Fatalf("UNKNOWN: the read returned %+v for sequence %d", results, row.target)
				}
				return results[0]
			}
			result := read()
			if detailed := rig.info.Detailed(); result.Presence == bus.SequencePresent || detailed != 1 {
				t.Fatalf("UNKNOWN: sequence %d read as %+v after %d detailed snapshots; the row needs a not-found exact GET and one final proof",
					row.target, result, detailed)
			}
			lacks := errors.Is(result.Err, bus.ErrNewerStreamLacksSequence)
			switch {
			case row.settles && (result.Presence != bus.SequenceUnknown || !lacks):
				t.Errorf("sequence %d read as %+v; want it unresolved with bus.ErrNewerStreamLacksSequence, the proof that the newer stream cannot hold it, and not absent, which Dispatch's interior recovery would take as a deletion",
					row.target, result)
			case !row.settles && (lacks || result.Presence != bus.SequenceUnknown || result.Err == nil):
				t.Errorf("sequence %d read as %+v, which the session relay acknowledges as ci_copy_absent; want it unresolved without bus.ErrNewerStreamLacksSequence, since this answer cannot prove the copy gone",
					row.target, result)
			}
			if row.unreadable && !row.settles {
				rig.fault.Heal()
				if healed := read(); healed.Presence != bus.SequencePresent || healed.Err != nil {
					t.Errorf("once its exact GET answered, sequence %d read as %+v, want present", row.target, healed)
				}
			}
		})
	}
}
