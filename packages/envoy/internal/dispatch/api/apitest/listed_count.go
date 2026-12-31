//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// CutListedCount runs act and holds the live count of a listed project that act starts until the
// count's own limit ends it. It holds pg_statistic, which the count reads and no other read of act
// waits for. act must not fail the test, since it runs on a goroutine of its own.
func CutListedCount(t *testing.T, database *store.Store, trace *StatementTrace, act func()) {
	t.Helper()
	ctx := testwait.Context(t)
	count := trace.HoldStart(t, core.RelatedTermCountsSQLForTest)
	acted := make(chan struct{})
	go func() {
		defer close(acted)
		act()
	}()
	testwait.Receive(t, "the count of the listed project to start", count.Reached())
	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(ctx, "lock table pg_catalog.pg_statistic in access exclusive mode"); err != nil {
		t.Fatalf("lock pg_statistic: %v", err)
	}
	count.Release()
	testwait.Eventually(t, "the count's limit to end it", func() bool {
		return slices.ContainsFunc(trace.Recorded(), func(event StatementTraceEvent) bool {
			return event.Ended && event.Sql == core.RelatedTermCountsSQLForTest && store.ReadSQLState(event.Err).Is(pgerrcode.QueryCanceled)
		})
	})
	if err := lock.Rollback(ctx); err != nil {
		t.Fatalf("release pg_statistic: %v", err)
	}
	testwait.Receive(t, "the read to go on after its count was cut", acted)
}
