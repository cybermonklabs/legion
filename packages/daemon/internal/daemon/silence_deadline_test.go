package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// endsATurn is role's worker taking one turn and resting: its turn starts, which is the moment
// the record judges it from, and ends, each a write of its claim.
func (r *podUpdateRig) endsATurn(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	r.handle(role, supervise.StreamTurnStart{Claim: token})
	r.handle(role, supervise.StreamTurnEnd{Claim: token})
	r.awaitClaim(role, "its turn to end", func(c supervise.Claim) bool { return c.State != supervise.StateWorking })
}

// silenceRows is how many silence deadlines role's claim holds.
func (r *podUpdateRig) silenceRows(role claim.Role) int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from silence_deadlines where token = $1`, string(r.tokens[role])).Scan(&rows); err != nil {
		r.t.Fatalf("read the silence deadlines of the %s: %v", role, err)
	}
	return rows
}

// A silent worker is told at its deadline, with no minute sweep: the end of its turn writes its
// claim's deadline due at once, the wake then judges it inside the bound and moves the deadline to
// its last step past the bound, and the wake at that moment tells its architect.
func TestASilentWorkersDeadlineTellsItAtItsDueTime(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.endsATurn(worker)
	next, ok := rig.s.wakeDueSilences(rig.ctx)
	if want := rig.lastStep(worker).Add(podUpdateSilence); !ok || !next.Equal(want) {
		t.Fatalf("after the wake inside the bound the next deadline is %s (%t), want the last step past the bound, %s", next, ok, want)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the wake inside the bound told %+v, want nothing", notices)
	}
	rig.clock.advance(podUpdateSilence + time.Minute)
	rig.s.wakeDueSilences(rig.ctx)
	if notices := rig.silenceNotices(); len(notices) != 1 {
		t.Fatalf("the wake at the deadline told %d notices, want the one its architect is owed", len(notices))
	}
}

// A worker that steps before its deadline is not told at that deadline: the wake there judges its
// new last step, inside the bound, and moves the deadline to that step past the bound. A worker
// whose claim leaves its rest between turns, its next turn starting, holds no deadline at all.
func TestAWorkerThatStepsOrWorksIsNotToldAtItsOldDeadline(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	worker := claim.RoleImplementer
	rig.endsATurn(worker)
	rig.s.wakeDueSilences(rig.ctx)
	rig.clock.advance(podUpdateSilence / 2)
	rig.stepped(worker)
	rig.clock.advance(podUpdateSilence/2 + time.Minute)
	next, ok := rig.s.wakeDueSilences(rig.ctx)
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the wake at the old deadline told %+v, want nothing: the worker stepped since", notices)
	}
	if want := rig.lastStep(worker).Add(podUpdateSilence); !ok || !next.Equal(want) {
		t.Fatalf("after the wake at the old deadline the next deadline is %s (%t), want the new step past the bound, %s", next, ok, want)
	}
	rig.handle(worker, supervise.StreamTurnStart{Claim: rig.tokens[worker]})
	rig.awaitClaim(worker, "its next turn to start", func(c supervise.Claim) bool { return c.State == supervise.StateWorking })
	if rows := rig.silenceRows(worker); rows != 0 {
		t.Fatalf("the working worker holds %d silence deadlines, want none", rows)
	}
}
