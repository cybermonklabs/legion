package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const noGateMoves = 30

func startWriteMark(t *testing.T, pool *pgxpool.Pool, id int64) int64 {
	t.Helper()
	var mark int64
	if err := pool.QueryRow(context.Background(), "select write_mark from outbox where id = $1", id).Scan(&mark); err != nil {
		t.Fatalf("read the write mark of start row %d: %v", id, err)
	}
	return mark
}
