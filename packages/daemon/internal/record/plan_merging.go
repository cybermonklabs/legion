package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// TaskMerges reports whether this task's own work is meant to merge.
func (p StoredPlan) TaskMerges(task PlanTask) bool {
	needed := false
	if !task.Merges {
		for _, other := range p.Tasks {
			if slices.Contains(other.Needs, task.Task) {
				needed = true
				break
			}
		}
	}
	return plan.TaskMerges(task.Block(), needed, len(task.Needs) == 0 && p.Implements(task.Task))
}
