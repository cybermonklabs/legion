package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *podUpdateRig) sweepsWithNoOtherWait(n int) {
	r.t.Helper()
	r.podAwaited = false
	r.sweepsSettled(n)
}

func TestNoDifferenceOfAPodButItsRepositoryOpensARoundWhileNoRoleWaits(t *testing.T) {
	t.Parallel()
	for _, declared := range runtime.DriftDeclarations() {
		opens := declared.Kind == runtime.DriftRepository
		t.Run(string(declared.Kind), func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			// A running subagent holds the pod, so a round that opens stays open through the sweeps.
			rig.reportsBackgroundWork(claim.RoleImplementer, "subagent")
			rig.driftsBy(driftOf(declared.Kind))
			rig.sweepsWithNoOtherWait(5)
			if opens {
				if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
					t.Errorf("the implementer records round %q over a repository the issue has left, want the round %s", c.UpdateRound, podUpdateRound)
				}
				return
			}
			rig.wantNoRound("five sweeps over a pod that differs by its " + string(declared.Kind))

			next := rig.restart()
			next.driftsBy(driftOf(declared.Kind))
			next.clock.advance(time.Minute)
			next.sweepsWithNoOtherWait(2)
			next.wantNoRound("the sweeps of a restarted daemon over that pod")
		})
	}
}

func TestARoundAnEarlierReleaseLeftOpenRunsToItsEndWhileNoRoleWaits(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, asked := range []bool{true, false} {
		name := "the earlier release had asked"
		if !asked {
			name = "the earlier release had not asked yet"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var next *podUpdateRig
			if asked {
				rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
				rig.drifts(podUpdateDrift)
				rig.tick()
				for _, role := range roles {
					rig.awaitInRound(role, podUpdateRound)
				}
				next = rig.restart()
			} else {
				left := func(role claim.Role) podUpdateRole {
					r := leftByTheEarlierRelease(role, false)
					r.unasked = true
					return r
				}
				next = newPodUpdateRig(t, left(claim.RoleImplementer), left(claim.RoleTester)).restart()
			}
			next.drifts(podUpdateDrift)
			next.podAwaited = false
			for _, role := range roles {
				next.reportsBackgroundWork(role, "subagent")
			}
			next.tick()
			for _, role := range roles {
				if c := next.awaitInRound(role, podUpdateRound); c.UpdateRound != podUpdateRound {
					t.Fatalf("the %s after the upgrade is in round %q, want the open round %s", role, c.UpdateRound, podUpdateRound)
				}
			}
			if calls := next.replacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times while both roles' subagents ran", len(calls))
			}
			for _, role := range roles {
				next.signal(role, "a1b2c3d")
			}
			next.awaitReplacement(1, "once both roles reported that nothing runs in the round that the earlier release left open")
		})
	}
}

func TestARoleWithNoProcessAndNoWaitForThePodOpensNoRound(t *testing.T) {
	t.Parallel()
	failed := queuedRole(claim.RolePlanner)
	failed.state = supervise.StateFailed
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), queuedRole(claim.RoleTester), failed)
	rig.drifts(podUpdateDrift)
	rig.sweepsWithNoOtherWait(3)
	rig.wantNoRound("three sweeps over a pod that differs while a queued and a failed role wait for nothing")
}

func TestALaunchRefusedForItsPodOpensTheRoundThatItsPodsDifferenceOpens(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		kind  runtime.DriftKind
		opens bool
	}{
		{name: "another session store", kind: runtime.DriftSessionStore, opens: true},
		{name: "no exchange identity, nor a Codex role's broker token", kind: runtime.DriftExchangeIdentity, opens: true},
		{name: "a Codex role's ServiceAccount", kind: runtime.DriftAccount, opens: true},
		{name: "a Codex role's image, which drains", kind: runtime.DriftImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			refusals := rig.refuseLaunches()
			rig.driftsBy(driftOf(tc.kind))
			rig.sweepsWithNoOtherWait(1)
			rig.wantNoRound("a sweep before the tester's launch was refused")

			rig.goneRefused(refusals, claim.RoleTester, podUpdatePod, false)
			rig.sweepsWithNoOtherWait(1)
			if !tc.opens {
				rig.wantNoRound("a sweep after the tester's launch was refused, over a difference that drains")
				return
			}
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
				t.Errorf("the implementer records round %q while the tester's launch waits for the pod, want the round %s", c.UpdateRound, podUpdateRound)
			}
		})
	}
}

func TestACacheThatIsNotReadyIsToldOnlyWhileARoleWaitsForThePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.s.runtime = &stalledOpeningCacheRuntime{podUpdateCacheRuntime: &podUpdateCacheRuntime{Runtime: rig.rt},
		wait: errors.New("the replacement repository cache is failing")}
	refusals := rig.refuseLaunches()
	rig.driftsBy(driftOf(runtime.DriftSessionStore))
	heldPastTheGrace := func() []string {
		rig.sweepsWithNoOtherWait(1)
		rig.clock.advance(podUpdateGrace)
		rig.sweepsWithNoOtherWait(1)
		return rig.podWaitHeldReasons()
	}
	if told := heldPastTheGrace(); len(told) != 0 {
		t.Fatalf("the controller was told %q of a round that opens for nobody, want nothing", told)
	}
	rig.goneRefused(refusals, claim.RoleTester, podUpdatePod, false)
	if told := heldPastTheGrace(); len(told) != 1 {
		t.Fatalf("the controller was told %q while the tester's launch waits for the pod, want one notice of the cache", told)
	}
}
