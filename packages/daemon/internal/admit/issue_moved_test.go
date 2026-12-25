package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func movedAt(t *testing.T, pool *pgxpool.Pool, key string) time.Time {
	t.Helper()
	return issue(t, pool, key).MovedAt
}
