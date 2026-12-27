package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// StepRuns reads every run of a step of issue's tasks in generation, oldest first within each place:
// the history that shows whether a task's work left its tree unchanged.
func StepRuns(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]Run, error) {
	runs, err := queryRuns(ctx, tx, `select `+string(runColumns)+` from step_starts
		where issue = $1 and generation = $2 and kind = $3 order by task, place, starts`,
		issue, int64(generation), string(PlaceStep))
	if err != nil {
		return nil, fmt.Errorf("read the step runs of %s at generation %d: %w", issue, generation, err)
	}
	return runs, nil
}
