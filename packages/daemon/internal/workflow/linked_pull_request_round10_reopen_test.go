package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The default task saves its merge start while a Dispatch child is open, and its own #42 then
// merges. #41, an earlier pull request of the same branch that GitHub closed unmerged, is
// reopened. Reopening #41 does not replace #42 as the task's pull request. While the child is
// open, reconciliation keeps the wait; once Dispatch shows the child done, it takes the saved
// merge and enters verifying without starting a merger.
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
	startDefaultTerminalReview(t, pool, engine, key, false)
	seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", key)
	approveReview(t, pool, engine)
	assertTerminalChildrenWait(t, pool, engine, key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, heldParentNeverReleased)
	reconcileTerminalChildWait(t, pool, engine, key, false)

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

	expectTerminalChildWait(t, pool, engine, key, phase.Merging, heldParentNeverReleased)
	mirrorChild(t, pool, heldParentNeverReleased, key, "done", 2)
	mark := lastOutboxID(t, pool)
	reconcileTerminalChildWait(t, pool, engine, key, true)
	mergers := phaseStartsOf(supervisesSince(t, pool, key, mark), phase.Merging)
	if after := issueOf(t, pool, engine, key); after.ChildrenWait != nil || after.Phase != phase.Verifying || after.Merge.Number != 42 || after.Merge.SHA != "merge-42" || len(mergers) != 0 {
		t.Fatalf("after the release %s stands in %s with wait %+v, merge %+v and merger starts %+v; want it in verifying on the merge of #42 with no wait and no merger, "+
			"since the reopened #41 replaces no row of the branch", key, after.Phase, after.ChildrenWait, after.Merge, mergers)
	}
}

func TestALinkedMergeIsNotTheDefaultTasksSavedMerge(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	engine := returnEngine()
	stepRoot(t, pool, phase.Admitted)
	startDefaultTerminalReview(t, pool, engine, key, false)
	seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", key)
	approveReview(t, pool, engine)
	wait := expectTerminalChildWait(t, pool, engine, key, phase.Merging, heldParentNeverReleased)
	if wait.TaskPull != (record.PullRequestSnapshot{Known: true, Repo: "sjawhar/legion", Number: 42}) {
		t.Fatalf("the terminal wait selected %+v, want its own #42", wait.TaskPull)
	}

	apply := applyFacts(t, pool, engine)
	linkDeploy(t, pool, apply, key, "", 2, "fix/deploy")
	mustSpend(t, "the linked merge", apply("merged-linked-pr", deployMerged))
	if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); !record.IssueMerged(pr) {
		t.Fatalf("premise: linked pull request = %+v, want it merged", pr)
	}
	reconcileTerminalChildWait(t, pool, engine, key, false)
	if after := expectTerminalChildWait(t, pool, engine, key, phase.Merging, heldParentNeverReleased); after.TaskPull != wait.TaskPull {
		t.Fatalf("the linked merge changed the saved request: got %+v, want %+v", after.TaskPull, wait.TaskPull)
	}
	mark := lastOutboxID(t, pool)
	mirrorChild(t, pool, heldParentNeverReleased, key, "done", 2)
	reconcileTerminalChildWait(t, pool, engine, key, true)

	if starts := phaseStartsOf(supervisesSince(t, pool, key, mark), phase.Merging); len(starts) != 1 {
		t.Fatalf("the open own pull request queued %+v, want one merger start", starts)
	}
	if run := roleEntryOf(t, pool, engine, key, claim.RoleMerger); !run.PullRequest.Names("sjawhar/legion", 42) {
		t.Fatalf("the merger's run selected %+v, want its own #42 rather than %s", run.PullRequest, linkedPR)
	}
}
