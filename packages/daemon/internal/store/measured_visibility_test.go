package store

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestMeasuredVisibilityDetectsAnUpdatedPage(t *testing.T) {
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the visibility control runs with the measurement")
	}
	ctx := context.Background()
	st := migratedStore(t)
	tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var snapshot string
	if err := tx.QueryRow(ctx, `select pg_current_snapshot()::text`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := vacuumMeasuredClaims(ctx, st); err == nil || !strings.Contains(err.Error(), "0 occupied pages") {
		t.Fatalf("empty claims fixture returned %v, want an empty-fixture refusal", err)
	}
	c := supervise.Claim{Token: "legion-legion-legion-210-tester", Project: "legion", Tree: "LEGION-210", Issue: "LEGION-210", Role: claim.RoleTester, State: supervise.StateIdle}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := vacuumMeasuredClaims(ctx, st); err == nil || !strings.Contains(err.Error(), "1 not all-visible") {
		t.Fatalf("vacuum under the old snapshot %s returned %v, want a visibility refusal", snapshot, err)
	}
	occupied, hidden, err := measuredClaimsVisibility(ctx, st)
	if err != nil || occupied != 1 || hidden != 1 {
		t.Fatalf("under the old snapshot: occupied=%d hidden=%d err=%v, want one hidden block", occupied, hidden, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	requireVacuumMeasuredClaims(t, st)
	if _, err := st.pool.Exec(ctx, `update claims set failure = 'changed' where token = $1`, c.Token); err != nil {
		t.Fatal(err)
	}
	occupied, hidden, err = measuredClaimsVisibility(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if occupied == 0 || hidden == 0 {
		t.Fatalf("after updating a claim, visibility saw %d occupied and %d non-visible pages", occupied, hidden)
	}
	requireVacuumMeasuredClaims(t, st)
}
