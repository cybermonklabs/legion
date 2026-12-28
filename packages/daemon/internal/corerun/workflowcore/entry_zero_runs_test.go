package workflowcore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func testerRuns(s workflow.State) []workflow.Run {
	var runs []workflow.Run
	for _, run := range s.Runs {
		if run.Role == string(claim.RoleTester) {
			runs = append(runs, run)
		}
	}
	return runs
}

func TestAnEntryZeroRunAloneAtItsPlaceIsItsCurrentRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing)
	s := r.load(workflow.NewSettle(0))
	if runs := testerRuns(s); len(runs) != 1 || runs[0].Entry != 0 || runs[0].Place != s.Tasks[0].At {
		t.Fatalf("the state's tester runs = %+v, want the one run of entry 0 at the task's place %d", runs, s.Tasks[0].At)
	}
}

func TestAnEntryZeroRunGivesWayToALaterRunOfItsPlace(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	s := r.load(workflow.NewSettle(0))
	if runs := testerRuns(s); len(runs) != 1 || runs[0].Entry != 1 || runs[0].Place != s.Tasks[0].At {
		t.Fatalf("the state's tester runs = %+v, want the later run of entry 1 alone at the task's place %d", runs, s.Tasks[0].At)
	}
}
