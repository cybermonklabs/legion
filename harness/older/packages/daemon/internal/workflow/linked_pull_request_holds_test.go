package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func newestOutboxID(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var newest int64
	if err := pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&newest); err != nil {
		t.Fatalf("read the newest outbox id: %v", err)
	}
	return newest
}

func linkReadsQueuedSince(t *testing.T, pool *pgxpool.Pool, key, repo string, number int, after int64) int {
	t.Helper()
	var queued int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'pull_request_link_read' and issue = $1
		and lower(payload->>'repo') = lower($2) and (payload->>'number')::int = $3 and id > $4`, key, repo, number, after).Scan(&queued); err != nil {
		t.Fatalf("count the queued reads of %s#%d: %v", repo, number, err)
	}
	return queued
}

func noHoldTold(t *testing.T, pool *pgxpool.Pool, key, after, why string) {
	t.Helper()
	if holds := noticesOf(t, pool, key, "pr-holds-close"); len(holds) > 0 {
		t.Errorf("%s told the architect %+v, want no pull request holding the close: %s", after, holds, why)
	}
}
