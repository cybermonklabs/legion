package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func settledHeadKinds(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind, count(*) from pull_request_settled_heads group by kind`)
	if err != nil {
		t.Fatalf("count the settled heads: %v", err)
	}
	defer rows.Close()
	kinds := map[string]int{}
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			t.Fatalf("count the settled heads: %v", err)
		}
		kinds[kind] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the settled heads: %v", err)
	}
	return kinds
}
