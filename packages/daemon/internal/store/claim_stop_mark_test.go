package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

// A stop with no outbox row and no start row marks the claim -1 (supervise.stopMarkOf), and a claim write
// stores that mark over a claim that no stop held (0): a reader of the stored claim (record.RoleClaim.StopHolds)
// must see the stop. A write keeps the greater of two marks otherwise: a positive stop the store holds stays
// under a write of -1.
func TestAStopMarkWithNoRowIsStored(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	c, err := st.AdmitClaim(ctx, supervise.Claim{Token: "legion-legion-legion-209-implementer",
		Project: "legion", Tree: rootIssue, Issue: childIssue, Role: claim.RoleImplementer,
		State: supervise.StateQueued, Generation: 2, ServingGeneration: 2})
	if err != nil {
		t.Fatal(err)
	}
	stored := func() supervise.Claim {
		t.Helper()
		got, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found {
			t.Fatalf("read claim %s: found %t, %v", c.Token, found, err)
		}
		return got
	}
	if got := stored(); got.StoppedStartRow != 0 {
		t.Fatalf("the admitted claim stores stop mark %d, want 0", got.StoppedStartRow)
	}
	c.StoppedStartRow = -1
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := stored(); got.StoppedStartRow != -1 || !got.StopHolds() {
		t.Fatalf("a write of stop mark -1 over a claim no stop held stores mark %d (stop holds %t), want -1 and the stop holding",
			got.StoppedStartRow, got.StopHolds())
	}
	const newer = 58
	if _, err := st.pool.Exec(ctx, `update claims set stopped_start_row = $2 where token = $1`, c.Token, newer); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := stored(); got.StoppedStartRow != newer {
		t.Fatalf("a write of stop mark -1 over the stored stop %d stores mark %d, want %d", newer, got.StoppedStartRow, newer)
	}
}
