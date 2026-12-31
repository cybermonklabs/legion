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
	if starts := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect); len(starts) != 1 {
		t.Fatalf("the child's architect starts once its tree runs again = %+v, want one start queued", starts)
	}
	wantTheWaitingStartToAct(rig, token, called)
}
