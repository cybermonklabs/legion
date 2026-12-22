package plan

import "slices"

// Merging returns the sorted IDs of tasks whose work merges by itself: tasks whose block says
// merges, and top-level tasks (PartOf == "") that no task needs regardless of what their block says.
func Merging(tasks []Task) []string {
	return MergingIn(tasks, false)
}

// MergingIn omits implicit merges when the bound child's work merges through its parent.
func MergingIn(tasks []Task, partsOnly bool) []string {
	var needed map[string]bool
	if !partsOnly {
		needed = neededIDs(tasks)
	}
	var merging []string
	for _, task := range tasks {
		if mergesByItself(task, needed, partsOnly) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}

func mergesByItself(task Task, needed map[string]bool, partsOnly bool) bool {
	return task.Merges || !partsOnly && !needed[task.ID]
}
