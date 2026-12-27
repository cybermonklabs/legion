package workflow

import "testing"

// correctiveState is the merge of a corrective task fix after a was delivered and its only
// independent check failed it. a stands on main, and the evidence holds the ORIGINAL merge's
// independent pass of a — the wrong object for this merge. fix implements the correction; its
// checker is named by the case.
func correctiveState(fixChecker string, fixPassed bool) (State, Task) {
	aImpl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Agent: "impl-a"}
	aCheck := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Agent: "rev-a"}
	a := Task{ID: "a", Line: []LineStep{aImpl, aCheck}, At: 2, State: TaskDone, PassedHead: "ha",
		PullState: PullRequestMerged, PullHead: "ha"}
	fixImpl := LineStep{Phase: Implementing, Role: Implementer, Claim: "f", Implements: true, Agent: "impl-fix"}
	fixCheck := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true, Agent: fixChecker}
	fix := Task{ID: "fix", Needs: []string{"a"}, Line: []LineStep{fixImpl, fixCheck, {Phase: Merging, Role: Merger, Claim: "m"}},
		At: 2, State: TaskRunning, PassedHead: "hf"}
	s := State{Attests: true, Tasks: []Task{a, fix},
		Evidence: []Attestation{{Task: "a", Attester: "a", Position: 2, SourceHead: "ha", ReadHead: "ha", Verdict: VerdictPass}}}
	if fixPassed {
		s.Evidence = append(s.Evidence, Attestation{Task: "fix", Attester: "fix", Position: 2, SourceHead: "hf", ReadHead: "hf", Verdict: VerdictPass})
	}
	return s, fix
}

// TestACorrectiveMergeRechecksIndependenceOnTheWorkItIncludes reads the decision on the work a
// corrective merge actually includes. The planted fault is the first row: the original merge's
// independent pass of a is present, and fix holds no pass at all, so a decision that asked "does
// some independent pass exist" would release it. It must be refused. The author's own pass of fix
// must be refused too, and only an independent pass of fix itself releases the merge.
//
// Two checks refuse the original pass, and each masks the other: it is a pass of another task, and
// it is not current for fix's head. Removing only the task filter leaves this test green because
// the head check still refuses it; only a decision that drops both goes red. Do not simplify the
// head check away on the belief that the task filter carries this case.
func TestACorrectiveMergeRechecksIndependenceOnTheWorkItIncludes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		checker string
		passed  bool
		want    bool
	}{
		{name: "only the original merge's independent pass of a stands", checker: "test-fix"},
		{name: "fix's only pass is its own author's", checker: "impl-fix", passed: true},
		{name: "fix holds an independent pass of its own", checker: "test-fix", passed: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, fix := correctiveState(tc.checker, tc.passed)
			if got := mergedImplementations(s.Tasks, fix); len(got) != 1 || got[0] != "fix" {
				t.Fatalf("the corrective merge includes %v; want fix alone: a, already on main, is not work this merge includes", got)
			}
			if got := independentlyAttested(s, fix); got != tc.want {
				t.Errorf("independentlyAttested(corrective merge) = %t, want %t", got, tc.want)
			}
		})
	}
}
