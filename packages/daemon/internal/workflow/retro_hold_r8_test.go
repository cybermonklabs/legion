package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const heldParentNeverReleased = "LEGION-211"

func reviewingWithoutAcceptance(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, key, 1)
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
}
