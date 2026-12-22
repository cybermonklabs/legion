package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// TaskMerges reports whether this task's own work is meant to merge.
func (p StoredPlan) TaskMerges(task PlanTask) bool {
	if p.PartsOnly && !task.Merges {
		return false
	}
	needed, hasPart := false, false
	for _, other := range p.Tasks {
		needed = needed || !task.Merges && slices.Contains(other.Needs, task.Task)
		hasPart = hasPart || other.PartOf == task.Task
	}
	_, bound := p.SubWorkflowInputs[task.Task]
	return plan.TaskMerges(task.Block(), needed, bound || hasPart && task.Owner != "" || len(task.Needs) == 0 && stepsImplement(p.Steps[task.Task]))
}

// stepsImplement says whether a task on steps, its stored steps, does work of the type
// implementation: a step of that type, or no stored step at all, since such a task runs the
// project's default steps, which hold one.
func stepsImplement(steps []PlanStep) bool {
	return len(steps) == 0 || implements(steps)
}

// MergesTask says whether the task of p whose id is id merges by itself (TaskMerges): its line ends
// with its own retro and merge (Line), and its own pull request is a merge of the issue. It is false
// where p is nil, a run with no plan rows, whose one task the reader names "", or holds no task id.
func (p *StoredPlan) MergesTask(id string) bool {
	if p == nil {
		return false
	}
	task, ok := p.TaskOf(id)
	return ok && p.TaskMerges(task)
}

// MergingTasks is each task of p that merges by itself (TaskMerges), in id order: none where p is
// nil.
func (p *StoredPlan) MergingTasks() []string {
	if p == nil {
		return nil
	}
	return mergingOf(p.Tasks, p.PartsOnly, func(id string) bool {
		_, bound := p.SubWorkflowInputs[id]
		return bound || stepsImplement(p.Steps[id])
	})
}

// WorksLinks says whether task of p works the pull requests its issue links that no task holds:
// the one task of a run with no plan rows (p nil), and the one task of p that merges by itself. Of a
// plan of several tasks that merge, no task works them by this rule, so no round of one task waits
// on a link that may be another's; each such link still holds the issue's close (workflow's
// setHolds).
func (p *StoredPlan) WorksLinks(task string) bool {
	if p == nil {
		return true
	}
	merging := p.MergingTasks()
	return len(merging) == 1 && merging[0] == task
}

func mergingOf(tasks []PlanTask, partsOnly bool, implements func(string) bool) []string {
	shape := make([]plan.Task, len(tasks))
	for i := range tasks {
		shape[i] = tasks[i].Block()
	}
	return plan.MergingWithWork(shape, partsOnly, func(task plan.Task) bool { return implements(task.ID) })
}
