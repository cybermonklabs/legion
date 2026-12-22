package workflow

import (
	"reflect"
	"testing"
)

func TestTheMemberViewOfALaterUnreportedMemberLeavesTheLeadAndItsQueue(t *testing.T) {
	t.Parallel()
	const testerPlace, reviewerPlace, acceptancePlace = 3, 4, 5
	const testerEntry, reviewerEntry = 1, 2
	s := with(atTesting(), func(s *State) {
		a := &s.Tasks[0]
		a.Line = append(a.Line[:reviewerPlace], LineStep{Phase: Accepting, Role: Architect, Claim: owner, Owner: true})
		a.Line[reviewerPlace-1].Together = true
		s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Line: []LineStep{a.Line[testerPlace-1]}})
		s.Runs = append(s.Runs, run(reviewerPlace, Reviewer, cReviewer, reviewerEntry))
		s.OpenRuns = []OpenRun{{Generation: s.Generation, Task: "a", Place: reviewerPlace, Role: Reviewer, Claim: cReviewer, Entry: reviewerEntry}}
		s.AgentWaiters = []AgentWaiter{{Generation: s.Generation, Task: "a", Place: testerPlace, Role: Tester, Claim: cTester,
			ClaimAgent: cTester, Since: 150, Episode: 1, Start: Owe{Claim: cTester, Role: Tester, Task: "a", Place: testerPlace, Phase: Testing}}}
		s.LastEffect = 2
	})
	task := s.Tasks[0]
	if task.At != testerPlace || agentWaitReady(s, 0) {
		t.Fatalf("group lead at %d with agent queue %+v, want the tester at place %d held for its busy agent", task.At, s.AgentWaiters, testerPlace)
	}
	before := clone(s)
	unchanged := func(read string) {
		t.Helper()
		if !reflect.DeepEqual(s.Tasks[0], before.Tasks[0]) || !reflect.DeepEqual(s.AgentWaiters, before.AgentWaiters) {
			t.Fatalf("%s changed the task or agent queue:\nbefore: %s\nafter: %s", read, encoded(before), encoded(s))
		}
	}
	checkView := func(view Task, phase Phase, want Run) {
		t.Helper()
		step, _ := stepAt(view, view.At)
		got, _ := entryRun(s.Runs, view.ID, view.At, step.Role)
		claim := claimOf(s, view, view.At)
		if view.At != want.Place || step.Phase != phase || step.Role != want.Role || claim != want.Claim || got != want {
			t.Fatalf("view at %d selects step %+v, claim %q and run %+v; want phase %s and run %+v", view.At, step, claim, got, phase, want)
		}
	}

	checkView(memberView(task, task.At), Testing, run(testerPlace, Tester, cTester, testerEntry))
	checkView(memberView(task, reviewerPlace), Reviewing, run(reviewerPlace, Reviewer, cReviewer, reviewerEntry))
	unchanged("memberView")
	if !memberStanding(task, reviewerPlace) {
		t.Fatal("memberStanding missed the later reviewer while the tester's start is held")
	}
	unchanged("memberStanding")

	completed := with(s, func(s *State) {
		s.Tasks[0].GroupTaken = []int64{reviewerPlace}
		s.Rows = append(s.Rows, reviewedRow(DecisionApproved, "h2"))
	})
	superseded := with(s, func(s *State) {
		s.Owed = []Owed{{Effect: 3, Task: "a", Place: reviewerPlace, Role: Reviewer, Claim: cReviewer, Entry: reviewerEntry + 1}}
		s.LastEffect = 4
	})
	for _, tc := range []struct {
		name        string
		state       State
		reportTaken bool
		runStands   bool
	}{
		{name: "unreported run", state: s, runStands: true},
		{name: "report taken", state: completed, reportTaken: true, runStands: true},
		{name: "run superseded", state: superseded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := tc.state.Tasks[0]
			if !memberStanding(a, reviewerPlace) {
				t.Fatal("memberStanding = false while the reviewer is still in the active group")
			}
			if took := tookReport(a, reviewerPlace); took != tc.reportTaken {
				t.Errorf("tookReport = %t, want %t", took, tc.reportTaken)
			}
			if completed := rowAt(tc.state.Rows, a.ID, reviewerPlace, Reviewer).Completed != 0; completed != tc.reportTaken {
				t.Errorf("rowAt: report completed = %t, want %t", completed, tc.reportTaken)
			}
			view := memberView(a, reviewerPlace)
			step, _ := stepAt(view, view.At)
			run, _ := entryRun(tc.state.Runs, view.ID, view.At, step.Role)
			above := supersedingEntry(tc.state.Owed, view.ID, view.At, step.Role, run.Entry)
			place := ReportPlace{Task: view, Place: reviewerPlace, RunsStep: true,
				Own: true, RunTask: run.Task, RunPlace: run.Place}
			if stands := StepStands(place, above, run.Entry); stands != tc.runStands {
				t.Errorf("StepStands with entry %d and superseding entry %d = %t, want %t", run.Entry, above, stands, tc.runStands)
			}
		})
	}

	task.At = acceptancePlace
	if memberStanding(task, reviewerPlace) {
		t.Fatal("memberStanding still selected the reviewer after the task moved to acceptance")
	}
}
