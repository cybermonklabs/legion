package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func clockReads(engine *Engine, at time.Time) {
	engine.cfg.Clock = func() time.Time { return at }
}

func readmitsTheTree(t *testing.T, pool *pgxpool.Pool, engine *Engine, at time.Time) {
	t.Helper()
	clockReads(engine, at)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.ClearTreeGeneration(ctx, tx, "LEGION-207", 1, at)
	})
}

func promotesTheReviewer(t *testing.T, pool *pgxpool.Pool, engine *Engine, at time.Time) {
	t.Helper()
	clockReads(engine, at)
	member := issueRecord(t, pool, "LEGION-208")
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.startPromotedOn(ctx, tx, *member, claim.RoleReviewer)
	})
}

func mergeStateUnknown(t *testing.T, apply func(string, intake.Fact) intake.Result) {
	t.Helper()
	apply("merge-state-unknown", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateUnknown})
}

func TestAReviewFromBeforeAReadmissionAppliedBeforeThePromotionMovesNoCommit(t *testing.T) {
	t.Parallel()
	pool, engine, apply := reviewedChild(t)
	mergeStateUnknown(t, apply)
	entered := engine.now()
	oldApproval := reviewAt(t, pool, 2, "approved", headOne, entered.Add(time.Hour))
	readmitsTheTree(t, pool, engine, entered.Add(2*time.Hour))
	mustTake(t, "the old GitHub approval", apply("late-approval", oldApproval))
	if pr := storedPullRequest(t, pool, oldApproval.Repo, oldApproval.Number); pr == nil || pr.ReviewSeen.ID != oldApproval.ID {
		t.Fatalf("the old GitHub approval was not observed: %+v", pr)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("the late GitHub observation advanced the issue to %s", got)
	}
	if row := reviewerRow(t, pool); row.Decision != nil || row.ReviewedHead != "" {
		t.Fatalf("the review from before readmission changed the new generation's history: %+v", row)
	}
	promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
	promoted := reviewerEntry(t, pool)
	if task := promoted.Entry.Task; !endsNamingNoCommit(task, promoted.Entry.Entry) {
		t.Fatalf("the promoted reviewer's first task = %q, want it to end naming no reviewed commit, then entry %d: the first review of the new generation reads the whole change",
			task, promoted.Entry.Entry)
	}
}
