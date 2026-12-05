package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheInFlightIndexHoldsTheStatusesInFlight holds issues_in_flight (migration 20261205102003) to
// the conditions the priorities read writes for the open issues in flight: Postgres reads a
// partial index only for a query whose conditions imply its predicate, so the conditions the read
// writes from priorityInFlightStatuses (sqlStringList) must imply the index's. With sequential
// scans off, the plan of a read of those issues under those conditions reads them through
// issues_in_flight; after a change to model.IssueStatusesInFlight that the index's predicate does
// not follow, it does not, and the test names the plan.
func TestTheInFlightIndexHoldsTheStatusesInFlight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
		t.Fatalf("turn sequential scans off: %v", err)
	}
	var plan string
	if err := tx.QueryRow(ctx, `explain (format json) select i.key from issues i
		where i.closed_at is null and i.status in (`+sqlStringList(priorityInFlightStatuses)+`)`).Scan(&plan); err != nil {
		t.Fatalf("explain the read of the open issues in flight: %v", err)
	}
	if !strings.Contains(plan, `"Index Name": "issues_in_flight"`) {
		t.Errorf("the read of the open issues in flight under the conditions the priorities read writes does not read issues_in_flight, so its predicate is not those conditions:\n%s", plan)
	}
}
