package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// checkedMove is move as the API hands the workflow a backward move: carrying the post the move
// makes for the phase its task stands in as the record holds it now
// (workflow.Engine.BackwardReasonText, the read the API makes), as a post Dispatch took. A move
// the workflow refuses before it reads the reason carries none. It reads the record alone and
// calls nothing outside it.
func checkedMove(t testing.TB, pool *pgxpool.Pool, move intake.BackwardMove) intake.BackwardMove {
	t.Helper()
	engine := workflow.New(record.NewStore(), workflow.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := store.TransactWith(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		text, err := engine.BackwardReasonText(ctx, tx, move)
		move.CheckedReason = text
		return err
	}); err != nil {
		t.Fatalf("compose the checked post of the move of %s: %v", move.Issue, err)
	}
	return move
}

// checkedFact is fact with a backward move checked (checkedMove), and any other fact as it is:
// for a table of facts a test applies after it has put the record where each fact finds it.
func checkedFact(t testing.TB, pool *pgxpool.Pool, fact intake.Fact) intake.Fact {
	t.Helper()
	if move, ok := fact.(intake.BackwardMove); ok && move.CheckedReason == "" {
		return checkedMove(t, pool, move)
	}
	return fact
}
