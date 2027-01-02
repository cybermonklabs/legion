package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func overLookOutcome(t *testing.T, keep bool) supervise.Claim {
	t.Helper()
	r := newLookRetirement(t)
	st := openClaimsStore(t, r.pool)
	onTheClaimsStore(r.sup, st, keep)
	_, err := st.OpenTreeLifecycle(r.ctx, "legion", r.root.Tree, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	closed := time.Now()
	r.putCheck(func(c *record.ProductionCheck) {
		c.LookOpen, c.ClosedAt, c.Outcome = false, &closed, record.CheckRecorded
	})
	putOverClaim(t, st, r.pool, supervise.Claim{Token: r.token, Project: "legion", Tree: r.root.Tree, Issue: r.root.Key,
		Role: claim.RoleTester, Generation: 1, Session: "ses_tester",
		SessionFile: "/sessions/tester.jsonl", Budgets: supervise.Budgets{}})
	loadOverMachine(t, r.sup, r.token)
	requireOverMachines(t, r.sup, keep)
	r.retire(true)
	held, found, err := st.ReadClaim(r.ctx, r.token)
	if err != nil || !found {
		t.Fatalf("keep=%t: read the tester after the row: found %t, %v", keep, found, err)
	}
	return held
}

func TestARetireLookRowMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{true, false} {
		held := overLookOutcome(t, keep)
		if held.ServingCheckLook.Look != 1 {
			t.Errorf("keep=%t: after the reported row the store holds serving look %+v and budgets %+v; want look 1 served and no prompt failures or retirements",
				keep, held.ServingCheckLook, held.Budgets)
		}
	}
}
