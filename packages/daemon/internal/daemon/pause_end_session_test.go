package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A pause's stop of a ready role ends the role's session and keeps it: its process goes, the claim
// is queued with its recorded session and no process, and the pause's stop row ends `stopped`. No
// stored state of the claim keeps it down: the resume starts what the desired state wants.
func TestAPauseStopEndsTheSessionOfAReadyRoleAndLeavesItQueued(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleArchitect)
	sup, _ := r.supervisor()
	architect := launchedClaim(t, sup, pauseIssue, pauseIssue, claim.RoleArchitect)
	machine, _ := sup.Machine(architect)
	session := machine.Claim().Session
	held := r.pauseLegion()
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}

	if err := runner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleArchitect, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now())); err != nil {
		t.Fatalf("the pause's stop of the ready architect: %v", err)
	}
	if c := machine.Claim(); c.State != supervise.StateQueued || c.Session != session || c.Locator != nil {
		t.Fatalf("the architect after the pause's stop = %s with session %q (want %q) and locator %+v; want it queued with its session kept and no process",
			c.State, c.Session, session, c.Locator)
	}
	if got := r.stops(held.ID, claim.RoleArchitect); len(got) != 1 || got[0].end != store.PauseStopStopped {
		t.Fatalf("the architect's stops = %+v, want one ended stopped", got)
	}
}
