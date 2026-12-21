package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// LEGION-208 runs `implementer tester reviewer` (reviewingRun), its reviewer at work on pull request
// #42. A push moves #42 from head to headTwo, and the reviewer completes at headTwo (h1). Then a
// person requests changes on GitHub, having read head (h2). Where the base of the task's branch
// holds head, the task's work is on main and the report alone decides its step (githubDecides): the
// request is told and decides nothing.
//
//   - The report a pass: it passes the step. Both records of what the review read then name the
//     report's head, headTwo: the history the next round reads (the reviewer's row's reviewed
//     commit) and the end of the review step's run, which ends passed, never at the head of
//     GitHub's request beside the report.
//   - The report a fail: the fail of work on main stands and the task goes on (settleByReport), and
//     the review step's run ends failed, at the report's head, not passed as the move would name it.
//   - The control keeps the work off main: GitHub decides, the request sends the work back, and the
//     run ends at the head the request read, head, as before.
//
// The fault it catches is a report-decided move that ends the review's run at the head of a GitHub
// decision (reviewedCommitOf), apart from the history the same move records, or that names a
// standing fail of work on main as a pass.
func TestAReportDecidedPassEndsItsRunAtTheReportsHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		onBase  bool
		verdict string
	}{
		{name: "a pass, its passed head on the base", onBase: true, verdict: "pass"},
		{name: "a fail, its passed head on the base", onBase: true, verdict: "fail"},
		{name: "control: no answer of the read of the base", verdict: "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := reviewingRun(t)
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			if tc.onBase {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					ctx, records := t.Context(), record.NewStore()
					generation, task, err := countedTask(ctx, tx, "LEGION-208")
					if err != nil {
						return err
					}
					if err := records.SetPassedHead(ctx, tx, "LEGION-208", generation, task, "head"); err != nil {
						return err
					}
					wrote, err := records.SetPassedHeadOnBase(ctx, tx, "LEGION-208", generation, task, "head")
					if err == nil && !wrote {
						t.Fatalf("the base ancestry of %s at head was not recorded", task)
					}
					return err
				})
			}
			applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch("LEGION-208"), Before: "head", HeadSHA: headTwo})
			row := phaseRowOf(t, pool, claim.RoleReviewer)
			row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary, row.CompletedAt = headTwo, "review-1", 1, tc.verdict, "reviewed", stepClock
			seedPhase(t, pool, row)
			applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1,
				State: "changes_requested", CommitID: "head", HeadSHA: headTwo, Author: "a-writer", AuthorCanWrite: true, Body: "Rename the widget."})
			_, end := runRecords(t, pool, 3, 1)
			if end == nil {
				t.Fatalf("LEGION-208's records hold no end of the review step's run")
			}
			ended, result := commitOf(end.EndCommit), commitOf(end.Result)
			got := issueOf(t, pool, engine, "LEGION-208").Phase
			if !tc.onBase {
				if got != phase.Implementing || ended != "head" {
					t.Fatalf("with the work off main LEGION-208 stands in %s and its review step ends at %q; want implementing and head: GitHub's request decides",
						got, ended)
				}
				return
			}
			if got == phase.Reviewing || got == phase.Implementing {
				t.Fatalf("with the work on main LEGION-208 stands in %s; want the report to move it on", got)
			}
			want := string(ResultPassed)
			if tc.verdict == "fail" {
				want = string(ResultFailed)
			}
			if reviewed := phaseRowOf(t, pool, claim.RoleReviewer).ReviewedHead; reviewed != headTwo || ended != headTwo || result != want {
				t.Fatalf("with the work on main the reviewed commit is %q and the review step ends %s at %q; want both at %s, the report's head, "+
					"and the run %s", reviewed, result, ended, headTwo, want)
			}
		})
	}
}
