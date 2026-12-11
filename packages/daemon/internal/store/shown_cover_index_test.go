package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A clean path can exceed one index tuple while each component and its basename
// remain valid. A read optimization must not make that claim unwritable.
func TestShownReadIndexesPermitLongSessionPaths(t *testing.T) {
	data := strings.ReplaceAll(incompressible(3200), "/", "_")
	var path strings.Builder
	for i := 0; i < len(data); i += 100 {
		path.WriteByte('/')
		path.WriteString(data[i : i+100])
	}
	path.WriteString("/session.jsonl")
	file := path.String()
	if invalid := supervise.UnholdableNames("session", file); len(invalid) != 0 {
		t.Fatalf("the fixture is not a valid recorded path: %v", invalid)
	}
	st := migratedStore(t)
	c := supervise.Claim{Token: "legion-legion-legion-209-implementer", Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "session", SessionFile: file}
	if err := st.PutClaim(context.Background(), c); err != nil {
		t.Fatalf("record a claim with a valid long session path: %v", err)
	}
}

func TestMeasuredVisibilityDetectsAnUpdatedPage(t *testing.T) {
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
