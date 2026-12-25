package plan

import "slices"

func Merging(tasks []Task) []string {
	needed := neededIDs(tasks)
	var merging []string
	for _, task := range tasks {
		if !task.MergeVeto && (task.Merges || (task.PartOf == "" && !needed[task.ID])) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}
