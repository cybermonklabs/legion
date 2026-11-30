package plan

import "slices"

// Merging returns the sorted IDs of tasks whose work merges by itself: tasks whose block says
// merges, and top-level tasks (PartOf == "") that no task needs regardless of what their block says.
func Merging(tasks []Task) []string {
	needed := firstNeeders(tasks)
	var merging []string
	for _, task := range tasks {
		if _, isNeeded := needed[task.ID]; task.Merges || (task.PartOf == "" && !isNeeded) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}
