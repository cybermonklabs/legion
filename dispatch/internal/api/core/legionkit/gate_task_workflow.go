package legionkit

import (
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

func HasJoinedMerge(w *workflowstore.TaskWorkflow) bool {
	if !w.Open || !w.Plan.TaskForm() {
		return false
	}
	return slices.ContainsFunc(w.Plan.Tasks, func(task workflowstore.PlanTask) bool {
		source := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		return source != nil && w.OwnsMergeDuty(source, w.ReportedPull(source)) &&
			!source.Delivered && len(w.MergeContributors(source)) > 1
	})
}
