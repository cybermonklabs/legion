package legionkit

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func HasJoinedMerge(w *workflowstore.TaskWorkflow) bool {
	if !w.Open || !w.Plan.TaskForm() {
		return false
	}
	plan := w.MergePlan()
	return slices.ContainsFunc(plan.Tasks, func(task workflowstore.PlanTask) bool {
		source := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		return source != nil && w.AttemptTask(source).ProducesWork() && plan.SeparatelyMerges(task) &&
			!source.Delivered && len(w.MergeContributors(source)) > 1
	})
}
