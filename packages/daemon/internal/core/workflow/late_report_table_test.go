package workflow

import (
	"reflect"
	"slices"
	"testing"
)

func lateReportState(completed, aMerged bool) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true, Type: TypeImplementation}
	review := LineStep{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true, Type: TypeReview}
	merge := LineStep{Phase: Merging, Role: Merger, Claim: "merger"}
	a := Task{ID: "a", Line: []LineStep{impl}, At: 1, State: TaskPassed, PassedHead: "a1", JoinedHead: "a1",
		JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestOpen, PullHead: "a1"}
	if aMerged {
		a.PullState = PullRequestMerged
	}
	c := Task{ID: "c", Line: []LineStep{review, merge}, At: 1, State: TaskRunning, Needs: []string{"a"},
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

func TestReviewFailureOfMergedInputMustBeACompletionOfTheRunningStep(t *testing.T) {
	t.Parallel()
	report := Report{Key: "rev-late", Claim: "v", Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1,
		Commit: "c1", Verdict: VerdictFail, Summary: "review", Body: `{"review":1}`, Record: "rec-rev", Version: 1,
		Session: "s-rev"}
	for _, tc := range []struct {
		name               string
		completed, aMerged bool
		code               string
	}{
		{name: "late, a merged after its return", aMerged: true, code: "ATTESTATION_WAITING"},
		{name: "control: current, a merged", completed: true, aMerged: true},
		{name: "control: late, a still open", code: "ATTESTATION_WAITING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := lateReportState(tc.completed, tc.aMerged)
			start.Rows[0].Decision.Review = 42
			got, effects := Step(start, NewReport(200, report))
			if tc.code != "" {
				if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Code != tc.code ||
					!reflect.DeepEqual(got, refused(start, effects[0].ID)) {
					t.Fatalf("effects %v, refusal %q; want only %s with no state change", effectKinds(effects), refusalOf(effects), tc.code)
				}
				return
			}
			if row := rowAt(got.Rows, "c", 1, Reviewer); row.Verdict != VerdictFail || row.Decision.State != DecisionChangesRequested ||
				row.Decision.Entry != 1 || row.Decision.Review != 0 || row.Decision.Head != "c1" || row.Report != report.Body {
				t.Errorf("current completion did not record the failure at c1: %+v", row)
			}
			if refusalOf(effects) != "" || !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectEndStep && e.Step.Task == "c" && e.Step.Result == ResultFailed && e.Step.ReturnedTo == 0
			}) || got.Tasks[0].Pass != 0 {
				t.Errorf("current completion did not end the failed review without returning a: %v", effectKinds(effects))
			}
		})
	}
}
