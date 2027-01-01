package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestPodUpdateEarlyReleaseAnAnsweredClaimIsHandedNoTaskUntilTheRoundEnds(t *testing.T) {
	t.Parallel()
	const task = "review the pull request"
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	conn := rig.workers[claim.RoleImplementer]
	before := len(conn.Prompts())

	rig.handle(claim.RoleImplementer, supervise.RequestDeliver{Claim: rig.tokens[claim.RoleImplementer], Task: task})
	for _, at := range []time.Duration{time.Minute, 10 * time.Minute} {
		rig.clockAt(podUpdateStart.Add(at))
		rig.tick()
		rig.settle(claim.RoleImplementer)
		if sent := conn.Prompts()[before:]; len(sent) != 0 {
			t.Fatalf("at %s the answered implementer was sent %+v, want nothing until its round ends", rig.clock.Now(), sent)
		}
		if p := rig.claimOf(claim.RoleImplementer).Pending; p == nil || p.Task != task || !p.ConfirmedAt.IsZero() {
			t.Fatalf("at %s the implementer holds %+v, want the task %q held and unconfirmed", rig.clock.Now(), p, task)
		}
	}

	rig.signal(claim.RoleTester, "e4f5a6b")
	rig.awaitReplacement(1, "once the tester answered too")
	rig.awaitSwept(claim.RoleImplementer, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.settle(claim.RoleImplementer)
	if sent := conn.Prompts()[before:]; len(sent) != 0 {
		t.Fatalf("the implementer's process in the replaced pod was sent %+v, want nothing: the replacement holds it until it is displaced", sent)
	}

	rig.displacedInto(claim.RoleImplementer, podUpdateReplacementPod)
	relaunched := rig.workers[claim.RoleImplementer]
	testwait.Eventually(t, "the held task to reach the relaunched implementer once its round ended", func() bool {
		for _, sent := range relaunched.Prompts() {
			if sent.Message == task {
				return true
			}
		}
		return false
	})
}
