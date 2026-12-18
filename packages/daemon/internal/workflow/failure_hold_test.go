package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// heldByFailure writes the hold a failed claim of role left on its step's task before the workflow
// core took failed workers (INFRA-3570 S6): the task of the step the claim works (scopeOfRole, the
// role's own claim where token names none) held for the failed claim where it stands, the issue
// written where its tasks put it, its movement marked and the hold's beginning dated, as that
// release's claimFailed wrote them. No release makes this hold now; the tests of the paths that
// still release one (retry_or_escalate, a person's todo on a held root, the operator's retry of a
// held claim) start from it, as a store an earlier release left holds it.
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
