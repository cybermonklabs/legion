package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func walkTodaysLineToAccepting(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	firstStep(t, pool, engine, key)
	move(t, pool, engine, key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	if got := issueOf(t, pool, engine, key); got.Phase != phase.Accepting {
		t.Fatalf("premise: %s stands in %s after its walk, want accepting", key, got.Phase)
	}
}
