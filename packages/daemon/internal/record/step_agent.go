package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// RunsAStepOn says whether the record names token the claim of a run of a step on issue that is
// not ended: a start of a place of issue wrote token (StartRun), and the store does not hold that
// run ended (RunOpen, or RunUncounted after the roll forward of a rollback). A run no start of this
// release counted — one an earlier release started — names its claim here from the daemon's boot
// on, which gives it an open run (OpenUncountedStep).
func RunsAStepOn(ctx context.Context, tx pgx.Tx, token, issue string) (bool, error) {
	var runs bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from step_starts where issue = $1 and claim = $2 and run <> $3)`,
		issue, token, RunEnded).Scan(&runs); err != nil {
		return false, fmt.Errorf("read whether %s runs a step of %s: %w", token, issue, err)
	}
	return runs, nil
}

// RunsAStep is RunsAStepOn over every issue: whether the record names token the claim of a run
// that is not ended on any issue.
func RunsAStep(ctx context.Context, tx pgx.Tx, token string) (bool, error) {
	var runs bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from step_starts where claim = $1 and run <> $2)`,
		token, RunEnded).Scan(&runs); err != nil {
		return false, fmt.Errorf("read whether %s runs a step: %w", token, err)
	}
	return runs, nil
}
