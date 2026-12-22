package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// openStepNow is the run of the step key stands in at its generation, as an architect's route
// reads it with no task named (api's openStep, record.Store.OpenStep).
func openStepNow(ctx context.Context, tx pgx.Tx, records record.Store, key string) (record.StepEntry, error) {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil {
		return record.StepEntry{}, err
	}
	if issue == nil {
		return record.StepEntry{}, fmt.Errorf("read the open step of %s: the record holds no such issue", key)
	}
	return records.OpenStep(ctx, tx, key, issue.Generation, "")
}
