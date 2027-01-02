package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestAWokenRoleSuspendedBeforeReachingThePodStaysSuspended(t *testing.T) {
	t.Parallel()
	for _, end := range []roundPodEnd{endPodGone, endRecreated, endRecreatedRefusing} {
		t.Run("daemon: "+end.String(), func(t *testing.T) {
			rig := suspendedTo(t, end, daemonSuspendedWokenKept)
			wantRoundEnd(t, rig, end, daemonSuspendedWokenKept, "")
			if got := rig.claimOf(claim.RoleImplementer); !got.PassedOverByRound() {
				t.Fatalf("the implementer did not stay suspended: %+v", got)
			}
		})
	}
}
