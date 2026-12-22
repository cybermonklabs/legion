package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The default task saves its merge start while a Dispatch child is open. Its #42 merges into
// staging, a branch not owned by another issue, so it is the issue's merge (OtherIssueBase,
// stackedMergePath). Opening #43 from the same branch does not replace #42 as the task's pull
// request, whatever base #43 targets. While the child is open, reconciliation keeps the wait;
// once Dispatch shows the child done, it takes the saved merge and enters verifying without
// starting a merger.
func TestAPullRequestOpenedOntoAnotherBaseAfterAHeldParentsMergeLeavesItsMergeStanding(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, base := range []string{"staging", "main"} {
		t.Run("#43 onto "+base, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			stepRoot(t, pool, phase.Admitted)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch(key), Base: "staging", HeadSHA: "head", Failing: []string{}})
			startDefaultTerminalReview(t, pool, engine, key, false)
			seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", key)
			approveReview(t, pool, engine)
			assertTerminalChildrenWait(t, pool, engine, key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, heldParentNeverReleased)
			reconcileTerminalChildWait(t, pool, engine, key, false)

			apply := applyFacts(t, pool, engine)
			mustSpend(t, "the merge of #42 onto staging", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42,
				MergeSHA: "merge-42", HeadSHA: "head", Base: "staging", MergedAt: time.Now().UTC().Truncate(time.Second)}))
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestMerged || pr.MergedIntoIssueBase {
				t.Fatalf("premise: after its merge sjawhar/legion#42 is %+v, want it merged as the issue's merge", pr)
			}
			mustSpend(t, "the opened of #43 onto "+base, apply("opened-43", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 43,
				Branch: claim.IssueBranch(key), Base: base, HeadSHA: "head-43", UpdatedAt: time.Now()}))
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestOpen {
				t.Fatalf("premise: after its opened sjawhar/legion#43 is %+v, want it recorded open", pr)
			}
			if pr := recordedPR(t, pool, key); pr.Number != 42 || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-42" {
				t.Fatalf("after #43 opens onto %s the task's pull request is #%d %s at %q, want #42 merged at merge-42", base, pr.Number, pr.State, pr.MergeSHA)
			}

			expectTerminalChildWait(t, pool, engine, key, phase.Merging, heldParentNeverReleased)
			mirrorChild(t, pool, heldParentNeverReleased, key, "done", 2)
			mark := lastOutboxID(t, pool)
			reconcileTerminalChildWait(t, pool, engine, key, true)
			mergers := phaseStartsOf(supervisesSince(t, pool, key, mark), phase.Merging)
			if after := issueOf(t, pool, engine, key); after.ChildrenWait != nil || after.Phase != phase.Verifying || after.Merge.Number != 42 || after.Merge.SHA != "merge-42" || len(mergers) != 0 {
				t.Fatalf("after the release %s stands in %s with wait %+v, merge %+v and merger starts %+v; want it in verifying on the merge of #42 with no wait and no merger, "+
					"since #43, opened after it onto %s, replaces no row of the branch", key, after.Phase, after.ChildrenWait, after.Merge, mergers, base)
			}
		})
	}
}
