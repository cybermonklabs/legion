package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func deliveredTask(t *testing.T, pool *pgxpool.Pool, path string) string {
	t.Helper()
	start, entry := onlyReviewerStart(t, pool), reviewerEntry(t, pool)
	if start.Entry != 0 && start.Entry != entry.Entry.Entry {
		t.Fatalf("%s: the start hands the reviewer entry %d, want the run's %d", path, start.Entry, entry.Entry.Entry)
	}
	if !start.RoundNamed {
		t.Fatalf("%s: the reviewer's start row with the task %q carries no fact that it names its round", path, start.Task)
	}
	return start.Task
}

const reviewOperatorRetrySuffix = " Reason: the operator retried this phase's worker."

func commitNamed(row record.PhaseRow) string {
	if row.ReviewedHead == "" {
		return "none"
	}
	return row.ReviewedHead
}

func bootResumesTheReviewer(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	entry, issue := reviewerEntry(t, pool), issueRecord(t, pool, "LEGION-208")
	outboxRan(t, pool)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		owner, err := engine.ownerOn(ctx, tx, *issue, claim.RoleReviewer, record.RoleRun{Claim: &record.RoleClaim{GivenEntry: entry.Entry.Entry}})
		if err != nil {
			return err
		}
		_, err = engine.startSuspendedOwner(ctx, tx, owner, entry)
		return err
	})
}

const aKindStillToCome = pods.WakeDelivery

var wakeKinds = []string{pods.WakeChecks, pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic, pods.WakeBackstop, aKindStillToCome}

func releasesTheReviewer(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	engine.cfg.Pods = wakePods(t, pool)
	tag, err := pool.Exec(context.Background(), `update claims set project = $2, state = 'suspended', suspended_by = 'released',
		serving_generation = $3 where token = $1`, string(reviewClaim), wakeProjectToken(t), int64(issueRecord(t, pool, "LEGION-208").Generation))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("release the reviewer's claim: %d rows, %v", tag.RowsAffected(), err)
	}
}
