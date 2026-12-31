package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func newCommandRoundRig(t *testing.T) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return c.Role == claim.RoleImplementer }
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleTester)
	return rig
}

func (r *podUpdateRig) keepsItsPod(when string) {
	r.t.Helper()
	for _, late := range []time.Duration{0, time.Hour, 24 * time.Hour} {
		r.clockAt(podUpdateBound.Add(late))
		r.sweepSettled()
		if calls := r.replacements(); len(calls) != 0 {
			r.t.Fatalf("%s after the bound, %s, the pod was replaced %d times", late, when, len(calls))
		}
	}
}

func TestPodUpdateWaitsPastItsBoundForADeclaredJob(t *testing.T) {
	t.Parallel()
	rig := newCommandRoundRig(t)
	rig.reportsBackgroundWork(claim.RoleImplementer, claim.DeclaredJob)
	rig.keepsItsPod("while its agent waited for its own job")
	told := rig.notices()
	if len(told) != 1 || !strings.Contains(told[0].Reason, "declared a wait for its own job") {
		t.Fatalf("the controller was told %+v, want once that the pod waits for a declared job", told)
	}
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.awaitReplacement(1, "after the job ended")
}

func TestPodUpdateWaitsPastItsBoundForTheTurnOfAnAgentByCommand(t *testing.T) {
	t.Parallel()
	rig := newCommandRoundRig(t)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.clockAt(podUpdateStart.Add(time.Minute))
	rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: rig.tokens[claim.RoleImplementer]})
	rig.keepsItsPod("in the turn of an agent by command")
	if told := rig.notices(); len(told) != 0 {
		t.Fatalf("the controller was told %+v of a turn that runs, want nothing", told)
	}
	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleImplementer], Generation: rig.claimOf(claim.RoleImplementer).Generation})
	rig.sweepSettled()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before the daemon knew if the ended turn left a job", len(calls))
	}
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.awaitReplacement(1, "after the turn, with no job")
}

func TestPodUpdateDoesNotWaitPastItsBoundForALauncherThatIsAway(t *testing.T) {
	t.Parallel()
	rig := newCommandRoundRig(t)
	rig.conns.Remove(rig.tokens[claim.RoleImplementer])
	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound, when nobody can say what the agent does")
}

func TestPodUpdateTheLastLookBeforeTheReplacementSeesADeclaredJob(t *testing.T) {
	t.Parallel()
	rig := newCommandRoundRig(t)
	rig.reportsNothingRunning(claim.RoleImplementer)
	held := false
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		held = true
		rig.reportsBackgroundWork(claim.RoleImplementer, claim.DeclaredJob)
	})
	rig.clockAt(podUpdateBound)
	for range 20 {
		if held {
			break
		}
		rig.sweepSettled()
	}
	rig.settleAll()
	if !held {
		t.Fatal("the round asked for no replacement, so the last look was not shown")
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times over a job that its agent declared before the last look", len(calls))
	}
}
