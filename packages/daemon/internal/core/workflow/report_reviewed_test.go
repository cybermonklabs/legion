package workflow

import (
	"slices"
	"testing"
)

// m implements and then reviews, standing at its review step, its reviewer's run given at entry 1
// under claim v. Where m's work is on main, the report alone decides its review step (githubDecides
// false, spec v135, "A review round"), so the reviewer's completion moves the step and is the review
// the history holds as read: the commit it names, m2, becomes the row's reviewed commit and is filed
// in the row's reviews under the run's claim and entry, as the engine's recordReview files the
// builtin reviewer's (workflow/review_round.go, record.RecordReview). Its control keeps m's work off
// main: GitHub decides, the completion meets an undecided round and moves nothing, and no reviewed
// commit is written, as before (the reviewer's own review on GitHub records it there).
//
// The fault it catches is a report-decided review that moves the step and records no reviewed
// commit, so the next round reads the whole change, or one GitHub's review left behind.
func TestAReportDecidedReviewRecordsTheCommitItRead(t *testing.T) {
	t.Parallel()
	start := msImplementing(PullRequestOpen, []LineStep{msImplStep("i"), msReviewStep}, 2, Reviewer, "v", ReviewDecision{}, nil, false)
	for _, onMain := range []bool{true, false} {
		got, effects := Step(onMainFact(start, onMain, "m"), wovReview("m", "m2", ""))
		if i := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectRefuse }); i >= 0 {
			t.Fatalf("on main %t: the reviewer's completion was refused: %+v", onMain, effects[i])
		}
		row := rowAt(got.Rows, "m", 2, Reviewer)
		m, _ := taskOf(got.Tasks, "m")
		if !onMain {
			if m.At != 2 || row.ReviewedHead != "" || len(row.Reviews) != 0 {
				t.Errorf("off main: m at %d, reviewed commit %q, reviews %+v; want m at its review step and nothing recorded: GitHub decides",
					m.At, row.ReviewedHead, row.Reviews)
			}
			continue
		}
		if m.At == 2 && m.State == TaskRunning {
			t.Fatalf("on main: m still stands at its review step; want the report to move it")
		}
		want := []ReviewRead{{Claim: "v", Head: "m2", Entry: 1}}
		if row.ReviewedHead != "m2" || !slices.Equal(row.Reviews, want) {
			t.Errorf("on main: the reviewer's row holds reviewed commit %q, reviews %+v; want m2 and %+v: the report decides, so it is the review read",
				row.ReviewedHead, row.Reviews, want)
		}
	}
}
