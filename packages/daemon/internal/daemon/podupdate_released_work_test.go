package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAfterRestartARecreatedPodEndsTheRoundWithoutNamingWorkersOfOtherPods(t *testing.T) {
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
	rig.awaitAsked(tester, podUpdateRound)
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

	lines := loggedLines(t, rig.logs.String(), podWentOverLine)
	if len(lines) != 1 || lines[0]["keptVolume"] != true {
		t.Fatalf("pod disappearance = %+v, want one report with the retained volume", lines)
	}
	wantField(t, lines[0], "unansweredMembers", reviewer)
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue received an unexpected message after pod disappearance: %q", messages)
	}
}
