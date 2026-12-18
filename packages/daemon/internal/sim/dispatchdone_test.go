package sim_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// TestADoneThatOnlyDispatchRecordsIsCounted proves R4's "The issues that reach done" for an
// issue whose close only Dispatch records. The window arrival-at-once-and-waiting, with a third
// issue, ACME-9, that reaches todo with the label at 10:00 behind the other two and that Dispatch
// moves to done at 10:30, before the line reaches it: no daemon line shows it, since the daemon
// never started it. Both the record and a run of the window under the rule it ran count it in
// done and in doneWithoutWork, beside the two issues that work to done.
func TestADoneThatOnlyDispatchRecordsIsCounted(t *testing.T) {
	t.Parallel()
	measuredOf := func(card sim.Scorecard) map[string]float64 {
		out := map[string]float64{}
		for _, each := range sim.MeasuresOf(card) {
			out[each.Name] = each.Value
		}
		return out
	}
	w := readFixture(t, filepath.Join(windowsDir, "arrival-at-once-and-waiting.json"))
	opens := w.From
	w.Issues["ACME-9"] = &window.Issue{
		Key:     "ACME-9",
		Project: "ACME",
		Status: []window.StatusAt{
			{At: opens, Status: "todo"},
			{At: opens.Add(30 * time.Minute), Status: "done"},
		},
		Labels: []window.LabelsAt{{At: opens, Labels: []string{"legion"}}},
		Rank:   []window.RankAt{{At: opens, Rank: "z9"}},
	}

	want := map[string]float64{"done": 3, "doneWithoutWork": 1}
	record := measuredOf(sim.Score(w))
	got, err := sim.Run(w, sim.Options{Admission: "main", Merge: "recorded", Priority: "priority-first", Seed: 1})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run := measuredOf(got.Scorecard)
	for name, value := range want {
		if record[name] != value {
			t.Errorf("the record gives %s %v; want %v: an issue that Dispatch moved to done reaches done", name, record[name], value)
		}
		if run[name] != value {
			t.Errorf("the run gives %s %v; want %v: an issue that Dispatch moved to done reaches done", name, run[name], value)
		}
	}
}
