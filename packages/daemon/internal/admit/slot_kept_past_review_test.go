package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

func accepted(t *testing.T, pool *pgxpool.Pool, id string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	result, err := applyRankedFact(t, context.Background(), pool, "dispatch", id, fact, handlers...)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	if result.Refusal != nil {
		t.Fatalf("apply %s: refused %+v", id, result.Refusal)
	}
}
