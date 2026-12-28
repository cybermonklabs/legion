package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func heldByFailure(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		s, err := engine.scopeOfRole(ctx, tx, *issue, role, "")
		if err != nil {
			return err
		}
		left := issue.Phase
		if s.walk.Stored {
			if err := recordtest.SeedHeldTask(ctx, tx, s.taskID, ""); err != nil {
				return err
			}
			s.walk.State, s.walk.HoldReason = record.TaskHeld, ""
		}
		written, err := engine.putScope(ctx, tx, &s)
		if err != nil {
			return err
		}
		if err := engine.store.MarkIssueMoved(ctx, tx, issue.Key, engine.now()); err != nil {
			return err
		}
		if heldAsWritten(written) {
			return engine.holdBegan(ctx, tx, issue.Key, left)
		}
		return nil
	})
}
