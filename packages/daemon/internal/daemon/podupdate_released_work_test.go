package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAfterRestartARecreatedPodEndsTheRoundWithoutNamingTheNewWorker(t *testing.T) {
	t.Parallel()
	implementer, tester, reviewer := claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer
	rig := newPodUpdateRig(t, podUpdateRole{role: implementer, state: supervise.StateQueued},
		podUpdateRole{role: tester, state: supervise.StateQueued}, podUpdateRole{role: reviewer, state: supervise.StateQueued})
	refusals := rig.refuseLaunches()
	rig.ownsKeptVolume(keptVolumeMadeAt)
	rig.startInPod(tester, releasedPod)
	rig.startInPod(reviewer, releasedPod)
	rig.releases(releasedPod, tester, reviewer)
	rig.wakesInto(tester, podUpdatePod)
	refusals.refuse(implementer, podUpdatePod)
	rig.refusedFirstLaunch(implementer)
	rig.drifts(podUpdateExchangeDrift)

	rig.tick()
	rig.awaitRound(implementer, podUpdateRound)
	rig.awaitRound(reviewer, podUpdateRound)
	rig.awaitInRound(tester, podUpdateRound)
	rig.signal(tester, "c0ffee")

	rig, refusals = rig.restarted()
	rig.ownsKeptVolume(keptVolumeMadeAt)
	if c := rig.claimOf(implementer); c.Session != "" || c.RegisteredPods.Unknown || len(c.RegisteredPods.Pods) != 0 {
		t.Fatalf("after the restart the implementer has session %q and set %+v, want no session and a known, empty set", c.Session, c.RegisteredPods)
	}
	refusals.refuse(implementer, podUpdatePod)
	rig.refusedFirstLaunch(implementer)

	rig.displacedInto(tester, podUpdateReplacementPod)
	if pod := rig.retriesInto(refusals, implementer, podUpdateReplacementPod); pod != podUpdateReplacementPod {
		t.Fatalf("the implementer's retry came up in pod %s, want the pod in P's place, %s", pod, podUpdateReplacementPod)
	}
	rig.registerInto(implementer, podUpdateReplacementPod)
	for _, role := range []claim.Role{implementer, tester} {
		rig.rt.ScriptPodDrift(rig.tokens[role])
	}
	rig.awaitSwept(implementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.settleAll()

	ended := rig.wantRoundGone(podWentOverLine, podUpdateRound, podUpdatePod, reviewer)
	wantRetainedVolume(t, ended, true)
}
