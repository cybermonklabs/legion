package workflow

import (
	"slices"
	"testing"
)

// A persisted incomplete review may already have returned its input before the report arrives.
func lateReportState(completed, aMerged bool) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	review := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Type: TypeReview}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "merger"}
	a := Task{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskPassed, PassedHead: "a1", JoinedHead: "a1",
		JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestOpen, PullHead: "a1"}
	if aMerged {
		a.PullState = PullRequestMerged
	}
	c := Task{ID: "c", Line: []LineStep{review, merge}, At: 1, State: TaskRunning, Needs: []string{"a"}, AttestationTargets: []string{"a"},
		Wait: WaitAttestation, JoinedHead: "c1", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1,
		PullState: PullRequestOpen, PullHead: "c1"}
	row := Row{Task: "c", Place: 1, Role: Reviewer, Record: "rec-rev",
		Decision: ReviewDecision{State: DecisionChangesRequested, Head: "c1", Body: "fix a"}}
	if completed {
		c.Wait, row.Completed = "", 50
	}
	return State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true, MovedAt: 100,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "c1", Repo: "o/r", Number: 12, Task: "c", MergeState: "clean"},
		Tasks:       []Task{a, c},
		Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true}},
		Rows: []Row{row},
		Evidence: []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1",
			ReadHead: "c1", Verdict: VerdictFail}},
	}
}

// Keep the current and late paths separate: a new verdict cannot return merged work, but a
// late handoff may still be attached to the run that had already returned it.
func TestRowSevenRefusesACurrentReportOfMergedWorkAndTakesALateOne(t *testing.T) {
	t.Parallel()
	report := Report{Key: "rev-late", Claim: "v", Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1,
		Commit: "c1", Verdict: VerdictFail, Summary: "review", Body: `{"review":1}`, Record: "rec-rev", Version: 1,
		Session: "s-rev"}
	for _, tc := range []struct {
		name               string
		completed, aMerged bool
		code               string
	}{
		{name: "late, a merged after its return", aMerged: true},
		{name: "control: current, a merged", completed: true, aMerged: true, code: "FAILED_INPUTS_ON_MAIN"},
		{name: "control: late, a still open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, effects := Step(lateReportState(tc.completed, tc.aMerged), NewReport(200, report))
			var kinds []EffectKind
			code := ""
			for _, e := range effects {
				kinds = append(kinds, e.Kind)
				if e.Kind == EffectRefuse {
					code = e.Refuse.Code
				}
			}
			taken := code == "" && slices.Contains(kinds, EffectReportStep)
			refusedAlone := code != "" && len(kinds) == 1
			if code != tc.code || tc.code == "" && !taken || tc.code != "" && !refusedAlone {
				t.Fatalf("the report's effects = %v (refusal %q), want refusal %q, and the report's step where it is taken", kinds, code, tc.code)
			}
		})
	}
}
