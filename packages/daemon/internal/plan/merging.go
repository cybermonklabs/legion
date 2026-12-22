package plan

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core/taskwork"
)

// Merging returns tasks that both select a merge and have work for it.
func Merging(tasks []Task, implements func(Task) bool) []string {
	return MergingWithWork(tasks, false, implements)
}

// MergingWithWork excludes implicit merges when the workflow contributes parts to its parent.
func MergingWithWork(tasks []Task, partsOnly bool, implements func(Task) bool) []string {
	needed := neededIDs(tasks)
	work := taskWorkGraph(tasks, func(t *Task) bool { return implements(*t) })
	var merging []string
	for i := range tasks {
		task := &tasks[i]
		if TaskMerges(*task, partsOnly || needed[task.ID], true) && work.HasWork(task) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}

// taskWorkGraph adds work from a live binding or declared parts to the selected implementation facts.
func taskWorkGraph(tasks []Task, implements func(*Task) bool) taskwork.Graph[Task] {
	var parents map[string]bool
	for _, task := range tasks {
		if task.PartOf != "" {
			if parents == nil {
				parents = make(map[string]bool)
			}
			parents[task.PartOf] = true
		}
	}
	return taskwork.New(tasks, func(t *Task) string { return t.ID }, func(t *Task) ([]string, bool) {
		return t.Needs, t.IssueRef != "" || t.SubOwnerRole() != "" && parents[t.ID] || implements(t)
	})
}

// TaskMerges requires work and permission to merge: explicit opt-out wins, and only
// an unneeded top-level task can merge by default. In a parts-only plan, pass needed=true.
func TaskMerges(task Task, needed, hasWork bool) bool {
	return hasWork && !task.SkipsMerge && (task.Merges || task.PartOf == "" && !needed)
}
