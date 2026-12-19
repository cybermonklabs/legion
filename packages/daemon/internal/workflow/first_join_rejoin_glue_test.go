package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// joinWaitFactAnswered applies fact under id as applyFactsRaw does, but answers its error rather than
// failing the test on it.
func joinWaitFactAnswered(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) (intake.Result, error) {
	t.Helper()
	bootBefore(t, pool, engine)
	result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", id, fact, engine, admissionStub{})
	if err == nil {
		factLeft(t, pool)
	}
	return result, err
}

// settleOnce runs the settle of the attestations of key once, through the workflow core's Settle event, in a
// transaction of its own.
func settleOnce(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.coreEvents.Settle(ctx, tx, key, "settle:"+key)
	})
}
