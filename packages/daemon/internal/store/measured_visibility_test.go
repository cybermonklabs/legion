package store

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestMeasuredVisibilityDetectsAnUpdatedPage(t *testing.T) {
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the visibility control runs with the measurement")
	}
	ctx := context.Background()
	st := migratedStore(t)
	c := supervise.Claim{Token: "legion-legion-legion-210-tester", Project: "legion", Tree: "LEGION-210", Issue: "LEGION-210", Role: claim.RoleTester, State: supervise.StateIdle}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	vacuumMeasuredClaims(t, st)
	if _, err := st.pool.Exec(ctx, `update claims set failure = 'changed' where token = $1`, c.Token); err != nil {
		t.Fatal(err)
	}
	occupied, hidden, err := measuredClaimsVisibility(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if occupied == 0 || hidden == 0 {
		t.Fatalf("after updating a claim, visibility saw %d occupied and %d non-visible pages", occupied, hidden)
	}
	vacuumMeasuredClaims(t, st)
}
