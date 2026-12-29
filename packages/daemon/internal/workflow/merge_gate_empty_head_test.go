package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func factAnswered(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) (intake.Result, error) {
	t.Helper()
	bootBefore(t, pool, engine)
	return intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, engine, admissionStub{})
}
