package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestAReleasedDaemonOpensNoRoundForAClaimThatWaitsOnItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		roles []podUpdateRole
		waits func(*podUpdateRig)
	}{
		{name: "a start that waits on the pod", waits: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) }},
		{name: "a claim of a role the pod lacks", roles: []podUpdateRole{suspendedChecker()}, waits: func(r *podUpdateRig) {
			r.wantCheckerWaitsUncharged("the operator's resume", r.operatorResumes())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, append(tc.roles, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))...)
			release := releasedMark(t)
			rig.s.plan.release = release
			tc.waits(rig)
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
