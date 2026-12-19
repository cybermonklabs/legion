package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// testerRuns is each run of the tester in s.
func testerRuns(s workflow.State) []workflow.Run {
	var runs []workflow.Run
	for _, run := range s.Runs {
		if run.Role == string(claim.RoleTester) {
			runs = append(runs, run)
		}
	}
	return runs
}

// A run whose start raised no entry keeps entry 0 (R20), and LEGION's loader contract of
// 2026-12-17 11:08Z reads it as its place's current run where it is the only run of that task,
// place and role in the generation. The seed opens the tester's run of the issue's one task with no
// entry raised, and nothing else runs there, so the state holds that run.
func TestAnEntryZeroRunAloneAtItsPlaceIsItsCurrentRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	s := r.load(workflow.NewSettle(0))
	if runs := testerRuns(s); len(runs) != 1 || runs[0].Entry != 0 || runs[0].Place != s.Tasks[0].At {
		t.Fatalf("the state's tester runs = %+v, want the one run of entry 0 at the task's place %d", runs, s.Tasks[0].At)
	}
}

// Where a later run of the same task, place and role stands, the later run is current, and the
// entry-0 run is not read beside it: the entry's raise ends the seed's run and starts the place
// again at entry 1.
func TestAnEntryZeroRunGivesWayToALaterRunOfItsPlace(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	s := r.load(workflow.NewSettle(0))
	if runs := testerRuns(s); len(runs) != 1 || runs[0].Entry != 1 || runs[0].Place != s.Tasks[0].At {
		t.Fatalf("the state's tester runs = %+v, want the later run of entry 1 alone at the task's place %d", runs, s.Tasks[0].At)
	}
}
