package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A worker in a message turn whose pod dies after its issue moved to another tree is relaunched in the tree its claim
// still names, which the issue has left, and the runtime refuses that launch (runtime.ErrLaunchOfLeftTree). The
// refusal is the move's, not a fault of the launch: it charges no launch failure and tries no second launch there.
// The claim waits, queued, for the start in the issue's new tree, which moves it there; it is not failed after three
// such refusals, standing still until someone retries it.
func TestAWorkerWhosePodDiesAfterItsIssueMovedIsNotChargedForTheLeftTreesRefusal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	refused := 0
	refuse := func(context.Context) error {
		refused++
		return runtime.ErrLaunchOfLeftTree
	}
	h.rt.OnResume, h.rt.OnSpawn = refuse, refuse
	err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
	if err != nil && !errors.Is(err, runtime.ErrLaunchOfLeftTree) {
		t.Fatalf("the relaunch after the pod's death answered %v, want nothing or the left tree's refusal", err)
	}
	c := h.claim()
	if c.Budgets.LaunchFailures != 0 || c.State != StateQueued || refused != 1 {
		t.Fatalf("after the pod's death the claim is %s with %d launch failures charged, after %d launches the runtime refused as naming a tree the issue left; want it queued with none charged after one refused launch",
			c.State, c.Budgets.LaunchFailures, refused)
	}
	if c.Pending == nil {
		t.Fatalf("the worker's message turn is gone from the claim after the refusal, want it pending for the start in the issue's new tree")
	}
}
