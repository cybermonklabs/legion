package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func closedPullMergerCompleted(t *testing.T, pool *pgxpool.Pool, key string) bool {
	t.Helper()
	var completed bool
	if err := pool.QueryRow(context.Background(), `select coalesce(bool_or(completed_at > timestamptz '0001-01-01 00:00:00+00'), false) from phases
		where issue = $1 and role = $2 and step_task = 'm'`, key, string(claim.RoleMerger)).Scan(&completed); err != nil {
		t.Fatalf("read the merger's row of %s: %v", key, err)
	}
	return completed
}
