package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A parent on the line of the retro beside the merge has its own #42 open from its branch onto
// staging, a branch of no issue. It passes its review while a Dispatch child it never released is
// open, which holds nothing: it moves into merging, and #42 merges onto staging, the issue's merge,
// since staging is no other issue's branch (OtherIssueBase, stackedMergePath). #43 then opens from
// the same branch. A pull request of the branch that opens after the merge replaces no row (D1), so
// the merge of #42 stays the issue's merge, whatever base #43 targets: no merger starts.
func TestAPullRequestOpenedOntoAnotherBaseAfterAParentsMergeLeavesItsMergeStanding(t *testing.T) {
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
			seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			seedMirrorChild(t, pool, neverReleasedChild, "backlog", key)
			approveReview(t, pool, engine)
			issueStandsIn(t, pool, key, phase.Merging)

			apply := applyFacts(t, pool, engine)
			mustSpend(t, "the merge of #42 onto staging", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42,
				MergeSHA: "merge-42", HeadSHA: "head", Base: "staging", MergedAt: time.Now().UTC().Truncate(time.Second)}))
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestMerged || pr.MergedIntoIssueBase {
				t.Fatalf("premise: after its merge sjawhar/legion#42 is %+v, want it merged as the issue's merge", pr)
			}
			mark := lastOutboxID(t, pool)
			mustSpend(t, "the opened of #43 onto "+base, apply("opened-43", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 43,
				Branch: claim.IssueBranch(key), Base: base, HeadSHA: "head-43", UpdatedAt: time.Now()}))
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestOpen {
				t.Fatalf("premise: after its opened sjawhar/legion#43 is %+v, want it recorded open", pr)
			}
			mergers := phaseStartsOf(supervisesSince(t, pool, key, mark), phase.Merging)
			if after := issueOf(t, pool, engine, key); after.Phase == phase.Merging || len(mergers) != 0 {
				t.Fatalf("after #43 opened %s stands in %s with merger starts %+v; want the merge of #42 standing with no merger, "+
					"since #43, opened after it onto %s, replaces no row of the branch", key, after.Phase, mergers, base)
			}
		})
	}
}
