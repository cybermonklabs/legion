package testpg

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestClaimSnapshotKeepsRetiredClaimsAndDeliveries(t *testing.T) {
	ctx := context.Background()
	st := CloneStore(t, "legion_testpg_claims")
	live := supervise.Claim{Token: "legion-legion-legion-1-tester", Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleTester, State: supervise.StateIdle}
	retired := supervise.Claim{Token: "legion-legion-legion-2-tester", Project: "legion", Tree: "LEGION-2", Issue: "LEGION-2", Role: claim.RoleTester, State: supervise.StateRetired}
	other := supervise.Claim{Token: "legion-other-other-3-tester", Project: "other", Tree: "OTHER-3", Issue: "OTHER-3", Role: claim.RoleTester, State: supervise.StateIdle}
	for _, c := range []supervise.Claim{live, retired, other} {
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutDelivery(ctx, live.Token, supervise.Delivery{ID: "fixture", Task: "test task", QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got, err := ClaimSnapshot(ctx, st, "legion")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Token != live.Token || got[1].Token != retired.Token || got[0].Pending == nil || got[0].Pending.ID != "fixture" {
		t.Fatalf("claim snapshot = %+v, want the live and retired claims with the live delivery", got)
	}
	empty, err := ClaimSnapshot(ctx, st, "missing")
	if err != nil || len(empty) != 0 {
		t.Fatalf("missing project snapshot = %+v, err=%v", empty, err)
	}
}
