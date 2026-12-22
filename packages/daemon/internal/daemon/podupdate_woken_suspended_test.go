package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A released role whose wake was refused for the round's pod, and whose session the daemon then
// ended before its launch reached any pod, is still named at the end of the round over a later pod
// of the issue's kept volume (workOnRoundPod). The earlier pod and the round's pod mount the same
// kept volume. The order table's takeover rows, and the rows of
// TestATakenOverReleasedRoleIsNamedWhereALaterPodOfItsKeptVolumeWent, end a role the release left
// queued. This test ends a woken one, whose launch is under way. suspendedTo brings the kind to its
// end: the implementer and the tester start in releasedPod on the kept volume, and the release
// ends both sessions. The tester wakes into P, the next pod of the same volume. Once the round
// opens and asks the tester, the implementer's wake is refused for P before its agent registers in
// P, and the daemon ends the woken implementer's session, so its launch reached no pod. The tester
// answers, and P goes on its own or is recreated, with or without the exchange identity, while the
// implementer stays queued. Control: a rule under which the daemon's end of a woken claim whose
// launch is under way takes the pod's earlier work off that claim, so that workOnRoundPod holds of
// it only where an agent of it registered in the round's pod, while a second end of a claim the
// release left queued keeps that work on it, fails every row; no row of the order table fails under
// it.
func TestAWokenReleasedRoleSuspendedBeforeAnyPodIsNamedWhereThePodWent(t *testing.T) {
	t.Parallel()
	for _, end := range []roundPodEnd{endPodGone, endRecreated, endRecreatedRefusing} {
		t.Run("daemon: "+end.String(), func(t *testing.T) {
			rig := suspendedTo(t, end, daemonSuspendedWokenKept)
			wantRoundEnd(t, rig, end, daemonSuspendedWokenKept, holdName(t, claim.RoleImplementer)+" (queued)")
		})
	}
}
