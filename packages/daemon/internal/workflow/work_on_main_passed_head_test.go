package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C implements, and its reviewer reviews it; C merges. C passed its implementation at headOne, its
// own pull request stands open at headOne, and C's reviewer has completed, its report naming
// headTwo. The base of C's branch holds headOne, so C's own work is already on main, and no review on
// GitHub decides its review step: its report does (githubDecides). The review App then approves
// headOne for C's reviewer, which ends GitHub's round, and C's review step passes. Where the report
// decides, the step passes at the head the report names (the workflow core's passedReviewHead: "a
// task whose own work is on main passes at the head its report names"), so C's joined head, which
// the pass writes, is headTwo. The control has no answer of the read of the base: GitHub decides
// the step, and its approval names the head the step passes at, headOne.
//
// The fault it catches is the engine's pass of a review step GitHub does not decide written at
// GitHub's approval's head (engine_transition's Decision.Head), which the core never reads there.
func TestAReviewOfWorkOnMainPassesAtTheHeadItsReportNames(t *testing.T) {
	t.Parallel()
	for _, onBase := range []bool{true, false} {
		name := "c's passed head on the base"
		if !onBase {
			name = "control: no answer of the read of the base"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(2)})
			pr := f.pulls["c"]
			pr.HeadSHA = headOne
			seedPR(t, f.pool, pr)
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", headOne)
			})
			if onBase {
				seedPassedHeadOnBase(t, f, "c", headOne)
			}
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			reviewed := reviewerRowOf(t, f.pool, f.issue.Key, "c")
			reviewed.HandoffCommit, reviewed.HandoffRecord, reviewed.HandoffVersion, reviewed.Verdict, reviewed.Summary = headTwo, "c-review", 1, "pass", "reviewed"
			reviewed.CompletedAt = stepClock
			seedPhase(t, f.pool, reviewed)
			mustTake(t, "C's reviewer's own approval of headOne", applyFactsRaw(t, f.pool, f.engine)("c-approval",
				joinWaitReviewersOwn(t, f.pool, f.engine, f.issue.Key, "c", pr, 1, "approved", headOne)))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			want := headTwo
			if !onBase {
				want = headOne
			}
			if c.Place == stepPlace(2) && c.State == record.TaskRunning && c.StepWait == record.StepWaitNone {
				t.Fatalf("setup: C after the approval = state %s, place %+v, wait %q; want its review step passed", c.State, c.Place, c.StepWait)
			}
			if c.JoinedHead != want {
				t.Fatalf("C's review step passed at joined head %q, want %q: where its report decides, at the head its report names; "+
					"where GitHub decides, at its approval's", c.JoinedHead, want)
			}
		})
	}
}
