package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestATakenOverReleasedRoleStaysSuspendedWhenTheLaterPodGoes(t *testing.T) {
	t.Parallel()
	for _, end := range []roundPodEnd{endPodGone, endRecreated, endRecreatedRefusing} {
		t.Run("daemon: "+end.String(), func(t *testing.T) {
			rig := suspendedTo(t, end, daemonTakeoverKeptHeld)
			wantRoundEnd(t, rig, end, daemonTakeoverKeptHeld, "")
			if got := rig.claimOf(claim.RoleImplementer); !got.PassedOverByRound() {
				t.Fatalf("the implementer did not stay suspended: %+v", got)
			}
		})
	}
}
