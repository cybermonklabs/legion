package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func RunsAStepOn(ctx context.Context, tx pgx.Tx, token, issue string) (bool, error) {
	var runs bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from step_starts where issue = $1 and claim = $2 and run <> $3)`,
		issue, token, RunEnded).Scan(&runs); err != nil {
		return false, fmt.Errorf("read whether %s runs a step of %s: %w", token, issue, err)
	}
	return runs, nil
}

func RunsAStep(ctx context.Context, tx pgx.Tx, token string) (bool, error) {
	var runs bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from step_starts where claim = $1 and run <> $2)`,
		token, RunEnded).Scan(&runs); err != nil {
		return false, fmt.Errorf("read whether %s runs a step: %w", token, err)
	}
	return runs, nil
}
