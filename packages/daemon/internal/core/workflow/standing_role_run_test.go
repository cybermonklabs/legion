package workflow

import (
	"reflect"
	"testing"
)

func inputReadsOf(effects []Effect) []ReadInputs {
	var reads []ReadInputs
	for _, e := range effects {
		if e.Kind == EffectReadInputs {
			reads = append(reads, e.Inputs)
		}
	}
	return reads
}

func atTheGateWhereAReviewerStood(standing LineStep, own ...Run) State {
	m := Task{ID: "m", At: 2, State: TaskRunning, Wait: WaitAttestation, PassedHead: "m1", JoinedHead: "m1", JoinAttempt: 2,
		PullState: PullRequestOpen, PullHead: "m1", Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			standing,
			{Phase: Retro, Role: Implementer, Claim: cImplementer},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		}}
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, Tasks: []Task{m},
		PullRequest: PullRequest{State: PullRequestOpen, Head: "m1", Number: 12, Task: "m"},
		Rows:        []Row{{Task: "m", Place: 2, Role: standing.Role, Claim: standing.Claim, Verdict: VerdictPass, Commit: "m1", Completed: 200}},
		Runs: append([]Run{
			{Task: "m", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 4, Given: true, Ended: true},
			{Task: "m", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 3, Given: true, Ended: true},
		}, own...)}
}

func TestTheAncestryReadNamesTheRunOfTheStepNowAtThePlace(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		standing LineStep
		run      Run
	}{
		{"the owner's acceptance, whose run has entry 0", LineStep{Phase: Accepting, Role: Architect, Claim: owner, Owner: true},
			Run{Task: "m", Place: 2, Role: Architect, Claim: owner, Ended: true}},
		{"a tester's first entry", LineStep{Phase: Testing, Role: Tester, Claim: cTester},
			Run{Task: "m", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true, Ended: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(atTheGateWhereAReviewerStood(c.standing, c.run), NewSettle(300))
			want := []ReadInputs{{Task: "m", Attempt: 2, Position: 2, Entry: c.run.Entry}}
			if reads := inputReadsOf(effects); !reflect.DeepEqual(reads, want) {
				t.Errorf("the settle reads %+v; want %+v, the run of the step at the place and not the reviewer's of entry 3 that stood there before", reads, want)
			}
			if m := got.Tasks[0]; m.At != 2 || m.Wait != WaitAttestation {
				t.Errorf("task m = %+v; want it at place 2, waiting for the read", m)
			}
		})
	}
}

func TestATaskWhoseStandingStepHasNoRunReturnsWhateverRanAtItsPlaceBefore(t *testing.T) {
	t.Parallel()
	start := atTheGateWhereAReviewerStood(LineStep{Phase: Testing, Role: Tester, Claim: cTester})
	got, effects := Step(start, NewSettle(300))
	if reads := inputReadsOf(effects); len(reads) != 0 {
		t.Errorf("the settle reads %+v; want no read, since the tester that stands at place 2 has no run to name", reads)
	}
	if m := got.Tasks[0]; m.At != 1 || m.State != TaskRunning || m.Wait != "" || m.Pass != 1 {
		t.Errorf("task m = %+v; want it back at its implementation, as a task with no run at its place", m)
	}
}

func TestAnAttesterThatNeverRanStartsWhateverRanAtItsPlaceBefore(t *testing.T) {
	t.Parallel()
	start := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		Tasks: []Task{
			{ID: "a", Line: implementing(cImplA), At: 1, State: TaskDone, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, ReadComparedKnown: true},
			{ID: "c", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}}, At: 1, State: TaskRunning,
				Wait: WaitAttestation, Needs: []string{"a"}},
		},
		Runs: []Run{
			{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 3, Given: true, Ended: true},
		}}
	got, effects := Step(start, NewSettle(300))
	started := 0
	for _, e := range effects {
		if e.Kind == EffectStartCarriedTask && e.CarriedTask == "c" {
			started++
		}
	}
	if c := got.Tasks[1]; started != 1 || c.Wait != "" || c.JoinAttempt != 1 {
		t.Errorf("task c = %+v with %d starts (effects %+v); want its tester started once, since only a reviewer ran at its place", c, started, effects)
	}
}

func TestAnInputsHeadIsToldToTheWorkerOfTheStandingStep(t *testing.T) {
	t.Parallel()
	attested := Task{ID: "k", State: TaskDone, At: 1, Needs: []string{"a"}, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "LEG-7/k", Attests: true}}}
	reviewed := Run{Task: "m", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 3, Given: true, Ended: true}
	implemented := Run{Task: "m", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true, Ended: true}
	for _, c := range []struct {
		name string
		wait string
		runs []Run
		want Run
	}{
		{"the tester at the place", "", []Run{implemented, reviewed, {Task: "m", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true}},
			Run{Claim: cTester, Role: Tester}},
		{"the implementer before it, while the tester waits for its agent", WaitAgent, []Run{implemented, reviewed},
			Run{Claim: cImplementer, Role: Implementer}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, Runs: c.runs,
				Tasks: []Task{
					{ID: "a", Line: implementing(cImplA), At: 1, State: TaskDone, PassedHead: "a1"},
					attested,
					{ID: "m", At: 2, State: TaskRunning, Wait: c.wait, Needs: []string{"a"}, Line: []LineStep{
						{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
						{Phase: Testing, Role: Tester, Claim: cTester},
					}},
				},
				Evidence: []Attestation{{Task: "a", Attester: "k", Position: 1, Entry: 1, SourceHead: "a1", ReadHead: "k1", Verdict: VerdictPass}}}
			_, effects := Step(start, NewSettle(300))
			var told []Run
			for _, e := range effects {
				if e.Kind == EffectTell && e.Tell.Task == "m" {
					told = append(told, Run{Claim: e.Tell.Claim, Role: e.Tell.Role})
				}
			}
			if !reflect.DeepEqual(told, []Run{c.want}) {
				t.Errorf("the attested head of task a is told to %+v; want %+v alone, and not the reviewer that stood at place 2 before", told, c.want)
			}
		})
	}
}
