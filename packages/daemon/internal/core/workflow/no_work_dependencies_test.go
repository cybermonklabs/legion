package workflow

import "testing"

func TestNoWorkNeedsDoNotSupplyAPassedHead(t *testing.T) {
	t.Parallel()
	a := noWorkIssue(true).Tasks[0]
	a.PassedHead = "h1"
	b := Task{ID: "b", Needs: []string{"a"}}
	if inputs, ready := joinInputs([]Task{a, b}, b); ready || len(inputs) != 0 {
		t.Fatalf("join before a passes = %+v, ready %t; want no input and not ready", inputs, ready)
	}
	a.State = TaskDone
	if inputs, ready := joinInputs([]Task{a, b}, b); !ready || len(inputs) != 0 {
		t.Fatalf("join after a passes = %+v, ready %t; want ready with no input", inputs, ready)
	}
}

func TestNoWorkSignOffDoesNotInheritAnOldPullRequest(t *testing.T) {
	t.Parallel()
	s := noWorkIssue(true)
	s.Tasks[0].PullState = PullRequestOpen
	s.Tasks[0].PullHead = "old"
	next, effects := Step(s, NewSignOff(300, "a"))
	if got := next.Tasks[0].State; got != TaskDone {
		t.Errorf("no-work task after sign-off = %s, want done", got)
	}
	if next.OwnState != ownStateVerifying || countKind(effects, EffectVerifyUnmerged) != 1 {
		t.Errorf("issue = %q with effects %s, want one move to verifying", next.OwnState, encoded(effects))
	}
}

func TestFinishedWorkingTasksWithoutAMergeEnterVerifying(t *testing.T) {
	t.Parallel()
	implementation := LineStep{Phase: Implementing, Role: Implementer, Implements: true, Type: TypeImplementation}
	for _, merges := range []bool{false, true} {
		s := State{Issue: issueKey, Tree: treeKey, Tasks: []Task{
			{ID: "a", Line: []LineStep{implementation}, At: 1, State: TaskDone, SkipsMerge: true},
			{ID: "b", Line: []LineStep{implementation}, At: 1, State: TaskDone, SkipsMerge: !merges},
		}}
		wantState, wantEffects := ownStateVerifying, 1
		if merges {
			s.Tasks[1].Line = append(s.Tasks[1].Line, LineStep{Phase: Merging, Role: Merger})
			s.Tasks[1].At = 2
			wantState, wantEffects = "", 0
		}
		got, effects := Step(s, NewSettle(300))
		if n := countKind(effects, EffectVerifyUnmerged); got.OwnState != wantState || n != wantEffects {
			t.Errorf("merges=%t: issue state %q and %d verify effects, want %q and %d",
				merges, got.OwnState, n, wantState, wantEffects)
		}
	}
}

func TestComposedUnmergedCloseWaitsForBoundWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		boundReady bool
		partOf     string
		partsOnly  bool
		want       int
	}{
		{name: "finished part and ready bound work", boundReady: true, partOf: "f", want: 1},
		{name: "unready bound work", partOf: "f"},
		{name: "working task outside the composition", boundReady: true},
		{name: "bound issue awaiting its containing merge", boundReady: true, partOf: "f", partsOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{Issue: issueKey, Tree: treeKey, Attests: true, PartsOnly: tc.partsOnly, Tasks: []Task{
				{ID: "f", State: TaskRunning, Bound: BoundPart{Task: "f", Child: "LEG-8"}, BoundReady: tc.boundReady},
				{ID: "part", PartOf: tc.partOf, At: 1, State: TaskDone,
					Line: []LineStep{{Phase: Implementing, Role: Implementer, Implements: true, Type: TypeImplementation}}},
			}}
			next, effects := Step(s, NewSettle(300))
			if got := countKind(effects, EffectVerifyUnmerged); got != tc.want || (next.OwnState == ownStateVerifying) != (tc.want == 1) {
				t.Fatalf("issue state %q, %d enter-verifying effects, want %d effects", next.OwnState, got, tc.want)
			}
		})
	}
}
