package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A parent on the line of the retro beside the merge has its own #42 open from its branch onto
// staging, a branch of no issue. It passes its review while a Dispatch child is open, so it is held
// from merging, and #42 merges onto staging: the issue's merge, since staging is no other issue's
// branch (OtherIssueBase, stackedMergePath). #43 then opens from the same branch. A pull request of
// the branch that opens after the merge replaces no row (D1), so the merge of #42 stays the issue's
// merge, whatever base #43 targets: once Dispatch shows the child done, the release takes it with
// no merger started.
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
			seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", key)
			approveReview(t, pool, engine)
			if held := issueOf(t, pool, engine, key); held.Phase != phase.Held || held.Hold == nil || held.Hold.From != phase.Merging {
				t.Fatalf("premise: %s after the review stands in %s with hold %+v, want held from merging for its children", key, held.Phase, held.Hold)
			}

			apply := applyFacts(t, pool, engine)
			mustSpend(t, "the merge of #42 onto staging", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42,
				MergeSHA: "merge-42", HeadSHA: "head", Base: "staging", MergedAt: stepClock.Add(time.Minute)}))
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestMerged || pr.MergedIntoIssueBase {
				t.Fatalf("premise: after its merge sjawhar/legion#42 is %+v, want it merged as the issue's merge", pr)
			}
			mustSpend(t, "the opened of #43 onto "+base, apply("opened-43", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 43,
				Branch: claim.IssueBranch(key), Base: base, HeadSHA: "head-43", UpdatedAt: stepClock.Add(2 * time.Minute)}))
			if pr := storedPullRequest(t, pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestOpen {
				t.Fatalf("premise: after its opened sjawhar/legion#43 is %+v, want it recorded open", pr)
			}

			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: heldParentNeverReleased, Project: "LEGION", Seq: 2,
					Status: record.Carry("done")})
			})
			mark := lastOutboxID(t, pool)
			onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				_, err := engine.StartHeldRetro(ctx, tx, issue)
				return err
			})
			mergers := phaseStartsOf(supervisesSince(t, pool, key, mark), phase.Merging)
			if after := issueOf(t, pool, engine, key); after.Phase != phase.Verifying || len(mergers) != 0 {
				t.Fatalf("after the release %s stands in %s with merger starts %+v; want it in verifying on the merge of #42 with no merger, "+
					"since #43, opened after it onto %s, replaces no row of the branch", key, after.Phase, mergers, base)
			}
		})
	}
}
