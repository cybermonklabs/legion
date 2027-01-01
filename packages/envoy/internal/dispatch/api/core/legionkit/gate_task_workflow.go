package legionkit

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func HasJoinedMerge(w *workflowstore.TaskWorkflow) bool {
	if !w.Open || !w.Plan.TaskForm() {
		return false
	}
	return slices.ContainsFunc(w.Plan.Tasks, func(task workflowstore.PlanTask) bool {
		source := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		return source != nil && workflowstore.PlanTask(source.Definition).ProducesWork() && w.SeparatelyMerges(task) &&
			!source.Delivered && len(w.MergeContributors(source)) > 1
	})
}
