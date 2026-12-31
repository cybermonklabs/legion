package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestAChildsArchitectFirstStartHeldByALingerIsQueuedWhenTheTreeReopens(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	token := mustClaimToken(t, doorChild, claim.RoleArchitect)
	admitChildBeforeTheTreeStops(rig)
	wantFirstStartHeldByLinger(rig)
	called := len(rig.rt.Calls())

	reopenTheRoot(rig, token)
	resumeTheChild(rig)
	wantAdmittedChild(rig)
	wantSlot(rig, doorChild, true)
	wantQueuedReadmittedChildArchitect(rig)
	wantTheWaitingStartToAct(rig, token, called)
}
