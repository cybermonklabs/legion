package plan

import "slices"

// Merging returns the sorted IDs of tasks whose work merges by itself. The caller resolves
// implementation types from the steps that will run, which may be the project's defaults.
func Merging(tasks []Task, implements func(Task) bool) []string {
	needed := neededIDs(tasks)
	var merging []string
	for _, task := range tasks {
		if TaskMerges(task, needed[task.ID], len(task.Needs) == 0 && implements(task)) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}

// MergingOf is Merging of p's tasks, each typed by the steps it will run under d (RolesOf): the
// tasks of a version that merge by themselves, as intake reads them.
func MergingOf(p Plan, d Deployment) []string {
	roles := RolesOf(p, d)
	return Merging(p.Tasks, func(task Task) bool { return taskImplements(task, roles) })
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
