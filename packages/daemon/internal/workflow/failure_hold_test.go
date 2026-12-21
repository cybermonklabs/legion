package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// heldByFailure seeds a stored failed-claim hold, as a release before this one wrote it, for tests
// that read such a row: nothing in this release writes one, and store migration
// 20261221144118_obsolete_holds releases each at the upgrade. It holds the task of the claim's step
// in place and uses the role's own claim if token is empty. It writes the issue's phase from its
// tasks, marks the issue as moved, and records when the hold began.
func heldByFailure(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, token claim.Token) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		s, err := engine.scopeOfRole(ctx, tx, *issue, role, token)
		if err != nil {
			return err
		}
		left := issue.Phase
		if err := engine.holdTask(ctx, tx, &s, ""); err != nil {
			return err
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
