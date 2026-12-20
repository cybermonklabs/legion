package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A parent on the line of the retro beside the merge passes its review while a Dispatch child it
// never released is open, which holds nothing: the parent moves into merging. Its own #42 then
// merges, which stands it in verifying on that merge. #41, an earlier pull request of the same
// branch that GitHub closed unmerged, is reopened. A pull request of the branch that opens after
// the merge replaces no row and holds no close (D1, decision 9), so the merge of #42 stays the
// issue's merge: no merger starts for #41, and the parent stays in verifying.
//
// The fault it catches: a choice of the task's own pull request that ranks a merged row with the
// open ones, lowest number first (record's pickOwnRow), under which the reopened #41 takes #42's
// place and a merger starts for it.
func TestAReopenedEarlierPullRequestOfAParentsBranchLeavesItsMergeStanding(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	engine := returnEngine()
	stepRoot(t, pool, phase.Admitted)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestClosed, Issue: key, Repo: "sjawhar/legion", Number: 41,
		Branch: claim.IssueBranch(key), Base: "main", HeadSHA: "head-41", HeadUpdatedAt: stepClock.Add(-time.Hour), Failing: []string{}})
	seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	seedMirrorChild(t, pool, neverReleasedChild, "backlog", key)
	approveReview(t, pool, engine)
	issueStandsIn(t, pool, key, phase.Merging)

	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", Base: "main"}))
	mark := lastOutboxID(t, pool)
	mustSpend(t, "the reopen of #41", apply("reopened-41", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 41, Branch: claim.IssueBranch(key),
		Base: "main", HeadSHA: "head-41", UpdatedAt: time.Now(), Reopened: true}))
	if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-42" {
		t.Fatalf("after #41's reopen sjawhar/legion#42 is %+v, want it merged at merge-42", pr)
	}
	mergers := phaseStartsOf(supervisesSince(t, pool, key, mark), phase.Merging)
	if after := issueOf(t, pool, engine, key); after.Phase != phase.Verifying || len(mergers) != 0 {
		t.Fatalf("after the reopen %s stands in %s with merger starts %+v; want it in verifying on the merge of #42 with no merger, "+
			"since the reopened #41 replaces no row of the branch", key, after.Phase, mergers)
	}
}
