package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A worker in a message turn whose pod dies after its issue moved to another tree is relaunched in the tree its claim
// still names, which the issue has left, and the runtime refuses that launch (runtime.ErrLaunchOfLeftTree). The
// refusal is the move's, not a fault of the launch: it charges no launch failure beyond what the death itself
// charges (Charges(runtime.OutcomeProcessDied)), which the same death with a launch the runtime takes shows, and it
// tries no second launch there. The claim waits, queued, for the start in the issue's new tree, which moves it there;
// it is not failed after three such refusals, standing still until someone retries it.
func TestAWorkerWhosePodDiesAfterItsIssueMovedIsNotChargedForTheLeftTreesRefusal(t *testing.T) {
	t.Parallel()
	died := func(h *harness, relaunch func(context.Context) error) error {
		h.reach(StateWorking)
		if relaunch != nil {
			h.rt.OnResume, h.rt.OnSpawn = relaunch, relaunch
		}
		return h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
	}
	taken := newHarness(t)
	if err := died(taken, nil); err != nil {
		t.Fatalf("the relaunch after the pod's death, with a launch the runtime takes, answered %v", err)
	}
	deathCharges := taken.claim().Budgets.LaunchFailures
	h := newHarness(t)
	refused := 0
	err := died(h, func(context.Context) error {
		refused++
		return runtime.ErrLaunchOfLeftTree
	})
	if err != nil && !errors.Is(err, runtime.ErrLaunchOfLeftTree) {
		t.Fatalf("the relaunch after the pod's death answered %v, want nothing or the left tree's refusal", err)
	}
	c := h.claim()
	if c.Budgets.LaunchFailures != deathCharges || c.State != StateQueued || refused != 1 {
		t.Fatalf("after the pod's death the claim is %s with %d launch failures charged, after %d launches the runtime refused as naming a tree the issue left; want it queued with the %d the death charges when the runtime takes the launch, after one refused launch",
			c.State, c.Budgets.LaunchFailures, refused, deathCharges)
	}
	if c.Pending == nil {
		t.Fatalf("the worker's message turn is gone from the claim after the refusal, want it pending for the start in the issue's new tree")
	}
}

// A child's architect whose issue moved to another tree is refused each launch in the tree its claim still names
// (runtime.ErrLaunchOfLeftTree). The refusal is the move's, not the launch's, so twice the launch failure limit of
// such refusals spends none of the claim's launch budget and tells the issue nothing
// (Deps.ArchitectLaunchesFailing), which launch failures that reach the limit do
// (TestAnArchitectsIssueIsToldEachTimeItsFailedLaunchesReachTheLimit).
func TestAChildArchitectsLaunchesTheLeftTreeRefusesSpendNoLaunchBudgetAndTellNoOne(t *testing.T) {
	t.Parallel()
	const limit = 3
	child := rootClaim()
	child.Token, child.Issue = "legion-legion-legion-209-architect", "LEGION-209"
	h := newBareHarness(t)
	h.deps.Limits.LaunchFailures = limit
	var told []int
	h.deps.ArchitectLaunchesFailing = func(c Claim) { told = append(told, c.Budgets.LaunchFailures) }
	refused := 0
	refuse := func(context.Context) error {
		refused++
		return runtime.ErrLaunchOfLeftTree
	}
	h.rt.OnResume, h.rt.OnSpawn = refuse, refuse
	h.token = child.Token
	if _, err := h.store.PutClaim(h.ctx, child); err != nil {
		t.Fatal(err)
	}
	h.start(child)
	for range 2 * limit {
		if err := h.handle(RequestSpawn{Claim: h.token}); err != nil && !errors.Is(err, runtime.ErrLaunchOfLeftTree) {
			t.Fatalf("the launch of the architect of %s in %s, which its issue left, answered %v, want nothing or the left tree's refusal",
				child.Issue, child.Tree, err)
		}
	}
	c := h.claim()
	if len(told) != 0 || c.Budgets.LaunchFailures != 0 || c.State != StateQueued || refused != 2*limit {
		t.Fatalf("after %d launches the runtime refused as naming a tree the issue left, the architect is %s with %d launch failures charged and its issue was told at %v failed launches; want %d refused launches, the architect queued with none charged, and no one told",
			refused, c.State, c.Budgets.LaunchFailures, told, 2*limit)
	}
}
