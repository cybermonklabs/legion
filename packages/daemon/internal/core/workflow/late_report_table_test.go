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

// Row 7 takes a current report whose failure names only work on main as standing, recording a defect
// of that work (R7), and takes a late one as main takes it, recording none: the copy's
// Faults/LateReportTaken.lean controls, case by case, with R7's answer for the current report. The
// late report of a failure of merged a is taken (its step is recorded, no defect, nothing refused);
// the same report once the row completed is current: it is taken, a's defect is recorded and c's step
// ends; and with a's pull request open the late report is taken. The late report's whole effect list
// is the copy's to answer (TestStepAgreesWithLean/late_report_of_merged_input_taken).
//
// The faults it catches are R7's defect reaching a late report, whose failure the review already took
// (ClassifyC's row 5a.1 was the refusal reaching it), and a current report of merged work refused or
// recording no defect.
func TestRowSevenTakesACurrentReportOfMergedWorkWithItsDefectAndALateOneWithout(t *testing.T) {
	t.Parallel()
	report := Report{Key: "rev-late", Claim: "v", Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1,
		Commit: "c1", Summary: "review", Body: `{"review":1}`, Record: "rec-rev", Version: 1,
		Session: "s-rev"}
	for _, tc := range []struct {
		name               string
		completed, aMerged bool
		// step is the effect that records the report's step where it is taken; defect says a's
		// defect is recorded.
		step   EffectKind
		defect bool
	}{
		{name: "late, a merged after its return", aMerged: true, step: EffectReportStep},
		{name: "control: current, a merged", completed: true, aMerged: true, step: EffectEndStep, defect: true},
		{name: "control: late, a still open", step: EffectReportStep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, effects := Step(lateReportState(tc.completed, tc.aMerged), NewReport(200, report))
			kinds := effectKinds(effects)
			defects := recordedDefects(effects)
			if slices.Contains(kinds, EffectRefuse) || !slices.Contains(kinds, tc.step) {
				t.Fatalf("the report's effects = %v, want it taken, its step recorded by %s", kinds, tc.step)
			}
			if recorded := len(defects) == 1 && defects[0].Task == "a"; recorded != tc.defect || !recorded && len(defects) != 0 {
				t.Fatalf("the report recorded the defects %+v, want a's defect %t", defects, tc.defect)
			}
		})
	}
}

// A late review's effect carries the reviewer's report as the step took it, and the record that
// holds it, also where the same step's settle joins the reviewed task again and clears its
// reviewer's row (rejoinAttester, rejoinedRow): the runner tells what the effect carries and reads
// no row back (the runner's lateReview), since the row it would read is the cleared one. In
// lateReportState a passed at a1, so c's join is ready once c's reviewer reports at c1: the report
// tells a's implementer, and the settle joins c again at attempt 2.
//
// The faults it catches: the effect built from the row after the settle cleared it, or without the
// row's record.
func TestALateReviewWhoseStepJoinsItsTaskAgainCarriesTheWholeReport(t *testing.T) {
	t.Parallel()
	report := Report{Key: "rev-late", Claim: "v", Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1,
		Commit: "c1", Summary: "review", Body: `{"review":1}`, Record: "rec-rev", Version: 1, Session: "s-rev"}
	next, effects := Step(lateReportState(false, false), NewReport(200, report))
	want := LateReview{Claim: "i", Role: Implementer, Task: "a", Reviewed: "c",
		Report: Handoff{Word: "review", Version: 1, Role: Reviewer, Session: "s-rev", Head: "c1", Summary: "review", Body: `{"review":1}`,
			Record: "rec-rev"},
		ReviewHead: "c1", ReviewBody: "fix a"}
	var late []LateReview
	joined := false
	for _, e := range effects {
		switch e.Kind {
		case EffectLateReview:
			late = append(late, e.Late)
		case EffectJoin:
			joined = joined || e.Join.Task == "c" && e.Join.Attempt == 2
		}
	}
	if len(late) != 1 || late[0] != want || !joined {
		t.Fatalf("the late report's effects = %+v, want one late review %+v and c joined again at attempt 2", effects, want)
	}
	c, _ := taskOf(next.Tasks, "c")
	row := rowAt(next.Rows, "c", 1, Reviewer)
	if c.Wait != WaitJoin || c.JoinAttempt != 2 || row.Completed != 200 || row.Commit != "" || row.Record != "" || row.Report != "" ||
		row.Version != 0 || row.Session != "" || row.Decision.State != "" {
		t.Fatalf("c = %+v with its reviewer's row %+v, want c waiting for its join at attempt 2 and the row cleared to its completion", c, row)
	}
}
