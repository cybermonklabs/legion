package record_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Exercise the same writer on a real plan before testing a forged runtime shape.
func TestPlanVersionCannotSeedTaskStanding(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
		must(t, record.NewStore().PutPlan(ctx, tx, v, tasks, steps))
	})
	inTx(t, st, func(tx pgx.Tx) {
		v, tasks, steps := ownersPlan(planIssue, 2, 1, planOwner, planGivenAt)
		tasks[0].State = record.TaskRunning
		tasks[0].Place = record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		err := record.NewStore().PutPlan(ctx, tx, v, tasks, steps)
		if err == nil || !strings.Contains(err.Error(), "(State)") {
			t.Fatalf("PutPlan accepted or misdiagnosed seeded runtime state: %v; want refusal naming (State)", err)
		}
	})
}
