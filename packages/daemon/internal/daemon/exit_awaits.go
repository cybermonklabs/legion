package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// exitAwaits reports whether an architect's exit leaves its issue something that starts the architect again: a
// task another agent runs or will run, an open child, an open ask or a current wait. An issue that is closed,
// parked or out of Legion needs no architect, so its architect's exit awaits nothing that counts as a failure.
func (w *workflowRuntime) exitAwaits(ctx context.Context, c supervise.Claim) (bool, error) {
	reader, ok := w.dispatch.(interface {
		WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
	})
	if !ok {
		return false, fmt.Errorf("cannot read %s from Dispatch for what its architect's exit leaves open", c.Issue)
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, c.Issue)
	if dispatch.Missing(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s from Dispatch for what its architect's exit leaves open: %w", c.Issue, err)
	}
	if snapshot.Issue != c.Issue {
		return false, fmt.Errorf("Dispatch answered the read of %s with %s", c.Issue, snapshot.Issue)
	}
	return exitLeavesOpen(snapshot), nil
}

func exitLeavesOpen(snapshot dispatch.WorkflowSnapshot) bool {
	if !snapshot.Open || !snapshot.Labeled || dispatch.Parked(snapshot.Status) {
		return true
	}
	if slices.ContainsFunc(snapshot.Children, func(child dispatch.WorkflowChild) bool {
		return child.Open && !dispatch.Parked(child.Status)
	}) {
		return true
	}
	if people := snapshot.People; people != nil {
		if slices.ContainsFunc(people.Asks, func(ask dispatch.WorkflowAsk) bool { return ask.State == "open" }) ||
			slices.ContainsFunc(people.Waits, func(wait dispatch.WorkflowWait) bool {
				return wait.Current && wait.Acknowledged == nil && wait.AcknowledgedEventID == nil
			}) {
			return true
		}
	}
	return tasksRunWithoutTheArchitect(snapshot)
}

// tasksRunWithoutTheArchitect reports whether an open task of the plan can finish without the architect: a task
// that needs one of the architect's own open tasks, directly or through another task, waits on the architect
// that exited.
func tasksRunWithoutTheArchitect(snapshot dispatch.WorkflowSnapshot) bool {
	needs := make(map[string][]string)
	if snapshot.Plan != nil {
		for _, task := range snapshot.Plan.Tasks {
			needs[task.ID] = task.Needs
		}
	}
	var open []string
	waitsOnArchitect := make(map[string]bool)
	for _, slot := range snapshot.Tasks {
		if slot.ClosedAt != nil || slot.Cancelled {
			continue
		}
		open = append(open, slot.ID)
		if slot.Role == string(claim.RoleArchitect) && slot.Child == nil {
			waitsOnArchitect[slot.ID] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for _, id := range open {
			if !waitsOnArchitect[id] && slices.ContainsFunc(needs[id], func(need string) bool { return waitsOnArchitect[need] }) {
				waitsOnArchitect[id], grew = true, true
			}
		}
	}
	return slices.ContainsFunc(open, func(id string) bool { return !waitsOnArchitect[id] })
}
