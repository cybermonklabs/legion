package plan

import "slices"

// Merging returns the sorted IDs of tasks whose work merges by itself: tasks whose block says
// merges, and top-level tasks (PartOf == "") that no task needs regardless of what their block says.
func Merging(tasks []Task) []string {
	needed := map[string]bool{}
	for _, task := range tasks {
		for _, id := range task.Needs {
			needed[id] = true
		}
	}
	var merging []string
	for _, task := range tasks {
		if task.Merges || (task.PartOf == "" && !needed[task.ID]) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}
