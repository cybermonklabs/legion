package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A person's close of the root makes its tree linger with no stop of the child, and the child's
// first architect start, queued at its admission, waits. A person's todo of the root reopens the
// tree, and that same start launches the architect.
func TestAChildsArchitectFirstStartHeldByALingerIsQueuedWhenTheTreeReopens(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	admitChildBeforeClosingTree(rig)
	wantFirstStartHeldByLinger(rig)
	before := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect)
	called := len(rig.rt.Calls())

	reopenTheRoot(rig)
	after := roleStartRows(t, rig.pool, doorChild, claim.RoleArchitect)
	if len(before) != 1 || len(after) != 1 || after[0].row.ID != before[0].row.ID {
		t.Fatalf("the child's architect starts after the tree reopened = %+v, want the original held start %+v", after, before)
	}
	wantTheWaitingStartToAct(rig, mustClaimToken(t, doorChild, claim.RoleArchitect), called)
}
