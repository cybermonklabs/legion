package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func plannedReviewRoundOne(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	standsInOn(t, pool, phase.Testing, "testing", func() {
		seedStepsPlan(t, pool, "LEGION-208", 1, "implementer", "tester", "reviewer")
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
		})
	})
	seedReviewHead(t, pool, headOne, "green", "ci")
	engine, apply := entersRoundOne(t, pool)
	assertWalksAt(t, pool, engine, "LEGION-208", phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 3})
	return pool, engine, apply
}
