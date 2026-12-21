package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The first architect start must survive a linger. Reopening the tree cannot resume an
// architect claim that its queued first start has not created yet.
func TestAChildsArchitectFirstStartHeldByALingerIsQueuedWhenTheTreeReopens(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	parkTheRootBeforeTheChildsRowsRun(rig)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	called := len(rig.rt.Calls())

	reopenTheRoot(rig)
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted || got.Tree != doorRoot {
		t.Fatalf("the child after reopening the tree = %s in %s, want it admitted in %s until its architect reports",
			got.Phase, got.Tree, doorRoot)
	}
	if rig.architectStarts(doorChild) == 0 {
		t.Fatal("reopening the tree lost the child's architect start before it created a claim")
	}
	wantTheWaitingStartToAct(rig, token, called)
	reportReopenedDesigns(rig)
	var plannerStarts int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'planner'`, doorChild).Scan(&plannerStarts); err != nil {
		t.Fatalf("count the planner starts of %s: %v", doorChild, err)
	}
	if plannerStarts == 0 {
		t.Fatal("the reopened child's design report queued no planner start")
	}
}
