package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestTheTestingMoveDoesNotReadAFormerHeadForCI(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.seedHeadAt(headTwo, time.Time{})
	waiting := ofSet(inCI(stateOf("k3", "no", "no_result"), "not_completed"), "k1", "k2", "k3")
	r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
	r.complete(headOne, 3)
	assertPhase(t, r.pool, phase.Reviewing)
	if got := len(r.headReads()); got != 0 {
		t.Fatalf("the tester's report queued %d GitHub reads for pending CI, want none", got)
	}
}
