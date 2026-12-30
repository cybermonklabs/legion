package plan

import "slices"

func Merging(tasks []Task) []string {
	needed := neededIDs(tasks)
	var merging []string
	for _, task := range tasks {
		if TaskMerges(task, needed[task.ID]) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}

func TaskMerges(task Task, needed bool) bool {
	return !task.DoesNotMerge && (task.Merges || task.PartOf == "" && !needed)
}
