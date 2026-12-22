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

func TestALegacyNeedWithNoPlanStepsStillContributesItsHead(t *testing.T) {
	t.Parallel()
	retro := LineStep{Phase: Retro, Role: Implementer}
	merge := LineStep{Phase: Merging, Role: Merger}
	report := LineStep{Phase: Testing, Role: Tester, Type: TypeTesting}
	for _, tc := range []struct {
		name string
		line []LineStep
		want bool
	}{
		{"synthetic retro and merge", []LineStep{retro, merge}, true},
		{"synthetic merge only", []LineStep{merge}, true},
		{"report-only step with a retained merge", []LineStep{report, retro, merge}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Task{ID: "a", Line: tc.line, At: int64(len(tc.line)), State: TaskDone, PassedHead: "ha"}
			b := Task{ID: "b", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "t", Attests: true}},
				At: 1, State: TaskRunning, Needs: []string{"a"}, JoinedHead: "old"}
			s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Attests: true, Tasks: []Task{a, b}}
			inputs, ready := joinInputs(s.Tasks, b)
			if !ready || tc.want && (len(inputs) != 1 || inputs[0] != (Input{Key: "a", Head: "ha"})) ||
				!tc.want && len(inputs) != 0 {
				t.Errorf("join inputs = %+v, ready %t; want ready with a at ha: %t", inputs, ready, tc.want)
			}
			_, effects := Step(s, NewSettle(300))
			if joins := joinsOf(effects, "b"); (len(joins) == 1) != tc.want || len(joins) > 1 {
				t.Errorf("settle joins for b = %+v; want one join for the changed head: %t", joins, tc.want)
			}
		})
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
