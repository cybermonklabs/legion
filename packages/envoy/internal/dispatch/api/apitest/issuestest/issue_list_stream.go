//go:build testhooks

package issuestest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func CountIdleInTransaction(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity
		where datname = current_database()
		  and state in ('idle in transaction', 'idle in transaction (aborted)')`).Scan(&n); err != nil {
		t.Fatalf("count idle in transaction backends: %v", err)
	}
	return n
}

func RequireStreamPoolClean(t *testing.T, database *store.Store, baseAcquired int32) {
	t.Helper()
	testwait.Until(t, "pool acquired connections to return to baseline", func() (struct{}, bool) {
		return struct{}{}, database.Pool.Stat().AcquiredConns() <= baseAcquired
	})
	testwait.Until(t, "no backend idle in transaction", func() (struct{}, bool) {
		return struct{}{}, CountIdleInTransaction(t, database.Pool) == 0
	})
}
