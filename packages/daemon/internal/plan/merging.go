package plan

import "slices"

// Merging returns tasks that both select a merge and have work for it.
func Merging(tasks []Task, implements func(Task) bool) []string {
	return mergingWithWork(tasks, false, implements)
}

func mergingWithWork(tasks []Task, partsOnly bool, implements func(Task) bool) []string {
	needed := neededIDs(tasks)
	parents := parentsWithParts(tasks)
	var merging []string
	for _, task := range tasks {
		if partsOnly && !task.Merges {
			continue
		}
		subWork := task.IssueRef != "" || parents[task.ID] && task.SubOwnerRole() != ""
		if TaskMerges(task, needed[task.ID], subWork || len(task.Needs) == 0 && implements(task)) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}

func parentsWithParts(tasks []Task) map[string]bool {
	parents := map[string]bool{}
	for _, task := range tasks {
		if task.PartOf != "" {
			parents[task.PartOf] = true
		}
	}
	return parents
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
	return task.Merges || !partsOnly && task.PartOf == "" && !needed[task.ID]
}

// TaskMerges classifies one task from its own work and whether another task needs it.
func TaskMerges(task Task, needed, implements bool) bool {
	return (implements || len(task.Needs) != 0) && (task.Merges || task.PartOf == "" && !needed)
}

func taskImplements(task Task, roles map[string]RoleDef) bool {
	return slices.ContainsFunc(StepsOf(task, defaultSteps), func(step Step) bool {
		return roles[step.Role].Type == TypeImplementation
	})
}
