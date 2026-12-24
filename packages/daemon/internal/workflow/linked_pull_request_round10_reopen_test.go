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

func TestAReopenedEarlierPullRequestOfAHeldParentsBranchLeavesItsMergeStanding(t *testing.T) {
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
	seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", key)
	approveReview(t, pool, engine)
	if held := issueOf(t, pool, engine, key); held.Phase != phase.Held || held.Hold == nil || held.Hold.From != phase.Merging {
		t.Fatalf("premise: %s after the review stands in %s with hold %+v, want held from merging for its children", key, held.Phase, held.Hold)
	}

	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", Base: "main"}))
	mustSpend(t, "the reopen of #41", apply("reopened-41", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 41, Branch: claim.IssueBranch(key),
		Base: "main", HeadSHA: "head-41", UpdatedAt: stepClock.Add(time.Hour), Reopened: true}))
	if pr := storedPullRequest(t, pool, "sjawhar/legion", 41); pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("premise: after its reopen sjawhar/legion#41 is %+v, want it recorded open", pr)
	}
	if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-42" {
		t.Fatalf("premise: after #41's reopen sjawhar/legion#42 is %+v, want it merged at merge-42", pr)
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
			"since the reopened #41 replaces no row of the branch", key, after.Phase, mergers)
	}
}
