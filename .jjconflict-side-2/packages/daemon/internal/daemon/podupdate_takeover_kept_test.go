package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestATakenOverReleasedRoleIsNamedWhereALaterPodOfItsKeptVolumeWent(t *testing.T) {
	t.Parallel()
	for _, end := range []roundPodEnd{endPodGone, endRecreated, endRecreatedRefusing} {
		t.Run("daemon: "+end.String(), func(t *testing.T) {
			rig := suspendedTo(t, end, daemonTakeoverKeptHeld)
			wantRoundEnd(t, rig, end, daemonTakeoverKeptHeld, holdName(t, claim.RoleImplementer)+" (queued)")
		})
	}
}
