package workflow

import "testing"

func correctiveState(fixChecker, fixPassHead string) (State, Task) {
	aImpl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Agent: "impl-a"}
	aCheck := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Agent: "rev-a"}
	a := Task{ID: "a", Line: []LineStep{aImpl, aCheck}, At: 2, State: TaskDone, PassedHead: "ha",
		PullState: PullRequestMerged, PullHead: "ha", PassedHeadOnMain: true}
	fixImpl := LineStep{Phase: Implementing, Role: Implementer, Claim: "f", Implements: true, Agent: "impl-fix"}
	fixCheck := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true, Agent: fixChecker}
	fix := Task{ID: "fix", Needs: []string{"a"}, Line: []LineStep{fixImpl, fixCheck, {Phase: Merging, Role: Merger, Claim: "m"}},
		At: 2, State: TaskRunning, Wait: WaitAttestation, PassedHead: "hf", JoinedHead: "hf", PullState: PullRequestOpen, PullHead: "hf",
		JoinedInputs: []Input{{Key: "a", Head: "ha"}, {Key: "attestation:a:a:2", Head: "ha"}, {Key: "head:fix", Head: "hf"}},
		ReadCompared: []Input{{Key: "a", Head: "ha"}, {Key: "attestation:a:a:2", Head: "ha"}}, ReadComparedKnown: true}
	s := State{Issue: "LEG-7", Generation: 2, Attests: true, Tasks: []Task{a, fix},
		Rows:     []Row{{Task: "fix", Place: 2, Role: Tester, Claim: "t", Commit: "hf", Completed: 90, Record: "fix-test", Version: 1, Verdict: VerdictPass}},
		Runs:     []Run{{Task: "fix", Place: 2, Role: Tester, Claim: "t", Entry: 1, Given: true}},
		Evidence: []Attestation{{Task: "a", Attester: "a", Position: 2, SourceHead: "ha", ReadHead: "ha", Verdict: VerdictPass}}}
	if fixPassHead != "" {
		s.Evidence = append(s.Evidence, Attestation{Task: "fix", Attester: "fix", Position: 2, Entry: 1,
			SourceHead: fixPassHead, ReadHead: fixPassHead, Verdict: VerdictPass})
	}
	return s, fix
}

func TestACorrectiveMergeRechecksIndependenceOnTheWorkItIncludes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		checker  string
		passHead string
		want     bool
	}{
		{name: "only the original merge's independent pass of a stands", checker: "test-fix"},
		{name: "fix's only pass is its own author's", checker: "impl-fix", passHead: "hf"},
		{name: "fix's independent pass is for its old head", checker: "test-fix", passHead: "old-hf"},
		{name: "fix holds an independent pass of its current head", checker: "test-fix", passHead: "hf", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, fix := correctiveState(tc.checker, tc.passHead)
			if got := mergedImplementations(s.Tasks, fix); len(got) != 1 || got[0] != "fix" {
				t.Fatalf("the corrective merge includes %v; want fix alone: a, already on main, is not work this merge includes", got)
			}
			if got := independentlyAttested(s, fix); got != tc.want {
				t.Errorf("independentlyAttested(corrective merge) = %t, want %t", got, tc.want)
			}
			got, effects := Step(s, NewSettle(100))
			mergers := 0
			for _, e := range effects {
				if e.Kind == EffectOweTask && e.Owe.Task == "fix" && e.Owe.Role == Merger {
					mergers++
				}
			}
			fix = taskIn(t, got, "fix")
			if tc.want {
				if mergers != 1 || fix.At != 3 || fix.Wait != "" {
					t.Errorf("fix owes %d mergers at step %d with wait %q, want one merger at step 3", mergers, fix.At, fix.Wait)
				}
			} else if mergers != 0 || fix.At != 2 || fix.Wait != WaitAttestation {
				t.Errorf("fix owes %d mergers at step %d with wait %q, want step 2 held for attestation", mergers, fix.At, fix.Wait)
			}
		})
	}
}
