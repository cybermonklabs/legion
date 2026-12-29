package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func textRows(t *testing.T, pool *pgxpool.Pool, query string, args ...any) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return named
}

func noticeCount(t *testing.T, pool *pgxpool.Pool, kind record.NoticeKind) int {
	t.Helper()
	count := 0
	for _, got := range noticeKinds(t, pool, "LEGION-208") {
		if got == kind {
			count++
		}
	}
	return count
}
