package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A legacy start for a mid-phase child cannot be replaced by a resumed claim: it has not
// created the claim yet.
func TestAChildsArchitectFirstStartHeldByALingerIsQueuedWhenTheTreeReopens(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.seedLegacyArchitectStart()
	parkTheRoot(rig)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	called := len(rig.rt.Calls())

	reopenTheRootAt(rig, phase.Planning)
	if rig.architectStarts(doorChild) == 0 {
		t.Fatal("reopening the tree lost the child's architect start before it created a claim")
	}
	var plannerStarts int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'planner'`, doorChild).Scan(&plannerStarts); err != nil {
		t.Fatalf("count the planner starts of %s: %v", doorChild, err)
	}
	if plannerStarts == 0 {
		t.Fatal("reopening the tree queued no restart of the child's planner")
	}
	wantTheWaitingStartToAct(rig, token, called)
}

func (r *childArchitectRig) seedLegacyArchitectStart() {
	r.t.Helper()
	child := r.member(doorChild, doorRoot, phase.Planning, "in_progress", "V")
	r.put(child)
	holdSlot(r.t, r.pool, doorChild)
	at := time.Now()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, child.Key, record.IssueBranchOf(child), at))
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, child.Key, record.SuperviseRequest{
		Op: "start", Tree: child.Tree, Role: claim.RoleArchitect, Generation: child.Generation,
	}, at))
}
