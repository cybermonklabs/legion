package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core/taskwork"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// TaskMerges reports whether this task's own work is meant to merge.
func (p StoredPlan) TaskMerges(task PlanTask) bool {
	work := p.TaskWork()
	return work.taskMerges(&task)
}

// PlanWork shares work and merge classification across reads of one unchanged plan.
type PlanWork struct {
	plan    *StoredPlan
	graph   taskwork.Graph[PlanTask]
	needed  map[string]struct{}
	scanned bool
}

// TaskWork creates a reader that lives only as long as this plan snapshot.
func (p *StoredPlan) TaskWork() PlanWork {
	return PlanWork{plan: p, graph: p.workGraph()}
}

// NoWork reports whether the plan holds the task and neither it nor its needs have work.
func (w *PlanWork) NoWork(id string) bool {
	task := w.plan.taskRow(id)
	return task != nil && !w.graph.HasWork(task)
}

// MergesTask reports whether the plan selects this task to merge by itself.
func (w *PlanWork) MergesTask(id string) bool {
	task := w.plan.taskRow(id)
	return task != nil && w.taskMerges(task)
}

func (w *PlanWork) taskMerges(task *PlanTask) bool {
	return w.graph.HasWork(task) && plan.TaskMerges(task.Block(), !task.Merges && w.isNeeded(task.Task), true)
}

func (w *PlanWork) isNeeded(id string) bool {
	// A single lookup does not need an index of every need.
	if !w.scanned {
		w.scanned = true
		for i := range w.plan.Tasks {
			if slices.Contains(w.plan.Tasks[i].Needs, id) {
				return true
			}
		}
		return false
	}
	if w.needed == nil {
		w.needed = make(map[string]struct{})
		for i := range w.plan.Tasks {
			for _, need := range w.plan.Tasks[i].Needs {
				w.needed[need] = struct{}{}
			}
		}
	}
	_, ok := w.needed[id]
	return ok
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
	work := p.TaskWork()
	return work.MergesTask(id)
}

// MergingTasks is each task of p that merges by itself (TaskMerges), in id order: none where p is
// nil.
func (p *StoredPlan) MergingTasks() []string {
	if p == nil {
		return nil
	}
	return mergingOf(p.Tasks, p.OwnWork)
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

// mergingOf is each of tasks, one plan's, that merges by itself (plan.Merging), in id order, where
// implements says whether the task of an id does work of the type implementation (stepsImplement).
func mergingOf(tasks []PlanTask, implements func(string) bool) []string {
	shape := make([]plan.Task, len(tasks))
	for i := range tasks {
		shape[i] = tasks[i].Block()
	}
	return plan.Merging(shape, func(task plan.Task) bool { return implements(task.ID) })
}
