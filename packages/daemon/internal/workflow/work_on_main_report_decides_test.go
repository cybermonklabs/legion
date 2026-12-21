package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// On a plan that does not attest, the default task stands in reviewing; it passed at headOne, its
// pull request stays open at headOne, and its reviewer has completed at headOne with no review on
// GitHub, so GitHub's round is stuck undecided. The base of the task's branch holds headOne: its
// work is already on main, and no review on GitHub decides its step (githubDecides). The report alone
// decides it (LEGION's rulings of 2026-12-20 12:06Z, 18:36Z and 18:41Z), whatever GitHub's round
// came to. A maintainer's comment settles the round:
//
//   - the report a pass: the step passes, and the issue moves to accepting;
//   - the report a fail: the fail of the task's own work on main returns nothing. It records a
//     defect of the issue for the reviewer at headOne in the core's words under the core's failure
//     key, the reviewer is told once that its fail stands, and the issue moves on to accepting as
//     after a pass (the workflow core's recordMergedDefects and goesOnFailed).
//
// The control has no answer of the read of the base: GitHub decides the step, its round stays stuck
// undecided, and the issue stays in reviewing, recording nothing.
//
// The fault it catches is settleReview judging GitHub's round for a completed review of work on
// main, which holds the step on a round no review on GitHub may decide.
func TestACompletedReviewOfWorkOnMainIsDecidedByItsReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		onBase  bool
	}{
		{name: "a pass, its passed head on the base", verdict: "pass", onBase: true},
		{name: "a fail, its passed head on the base", verdict: "fail", onBase: true},
		{name: "control: a pass, no answer of the read of the base", verdict: "pass"},
		{name: "control: a fail, no answer of the read of the base", verdict: "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := workBackEngine()
			seedWorkBackIssue(t, pool, headOne)
			standsIn(t, pool, phase.Reviewing, "needs_review")
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}, Cancelled: []string{},
				CheckRuns: []record.AttemptRun{}, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, HandoffCommit: headOne,
				HandoffRecord: "review-1", HandoffVersion: 1, Verdict: tc.verdict, Summary: "the widget is wrong", CompletedAt: stepClock})
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			var task string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				generation, counted, err := countedTask(ctx, tx, "LEGION-208")
				if err != nil {
					return err
				}
				task = counted
				if err := records.SetPassedHead(ctx, tx, "LEGION-208", generation, task, headOne); err != nil || !tc.onBase {
					return err
				}
				wrote, err := records.SetPassedHeadOnBase(ctx, tx, "LEGION-208", generation, task, headOne)
				if err == nil && !wrote {
					t.Fatalf("the base ancestry of %s at %s was not recorded", task, headOne)
				}
				return err
			})
			applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 9, State: "commented",
				CommitID: headOne, HeadSHA: headOne, Author: "maintainer", AuthorCanWrite: true, Body: "a note"})
			got := issuePhase(t, pool)
			if !tc.onBase {
				if got != phase.Reviewing {
					t.Fatalf("with the work not on main, after the comment the issue is in %s, want reviewing: GitHub decides the step, and its round is stuck", got)
				}
				wantDefects(t, pool, "LEGION-208")
				return
			}
			if got != phase.Accepting {
				t.Fatalf("with the work on main, after the comment the issue is in %s, want accepting: the reviewer's report, a %s, decides the step",
					got, tc.verdict)
			}
			var defects []record.Defect
			seedRecord(t, pool, func(tx pgx.Tx) (err error) {
				defects, err = record.NewStore().Defects(t.Context(), tx, "LEGION-208")
				return err
			})
			if tc.verdict == "pass" {
				if len(defects) != 0 {
					t.Fatalf("the reviewer's pass recorded defects %+v, want none", defects)
				}
				return
			}
			if len(defects) != 1 || defects[0].Role != claim.RoleReviewer || defects[0].Head != headOne ||
				!strings.Contains(defects[0].Text, fmt.Sprintf("(reviewer) of task %s of LEGION-208 failed task %s, whose work is already on main", task, task)) ||
				!strings.HasSuffix(defects[0].Text, ": the widget is wrong") {
				t.Fatalf("the reviewer's fail of work on main recorded defects %+v, want one for the reviewer at %s in the core's words", defects, headOne)
			}
			var key string
			if err := pool.QueryRow(t.Context(), `select failure_key from defects where issue = 'LEGION-208'`).Scan(&key); err != nil {
				t.Fatalf("read the failure key: %v", err)
			}
			if want := fmt.Sprintf("LEGION-208:1:%s:sjawhar/legion#42:%s", task, headOne); key != want {
				t.Fatalf("the defect's failure key = %q, want the core's %q", key, want)
			}
			words := fmt.Sprintf("The fail of task %s's step at head %s stands, and task %s's own work is already on main, so no return can take that work back. "+
				"Legion recorded a defect of the issue for it, which the issue's next change carries.", task, headOne, task)
			told := 0
			for _, message := range attestationMessages(t, pool, "LEGION-208") {
				if message.Body == words && message.Claim == reviewClaim {
					told++
				}
			}
			if told != 1 {
				t.Fatalf("the reviewer was told %d times that its fail stands, want once: %+v", told, attestationMessages(t, pool, "LEGION-208"))
			}
		})
	}
}

// The root stands at the join of tester+reviewer (joinAt): the join took the tester's pass at
// headTwo, and the reviewer has completed with its verdict pass at headTwo, but the join holds no
// report of the reviewer's step. #42 merged to main at headTwo, so the task's own work is on main. A
// maintainer requests changes on #42 at headTwo. No review on GitHub decides the step: the request
// is told the reviewer once and returns nothing, and the reviewer's report, a pass, is the report of
// its step, which the join takes (reportJoined): the join moves on to accepting. The control has #42
// open: GitHub decides the step, and the request for changes returns the join to implementing.
//
// The fault it catches is a completed reviewer of work on main whose GitHub round is rejected never
// reporting its step, which holds the join for ever.
func TestACompletedJoinedReviewOfWorkOnMainReportsOnARejectedRound(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "#42 merged to main"
		if !merged {
			name = "control: #42 open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := joinAt(t, merged, []int{3},
				func(row *record.PhaseRow) {
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "test-1", 1, "pass", "tested"
					row.CompletedAt = stepClock
				},
				func(row *record.PhaseRow) {
					row.HandoffCommit, row.HandoffRecord, row.HandoffVersion, row.Verdict, row.Summary = headTwo, "review-1", 1, "pass", "reviewed"
					row.CompletedAt = stepClock
				})
			applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 10, State: "changes_requested",
				CommitID: headTwo, HeadSHA: headTwo, Author: "maintainer", AuthorCanWrite: true, Body: "The widget fails."})
			got := issuePhase(t, pool)
			if !merged {
				if got != phase.Implementing {
					t.Fatalf("with #42 open, after the request for changes the issue is in %s, want implementing: GitHub decides the step", got)
				}
				return
			}
			if got != phase.Accepting {
				t.Fatalf("with #42 merged to main, after the request for changes the issue is in %s, want accepting: the reviewer's report, a pass, "+
					"is its step's report, which the join takes", got)
			}
			told := 0
			for _, message := range attestationMessages(t, pool, root.Key) {
				if requestOnMainTold(message.Body) {
					told++
				}
			}
			if told != 1 {
				t.Fatalf("the reviewer was told %d times that the request decides nothing, want once", told)
			}
		})
	}
}
