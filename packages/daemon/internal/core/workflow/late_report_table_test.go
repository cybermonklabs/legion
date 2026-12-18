package workflow

import (
	"slices"
	"testing"
)

// lateReportState is the copy's Faults/LateReportTaken.lean lateState, and with completed its currentState: a
// implements, passed at a1, its own pull request merged; c attests a and waits for attestation at its reviewer's
// place after the review returned a (its evidence holds c's fail of a), its own pull request open at c1; the
// reviewer's row requested changes at c1 and is not completed, or with completed is completed at 50 and c waits
// for nothing.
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

// Row 7 refuses a current report whose failure names only work on main, and takes a late one as main takes it
// (LEGION 2026-12-18 17:14Z): the copy's Faults/LateReportTaken.lean controls, case by case. The late report of a
// failure of merged a is taken (its step is recorded, nothing refused); the same report once the row completed is
// current and refused FAILED_INPUTS_ON_MAIN, alone; and with a's pull request open the late report is taken. The
// whole effect list of each is the copy's to answer (TestStepAgreesWithLean/late_report_of_merged_input_taken).
//
// The fault it catches is row 7's refusal reaching a late report (ClassifyC's row 5a.1).
func TestRowSevenRefusesACurrentReportOfMergedWorkAndTakesALateOne(t *testing.T) {
	t.Parallel()
	report := Report{Key: "rev-late", Claim: "v", Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1,
		Commit: "c1", Summary: "review", Body: `{"review":1}`, Write: WriteWritten, Record: "rec-rev", Version: 1,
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
