package sim_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
)

// TestARunHoldsTheRecordedTurnsOfASegment proves R4's slot-hours with and without a worker in a
// turn on the run's side as on the record's (R2: "each turn of each role, with its start and its
// end"). The window turns-working-and-idle, with the implementer's turn ending at 10:30, halfway
// through the hour of implementing that the record shows from 10:00 to 11:00: the record holds
// the slot from 10:00 to 12:30 with a worker in a turn from 10:00 to 10:30 and from 12:00 to
// 12:30, so slotHours.inTurn is 1 and slotHours.noTurn is 1.5. A run of the window with its
// recorded lengths under the rule it ran moves nothing, so it gives the record's numbers: a
// segment in course is not a turn.
func TestARunHoldsTheRecordedTurnsOfASegment(t *testing.T) {
	t.Parallel()
	measuredOf := func(card sim.Scorecard) map[string]float64 {
		out := map[string]float64{}
		for _, each := range sim.MeasuresOf(card) {
			out[each.Name] = each.Value
		}
		return out
	}
	w := readFixture(t, filepath.Join(windowsDir, "turns-working-and-idle.json"))
	one := w.Issues["ACME-1"]
	if len(one.Timeline.Turns) != 2 || one.Timeline.Turns[0].Role != "implementer" {
		t.Fatalf("the window's ACME-1 is not the two turns this test reads: %+v", one.Timeline.Turns)
	}
	one.Timeline.Turns[0].End = one.Timeline.Turns[0].Start.Add(30 * time.Minute)

	want := map[string]float64{"slotHours.inTurn": 1, "slotHours.noTurn": 1.5}
	record := measuredOf(sim.Score(w))
	got, err := sim.Run(w, sim.Options{Admission: "main", Merge: "recorded", Priority: "priority-first", Seed: 1})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run := measuredOf(got.Scorecard)
	for name, value := range want {
		if record[name] != value {
			t.Errorf("the record gives %s %v; want %v", name, record[name], value)
		}
		if run[name] != value {
			t.Errorf("the run with the recorded lengths gives %s %v; want %v, the record's: "+
				"the run counted the whole segment as a turn", name, run[name], value)
		}
	}
}
