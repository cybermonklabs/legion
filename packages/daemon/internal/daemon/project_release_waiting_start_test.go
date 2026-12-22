package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// On any other day a start of a role the deployment defined after the issue's pod was built, which
// waits on that pod (the outbox's roleWaitsForItsPod), opens the pod's update round at the next
// sweep, and so does a claim whose pod the runtime reads as built without its role
// (TestAStartThatWaitsOnThePodOpensARoundAtOnce). While the project release holds the daemon, the
// sweep runs no pod update round (supervision.sweepOnce), so neither opens one: a round would ask
// the pod's roles again and replace a pod the release asks and deletes itself. The sweep after the
// mark is clear opens it.
func TestAReleasedDaemonOpensNoRoundForAClaimThatWaitsOnItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drift func(*podUpdateRig)
	}{
		{name: "a start that waits on the pod", drift: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) }},
		{name: "a claim of a role the pod lacks", drift: func(r *podUpdateRig) {
			r.driftsBy(runtime.DriftReason{Kind: runtime.DriftRoles, Text: "roles implementer, tester, without checker"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			release := releasedMark(t)
			rig.s.plan.release = release
			tc.drift(rig)
			sweep := func() {
				rig.s.sweepOnce(rig.ctx)
				for role := range rig.tokens {
					rig.awaitPosted(role)
				}
			}
			for i := range 3 {
				if i > 0 {
					rig.clock.advance(time.Minute)
				}
				sweep()
			}
			rig.wantNoRound("three sweeps while the project release holds, " + tc.name)

			release.unmark()
			sweep()
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				rig.awaitRound(role, podUpdateRound)
			}
		})
	}
}
