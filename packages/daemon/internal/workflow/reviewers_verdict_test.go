package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The route takes a reviewer's verdict where it read no pull request record of the issue (api's
// stepReportRefusal), before the fact's lock, and a record can be written between that read and
// the fact. The fact judges the rule again on the record its own transaction reads: on `planner
// reviewer`, a reviewer's pass or fail built while the issue had no record, applied once pull
// request #42 is recorded open, is refused VERDICT_ROLE_FORBIDDEN naming the issue and that pull
// request. The refusal leaves the fact unspent, the issue at its review step and the reviewer's row
// with no completion, so the review on GitHub decides the step (settleRound).
//
// The control: a verdict taken on the route's read alone moves the issue out of reviewing, the
// pass into the retro with no review on GitHub. The same reports with no record written are taken
// (TestAStepOfTheTypeReviewWithNoPullRequestEndsByItsVerdict).
func TestAReviewersVerdictIsJudgedOnThePullRequestItsFactReads(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := featureNoPRTask(t, "planner", "reviewer")
			mustTake(t, "the planner's report", featureReport(t, pool, engine, "planned", root.Key, "a", claim.RolePlanner, 1, "", stepHead))
			assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))

			run := featureRun(t, pool, engine, root.Key, "a", 2)
			report := intake.HandoffComplete{Issue: root.Key, Task: "a", Generation: run.Ref.Generation(), Role: claim.RoleReviewer, Claim: run.Claim,
				Entry: run.Entry.Entry, Summary: "The plan names no rollback.", Commit: stepHead, Verdict: verdict, HandoffRecord: "review-1", HandoffVersion: 1}
			putPullRequest(t, pool, root.Key, record.PullRequestOpen)
			before := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
			result := applyFacts(t, pool, engine)("reviewer-"+verdict, report)
			if refusalCode(result) != "VERDICT_ROLE_FORBIDDEN" || !result.Unspent || processed(t, pool, "reviewer-"+verdict) {
				t.Fatalf("the reviewer's %s applied over a pull request record = %+v (refusal %+v), want it refused VERDICT_ROLE_FORBIDDEN and left unspent",
					verdict, result, result.Refusal)
			}
			if want := "pull request sjawhar/legion#42"; !strings.Contains(result.Refusal.Message, want) || !strings.Contains(result.Refusal.Message, root.Key) {
				t.Fatalf("the refusal reads %q, want it to name %s and %q", result.Refusal.Message, root.Key, want)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
			after := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
			if after.Verdict != "" || !after.CompletedAt.IsZero() || after.HandoffCommit != before.HandoffCommit || after.Entry != before.Entry {
				t.Fatalf("the refused report wrote the reviewer's row: before %+v, after %+v", before, after)
			}
		})
	}
}
