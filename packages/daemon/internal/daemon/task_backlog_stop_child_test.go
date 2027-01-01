package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

// A person's backlog of a root holds the child at work beneath it (R36, spec.md:305-307). Where the
// backlog's notification is lost, the give-up's read takes the stop (recoverTaskStop) and must leave
// the child as the delivered backlog leaves it: stopped by the root and out of the workflow.
func TestBacklogStopTheGiveUpsReadStopsTheRootsChildAsTheDeliveredBacklogDoes(t *testing.T) {
	t.Parallel()
	want, wantActor := backlogStopPath(t, "the control, the backlog delivered", backlogStopChild, true, func(t *testing.T, rig *backlogStopRig) {
		withBacklogStopChild(t, rig, 1)
		rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
		rig.pass(t)
	})
	if want.StoppedBy != backlogStopRoot || want.Phase == phase.Implementing {
		t.Fatalf("the delivered backlog of %s leaves its child %s at %+v, want it stopped by %s and out of the workflow: the control cannot fail",
			backlogStopRoot, backlogStopChild, want, backlogStopRoot)
	}
	got, actor := backlogStopPath(t, "the give-up's read", backlogStopChild, true, func(t *testing.T, rig *backlogStopRig) {
		withBacklogStopChild(t, rig, 1)
		rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
		rig.giveUp(t, backlogStopRoot)
		rig.client.noWrites(t)
	})
	if got != want || actor != wantActor {
		t.Fatalf("the give-up's read of %s's backlog leaves its child %s at %+v stopped by the actor %q, want it as the delivered backlog leaves it, %+v by %q",
			backlogStopRoot, backlogStopChild, got, actor, want, wantActor)
	}
}
