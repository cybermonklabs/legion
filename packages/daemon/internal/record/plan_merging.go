package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// TaskMerges reports whether this task's own work is meant to merge.
func (p StoredPlan) TaskMerges(task PlanTask) bool {
	needed := p.PartsOnly
	if !needed && !task.Merges && task.PartOf == "" {
		for i := range p.Tasks {
			if slices.Contains(p.Tasks[i].Needs, task.Task) {
				needed = true
				break
			}
		}
	}
	if !plan.TaskMerges(task.Block(), needed, true) {
		return false
	}
	work := p.workGraph()
	return work.HasWork(&task)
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
	return plan.MergingWithWork(mergeShape(p.Tasks), p.PartsOnly, func(task plan.Task) bool { return p.ownsWork(task.ID) })
}

// WorksLinks says whether task of p works the pull requests its issue links that no task holds:
// the one task of a run with no plan rows (p nil), and the one task of p that merges by itself. Of a
// plan of several tasks that merge, no task works them by this rule, so no round of one task waits
// on a link that may be another's. Such a link holds the issue's close only when a run of the plan
// names it (R30, workflow's setHolds).
func (p *StoredPlan) WorksLinks(task string) bool {
	if p == nil {
		return true
	}
	merging := p.MergingTasks()
	return len(merging) == 1 && merging[0] == task
}
