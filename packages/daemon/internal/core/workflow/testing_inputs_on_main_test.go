package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// A states fail of an attester whose failed inputs are all on main (the inputs its report named,
// or every input where it named none) stands, as main's fail verdict does: a defect is recorded for
// each of those inputs at the commit the report names, no input is sent back, and the attester's
// step ends failed and goes on. A later state event decides nothing more.
func TestTestingFailOfInputsOnMainStands(t *testing.T) {
	t.Parallel()
	unitFails := statesHeld("c", "c1", true, []string{"unit"}, no("unit", "failed"))
	// onlyA is attesting with task c attesting a alone, a's own pull request merged to main.
	onlyA := with(attesting(), func(s *State) {
		s.Tasks = []Task{s.Tasks[0], s.Tasks[2]}
		s.Tasks[0].PullState = PullRequestMerged
		s.Tasks[1].Needs, s.Tasks[1].JoinedInputs = []string{"a"}, []Input{{Key: "a", Head: "a0"}}
		s.Runs = []Run{s.Runs[0], s.Runs[2]}
		s.Tested = []TestedStates{unitFails}
	})
	readA := statesC(func(r *Report) { r.Read.Inputs = []Input{{Key: "a", Head: "a1"}} })
	bothMerged := with(attesting(), func(s *State) {
		s.Tasks[0].PullState, s.Tasks[1].PullState = PullRequestMerged, PullRequestMerged
		s.Tested = []TestedStates{unitFails}
	})
	failA := statesC(func(r *Report) { cFail(r); r.FailedTasks = []string{"a"} })
	// mergedSince is c waiting on its fail naming a, taken while a's pull request was open, once a
	// merged to main and the states reached the fence.
	mergedSince := with(cWaiting(failA, 2, unitFails), func(s *State) { s.Tasks[0].PullState = PullRequestMerged })
	defect := func(failed, summary string) Defect {
		return Defect{Task: failed, Role: Tester, Head: "c1", Why: "Step 1 (tester) of task c of LEG-7 failed task " + failed +
			", whose work is already on main, so no return can take it back. Its report (record rec-c): " + summary}
	}

	for _, c := range []struct {
		name    string
		start   State
		event   Event
		defects []Defect
	}{
		{"every input, where the report named none, of one input on main", onlyA, NewReport(200, readA), []Defect{defect("a", "tests pass")}},
		{"every input, where the report named none, of inputs all on main", bothMerged, NewReport(200, statesC(nil)),
			[]Defect{defect("a", "tests pass"), defect("b", "tests pass")}},
		{"the named input, merged after the report was taken", mergedSince, NewTesting(300, CauseState, TestingWait{}), []Defect{defect("a", "tests fail")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, c.event)
			if defects := recordedDefects(effects); !reflect.DeepEqual(defects, c.defects) {
				t.Errorf("the decision recorded the defects %+v, want %+v", defects, c.defects)
			}
			if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask }) {
				t.Errorf("the decision emitted\n%s\nwant no owed task: no input on main is sent back", encoded(effects))
			}
			ends := slices.DeleteFunc(slices.Clone(effects), func(e Effect) bool { return e.Kind != EffectEndStep })
			if len(ends) != 1 || ends[0].Step.Task != "c" || ends[0].Step.Result != ResultFailed || ends[0].Step.ReturnedTo != 0 {
				t.Errorf("the decision ended the runs %s, want c's tester's run ended failed, returning nowhere", encoded(ends))
			}
			if task := taskIn(t, got, "c"); task.State != TaskPassed || task.Wait != "" || task.Pass != 0 {
				t.Errorf("task c is %s at pass %d, waiting for %q; want it gone on past its one step, passed at pass 0", task.State, task.Pass, task.Wait)
			}
			for _, failed := range c.defects {
				if input := taskIn(t, got, failed.Task); input.State != TaskDone && input.State != TaskPassed || input.Pass != 0 {
					t.Errorf("input %s is %s at pass %d, want it left where it stood: its work is on main", failed.Task, input.State, input.Pass)
				}
			}
			if row, ok := rowOf(got.Rows, "c", 1, Tester); !ok || !row.MainFailureRecorded || row.Verdict != "" || !row.SerialKnown {
				t.Errorf("c's tester's row is %s, want the report's, with no verdict, keeping the failure on main", encoded(row))
			}
			again, more := Step(got, NewTesting(400, CauseState, TestingWait{}))
			if more != nil || !reflect.DeepEqual(again, got) {
				t.Errorf("a later state event emitted\n%s\nand left\n%s\nwant nothing: the fail was decided once", encoded(more), encoded(again))
			}
		})
	}
}
