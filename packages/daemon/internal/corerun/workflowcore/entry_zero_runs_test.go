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

// The loader reads the run open at the place an idle task stands at as that place's current run,
// of the open run's entry and claim, and reads no ended run of that place beside it. One run is open
// at a place (the unique index step_starts_open_run), a start ends the run of its place before it
// opens its own at an entry raised above every entry before it, and the loader reads each place's
// run of its latest entry (record.Store.EntryRuns). The tester's run of entry 1 ended when its place
// started again at entry 2, which stands open; the task runs there, waits for nothing and is owed no
// start, at a step that does not accept.
func TestTheOpenRunAtAnIdleTasksPlaceLoadsAsItsCurrentRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 2, Task: "test again", Given: "test again"})
	if ended, open := r.count(`select count(*) from step_starts where issue = $1 and role = 'tester' and entry = 1 and run = 'ended'`, issueKey),
		r.count(`select count(*) from step_starts where issue = $1 and role = 'tester' and entry = 2 and run = 'open'`, issueKey); ended != 1 || open != 1 {
		t.Fatalf("the record holds %d ended tester runs at entry 1 and %d open ones at entry 2, want one of each", ended, open)
	}
	s := r.load(workflow.NewSettle(0))
	task := s.Tasks[0]
	if task.State != workflow.TaskRunning || task.Wait != "" || len(s.Owed) != 0 || task.Line[task.At-1].Phase != workflow.Testing {
		t.Fatalf("task %s stands %s at place %d waiting %q, owed %+v; want it running at its testing step, waiting for nothing and owed nothing",
			task.ID, task.State, task.At, task.Wait, s.Owed)
	}
	var open []workflow.OpenRun
	for _, run := range s.OpenRuns {
		if run.Role == string(claim.RoleTester) && run.Generation == s.Generation {
			open = append(open, run)
		}
	}
	if len(open) != 1 || open[0].Task != task.ID || open[0].Place != task.At || open[0].Entry != 2 {
		t.Fatalf("the state's open tester runs = %+v, want the one at entry 2 at the task's place %d", open, task.At)
	}
	if runs := testerRuns(s); len(runs) != 1 || runs[0].Task != task.ID || runs[0].Place != task.At || runs[0].Entry != open[0].Entry ||
		runs[0].Claim != open[0].Claim {
		t.Fatalf("the state's tester runs = %+v, want the open run %+v alone at the task's place", runs, open[0])
	}
	site, read := workflow.ReportSiteOf(s, workflow.Report{Role: string(claim.RoleTester), Task: task.ID, Claim: open[0].Claim})
	if !read || !site.Ran || site.Place != task.At || site.Entry.Entry != open[0].Entry || site.Entry.Claim != open[0].Claim {
		t.Fatalf("the core reads the tester's run at %+v (read %t), want the open run %+v", site, read, open[0])
	}
}
