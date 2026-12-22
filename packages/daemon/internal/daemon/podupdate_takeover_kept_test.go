package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A released role whose session the daemon then ends again is still named at the end of the round
// over a later pod of the issue's kept volume (workOnRoundPod: a role whose session ended, whatever
// ended it since). The order table's takeover rows run on a pod with a volume of its own, which
// holds nothing from before it, so none of them names the role. suspendedTo brings the kind to its
// end: the implementer and the tester start in releasedPod on the kept volume, and the release
// ends both sessions. The tester wakes into P, the next pod of the same volume. Once the round
// opens and asks the tester, the daemon ends the released implementer's session again, so no agent
// of it ever runs in P. The tester answers, and P goes on its own or is recreated, with or without
// the exchange identity, while the implementer stays queued. Control: a rule under which a second
// end of a claim the release ended takes the pod's earlier work off that claim fails every row; no
// row of the order table fails under it.
func TestATakenOverReleasedRoleIsNamedWhereALaterPodOfItsKeptVolumeWent(t *testing.T) {
	t.Parallel()
	for _, end := range []roundPodEnd{endPodGone, endRecreated, endRecreatedRefusing} {
		t.Run("daemon: "+end.String(), func(t *testing.T) {
			rig := suspendedTo(t, end, daemonTakeoverKeptHeld)
			wantRoundEnd(t, rig, end, daemonTakeoverKeptHeld, holdName(t, claim.RoleImplementer)+" (queued)")
		})
	}
}
