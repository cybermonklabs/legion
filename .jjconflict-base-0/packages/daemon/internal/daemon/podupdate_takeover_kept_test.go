package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestATakenOverReleasedRoleIsNamedWhereALaterPodOfItsKeptVolumeWent(t *testing.T) {
	t.Parallel()
	for _, kind := range []memberKind{daemonTakeoverKeptHeld, operatorTakeoverKeptHeld} {
		for _, end := range []roundPodEnd{endPodGone, endRecreated, endRecreatedRefusing} {
			t.Run(string(kind.takenOverBy())+": "+end.String(), func(t *testing.T) {
				rig := suspendedTo(t, end, kind)
				wantRoundEnd(t, rig, end, kind, holdName(t, claim.RoleImplementer)+" (suspended)")
			})
		}
	}
}
