package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// A states fail of an attester whose failed inputs are all on main (the inputs its report named,
// or every input where it named none) moves nothing and ends no run: no return can take merged
// work back. It tells the owner once, naming those inputs, the twin of the FAILED_INPUTS_ON_MAIN
// refusal the same fail verdict would get, since a decision cannot refuse.
func TestTestingFailOfInputsOnMainMovesNothing(t *testing.T) {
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

	for _, c := range []struct {
		name   string
		start  State
		event  Event
		joined []Input
		inputs string
	}{
		{"every input, where the report named none, of one input on main", onlyA, NewReport(200, readA), []Input{{Key: "a", Head: "a1"}}, "a"},
		{"every input, where the report named none, of inputs all on main", bothMerged, NewReport(200, statesC(nil)), bothInputs, "a, b"},
		{"the named input, merged after the report was taken", mergedSince, NewTesting(300, CauseState, TestingWait{}), bothInputs, "a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, c.event)
			if len(effects) != 1 || effects[0].Kind != EffectNotice {
				t.Fatalf("the decision emitted\n%s\nwant one notice to the owner, and no end of the tester's run, no owed task", encoded(effects))
			}
			n := effects[0].Notice
			why := "the check states fail task c of LEG-7 at c1, and the work of every input the fail names (" + c.inputs + ") is already on main, " +
				"so no input is sent back and nothing moves: these checks do not pass at c1: unit: no (failed)"
			if n.To != owner || n.Kind != NoticePhaseFinished || n.Task != "c" || n.Place != 1 || n.Role != Tester || n.Phase != Testing ||
				n.Head != "c1" || n.Why != why || !reflect.DeepEqual(n.Failing, []FailingCheck{{Check: "unit", State: "no", Reason: "failed"}}) {
				t.Errorf("the notice is %s, want the tester's phase-finished notice to the owner of task c at c1 naming unit's fail, why %q", encoded(n), why)
			}
			if want := joinedAt(c.start.Tasks, "c1", c.joined); !reflect.DeepEqual(got.Tasks, want) {
				t.Errorf("the tasks are\n%s\nwant\n%s\nas the report left them: nothing moves", encoded(got.Tasks), encoded(want))
			}
			if want := putTold(c.start.Told, Told{Kind: ToldTestingOnMain, Key: "LEG-7:3:c:1:200"}); !reflect.DeepEqual(got.Told, want) {
				t.Errorf("Told is %s, want %s, so the owner is told once", encoded(got.Told), encoded(want))
			}
			if !slices.ContainsFunc(got.Rows, func(r Row) bool { return r.Task == "c" && r.SerialKnown && r.Verdict == "" && r.Completed == 200 }) {
				t.Errorf("the rows are %s, want c's row still the report's, with no verdict", encoded(got.Rows))
			}
			again, more := Step(got, NewTesting(400, CauseState, TestingWait{}))
			if more != nil || !reflect.DeepEqual(again, got) {
				t.Errorf("a later state event emitted\n%s\nand left\n%s\nwant nothing: the owner is told once", encoded(more), encoded(again))
			}
		})
	}
}

// joinedAt is tasks with task c joined at head on inputs, as a report's ancestry read joins it
// (rule 17); nothing else of them changes.
func joinedAt(tasks []Task, head string, inputs []Input) []Task {
	tasks = slices.Clone(tasks)
	if i, ok := taskIndex(tasks, "c"); ok {
		tasks[i].JoinedHead, tasks[i].JoinedInputs = head, inputs
	}
	return tasks
}
