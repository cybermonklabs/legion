package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// exitAwaits reports whether an architect's exit leaves its issue something that starts the architect again: a
// task another agent runs or will run, an open child, an open ask or a current wait of the architect's. An issue
// that is closed, out of the workflow or out of Legion needs no architect, so its architect's exit awaits nothing
// that counts as a failure.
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
	children, err := store.ReadOnly(ctx, w.pool, "read the children of an exiting architect's issue",
		func(ctx context.Context, tx pgx.Tx) (map[string][]record.DispatchIssueRow, error) {
			return w.records.DispatchChildren(ctx, tx, []string{c.Issue})
		})
	if err != nil {
		return false, fmt.Errorf("read the children of %s for what its architect's exit leaves open: %w", c.Issue, err)
	}
	return exitLeavesOpen(snapshot, children[c.Issue]), nil
}

// exitLeavesOpen reads the children of the issue from the snapshot, which names those bound to a task of the
// plan, and from the local mirror of Dispatch, which also holds those a managing architect released unbound.
func exitLeavesOpen(snapshot dispatch.WorkflowSnapshot, children []record.DispatchIssueRow) bool {
	if !snapshot.Open || !snapshot.Labeled || record.OutOfWorkflow(snapshot.Status) {
		return true
	}
	if slices.ContainsFunc(snapshot.Children, func(child dispatch.WorkflowChild) bool { return childRuns(child.WorkflowIssueState) }) ||
		slices.ContainsFunc(children, func(child record.DispatchIssueRow) bool {
			return childRuns(dispatch.WorkflowIssueState{Issue: child.Key, Status: child.Status, Open: child.Status != "cancelled"})
		}) {
		return true
	}
	if people := snapshot.People; people != nil {
		if slices.ContainsFunc(people.Asks, func(ask dispatch.WorkflowAsk) bool { return ask.State == "open" }) ||
			slices.ContainsFunc(people.Waits, func(wait dispatch.WorkflowWait) bool {
				return wait.TaskWait == nil && wait.TaskKey == nil && wait.Attempt == nil &&
					wait.Current && wait.Acknowledged == nil && wait.AcknowledgedEventID == nil
			}) {
			return true
		}
	}
	return tasksRunWithoutTheArchitect(snapshot)
}

func childRuns(child dispatch.WorkflowIssueState) bool {
	return child.Open && !record.OutOfWorkflow(child.Status)
}

// tasksRunWithoutTheArchitect reports whether an open task of the plan runs or will run without the architect, or
// starts the architect itself: one with an attempt or ready to launch, one bound to a running child, one that
// needs another issue's work, or one that needs such a task. An architect's task starts the architect again once
// it is ready for a new take, or launch-ready with no report. A task held for what nobody will do, such as the
// architect's own open task or an approval never asked, is no work that starts the architect again.
func tasksRunWithoutTheArchitect(snapshot dispatch.WorkflowSnapshot) bool {
	tasks := make(map[string]dispatch.WorkflowTask)
	if snapshot.Plan != nil {
		for _, task := range snapshot.Plan.Tasks {
			tasks[task.ID] = task
		}
	}
	var waiting []string
	runs := make(map[string]bool)
	for _, slot := range snapshot.Tasks {
		switch {
		case slot.ClosedAt != nil || slot.Cancelled:
		case slot.Child != nil:
			runs[slot.ID] = childRuns(*slot.Child)
		case slot.Role == string(claim.RoleArchitect):
			attempt, found := taskAttemptOf(snapshot, slot.Attempt)
			runs[slot.ID] = slot.Ready || slot.LaunchReady && (!found || attempt.Report == nil)
		case slot.Attempt != "" || slot.Ready || slot.LaunchReady || len(tasks[slot.ID].QualifiedNeeds) != 0:
			runs[slot.ID] = true
		default:
			waiting = append(waiting, slot.ID)
		}
	}
	for grew := true; grew; {
		grew = false
		for _, id := range waiting {
			if !runs[id] && slices.ContainsFunc(tasks[id].Needs, func(need string) bool { return runs[need] }) {
				runs[id], grew = true, true
			}
		}
	}
	for _, run := range runs {
		if run {
			return true
		}
	}
	return false
}
