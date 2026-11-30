package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// Merging returns the sorted IDs of tasks whose work merges by itself under the current plan.
// A left task neither merges nor keeps a task it needs from merging.
func (p *StoredPlan) Merging() []string {
	return p.mergeRule(false)
}

// mergeRule applies plan.Merging to the stored rows, including left tasks only when withLeft is true.
func (p *StoredPlan) mergeRule(withLeft bool) []string {
	tasks := make([]plan.Task, 0, len(p.Tasks))
	for _, row := range p.Tasks {
		if row.State == TaskLeft && !withLeft {
			continue
		}
		tasks = append(tasks, plan.Task{ID: row.Task, Needs: row.Needs, PartOf: row.PartOf, Merges: row.Merges})
	}
	return plan.Merging(tasks)
}

// WorkMerged reports whether the task is recorded as done at its merge. Later plan versions can
// change whether the merge rule selects the task, but do not change its recorded state and place.
// It returns false if the plan does not hold the task.
func (p *StoredPlan) WorkMerged(task string) bool {
	for i := range p.Tasks {
		if p.Tasks[i].Task == task {
			return p.Tasks[i].workMerged()
		}
	}
	return false
}

func (t *PlanTask) workMerged() bool {
	return t.State == TaskDone && t.Place == TaskPlace{Kind: PlaceMerge}
}

// TasksThatMerge returns the sorted IDs of tasks whose work already merged or that the merge rule
// selects. Unlike Merging, it reads each left task with the attributes it had before leaving the
// workflow: a pull request can still merge after its issue leaves.
func (p *StoredPlan) TasksThatMerge() []string {
	tasks := p.mergeRule(true)
	for i := range p.Tasks {
		if !p.Tasks[i].workMerged() {
			continue
		}
		if at, found := slices.BinarySearch(tasks, p.Tasks[i].Task); !found {
			tasks = slices.Insert(tasks, at, p.Tasks[i].Task)
		}
	}
	return tasks
}
