package admit

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// At cap 1 a root that holds the project's only slot, on Dispatch's workflow route with a plan whose tasks name
// roles and whose delegate task binds its open child, keeps that slot while the task waits for the child (an open
// child makes no wait for the whole parent there). The child it filed and released must still start: otherwise
// the parent waits on the child and the child waits in line for the parent's slot, and neither ever ends.
func TestAtCapOneTheReleasedChildOfAParentThatHoldsTheLastSlotStarts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 1)
	openGate(t, pool, admission, "gate-approved")
	plan := &dispatch.WorkflowPlan{ID: "default-parent", Source: "default", Tasks: []dispatch.WorkflowTask{
		{ID: "independent", Role: "implementer"},
		{ID: "delegate", Role: "implementer", ChildIssue: cfFirst},
		{ID: "dependent", Role: "tester", Needs: []string{"delegate"}},
	}}
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		switch key {
		case cfRoot:
			return dispatch.WorkflowSnapshot{Issue: cfRoot, Project: testProject, Revision: 9, Status: "in_progress", Open: true, Labeled: true,
				Plan: plan, Children: []dispatch.WorkflowChild{{TaskKey: "default/delegate", WorkflowIssueState: dispatch.WorkflowIssueState{
					Issue: cfFirst, Status: "todo", Open: true,
				}}}, Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
		case cfFirst:
			return dispatch.WorkflowSnapshot{Issue: cfFirst, Project: testProject, Revision: 9, Status: "todo", Open: true,
				Parent: &dispatch.WorkflowTaskReference{Issue: cfRoot, TaskKey: "default/delegate"}, Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
		}
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("this test reads no workflow of %s", key)
	}, func(string) {})
	seedMirrorChild(t, pool, cfFirst, "todo", cfRoot)
	releaseChild(t, pool, admission, "release-first", cfFirst, cfRoot, 9)
	tick(t, pool, admission, "tick-rank")
	ctx := admission.ReadTaskAdmission(t.Context(), []string{cfRoot, cfFirst})
	if _, err := applyRankedFact(t, ctx, pool, "controller", "tick-read", intake.ControllerTick{}, engineStub{}, admission); err != nil {
		t.Fatalf("apply the tick with the workflow reads of %s and %s: %v", cfRoot, cfFirst, err)
	}

	root, child := issue(t, pool, cfRoot), issue(t, pool, cfFirst)
	t.Logf("read back: %s at %s holding a slot %t; %s at %s, status %s, holding a slot %t, %d architect starts; slots %+v",
		cfRoot, root.Phase, holdsSlot(t, pool, cfRoot), cfFirst, child.Phase, child.Status, holdsSlot(t, pool, cfFirst),
		architectStarts(t, pool, cfFirst), slots(t, pool))
	if !holdsSlot(t, pool, cfRoot) {
		t.Fatalf("%s at %s holds no slot; this test needs the parent to keep the project's only slot while its task waits for %s",
			cfRoot, root.Phase, cfFirst)
	}
	if child.Status != "in_progress" || architectStarts(t, pool, cfFirst) != 1 {
		t.Fatalf("at cap 1, while %s holds the only slot, its released child %s is at %s, status %s, with %d architect starts; want it started: in_progress with its architect",
			cfRoot, cfFirst, child.Phase, child.Status, architectStarts(t, pool, cfFirst))
	}
}
