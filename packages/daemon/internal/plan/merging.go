package plan

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core/taskwork"
)

// Merging returns the sorted IDs of tasks whose work merges by itself. The caller resolves
// implementation types from the steps that will run, which may be the project's defaults.
func Merging(tasks []Task, implements func(Task) bool) []string {
	needed := neededIDs(tasks)
	work := taskwork.New(tasks, func(t *Task) string { return t.ID }, func(t *Task) ([]string, bool) {
		return t.Needs, implements(*t)
	})
	var merging []string
	for i := range tasks {
		task := &tasks[i]
		if TaskMerges(*task, needed[task.ID], work.HasWork(task)) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}

// TaskMerges classifies one task from its work, including the work it needs.
func TaskMerges(task Task, needed, hasWork bool) bool {
	return hasWork && !task.SkipsMerge && (task.Merges || task.PartOf == "" && !needed)
}
