package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// joinWaitFactAnswered applies fact under id as applyFactsRaw does, with the workflow core's events
// raised through its runner, but answers its error rather than failing the test on it.
func joinWaitFactAnswered(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) (intake.Result, error) {
	t.Helper()
	bootBefore(t, pool, engine)
	withCoreEvents(pool, engine)
	return intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", id, fact, engine, admissionStub{})
}
