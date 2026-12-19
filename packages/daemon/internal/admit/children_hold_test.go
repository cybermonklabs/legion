package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A root whose gate opens with a Dispatch child it filed and has not released starts its own
// first phase at the gate's opening: an open child holds no start of its parent, and only the
// parent's close waits for its children. No children-first notice is told.
func TestARootWithAnOpenChildStartsPlanningAtItsGatesOpening(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)

	openGate(t, pool, admission, "gate-approved")

	if root := issue(t, pool, cfRoot); root.Phase != phase.Planning {
		t.Fatalf("the root at its gate's opening with an open child = %s, want planning", root.Phase)
	}
	if told := gateNotices(t, pool, cfRoot, record.NoticeKind("children-first")); len(told) != 0 {
		t.Fatalf("children-first notices = %+v, want none", told)
	}
}
