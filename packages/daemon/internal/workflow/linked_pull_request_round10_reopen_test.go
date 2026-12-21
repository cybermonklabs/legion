package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The default task saves its merge start while a Dispatch child is open, and its own #42 then
// merges. Reopening the earlier #41 on the same branch does not replace #42 as the task's pull
// request. Reconciliation takes the saved merge and enters verifying without starting a merger.
//
// Ranking an open pull request by number before the merged one would select #41. Check that
// branch lookup directly: the saved start can take #42 without ranking the branch again.
func TestAReopenedEarlierPullRequestOfAHeldParentsBranchLeavesItsMergeStanding(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	engine := returnEngine()
	stepRoot(t, pool, phase.Admitted)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestClosed, Issue: key, Repo: "sjawhar/legion", Number: 41,
		Branch: claim.IssueBranch(key), Base: "main", HeadSHA: "head-41", HeadUpdatedAt: stepClock.Add(-time.Hour), Failing: []string{}})
	seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
	useDefaultPlanSource(t, pool, key, 1)
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", key)
	approveReview(t, pool, engine)
	assertTerminalChildrenWait(t, pool, engine, key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, heldParentNeverReleased)

	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", Base: "main"}))
	mustSpend(t, "the reopen of #41", apply("reopened-41", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 41, Branch: claim.IssueBranch(key),
		Base: "main", HeadSHA: "head-41", UpdatedAt: time.Now(), Reopened: true}))
	if pr := storedPullRequest(t, pool, "sjawhar/legion", 41); pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("premise: after the reopen sjawhar/legion#41 is %+v, want it recorded open", pr)
	}
	if pr := recordedPR(t, pool, key); pr.Number != 42 || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-42" {
		t.Fatalf("after #41's reopen the task's pull request is #%d %s at %q, want #42 merged at merge-42", pr.Number, pr.State, pr.MergeSHA)
	}

	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: heldParentNeverReleased, Project: "LEGION", Seq: 2,
			Status: record.Carry("done")})
	})
	mark := lastOutboxID(t, pool)
	if !reconcileTerminalChildrenWait(t, pool, engine, key) {
		t.Fatal("reconciliation did not take the saved merge")
	}
	mergers := phaseStartsOf(supervisesSince(t, pool, key, mark), phase.Merging)
	if after := issueOf(t, pool, engine, key); after.Phase != phase.Verifying || after.Merge.Number != 42 || after.Merge.SHA != "merge-42" || len(mergers) != 0 {
		t.Fatalf("after the release %s stands in %s with merge %+v and merger starts %+v; want it in verifying on the merge of #42 with no merger, "+
			"since the reopened #41 replaces no row of the branch", key, after.Phase, after.Merge, mergers)
	}
}
