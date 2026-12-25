package plan

import "slices"

var mergeBuiltinRoles = BuiltinRoles()

func Merging(tasks []Task) []string {
	return merging(tasks, mergeBuiltinRoles)
}

func (p Plan) Merging() []string {
	return merging(p.Tasks, RolesOf(p, Deployment{Roles: mergeBuiltinRoles}))
}

func merging(tasks []Task, roles map[string]RoleDef) []string {
	typeOf := func(step Step) Type { return roles[step.Role].Type }
	checks := make(map[string]bool, len(tasks))
	needed := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		if CheckOnly(task.Steps, typeOf) {
			checks[task.ID] = true
			continue
		}
		for _, id := range task.Needs {
			needed[id] = true
		}
	}
	var merging []string
	for _, task := range tasks {
		if TaskMerges(task, needed[task.ID], checks[task.ID]) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}

func TaskMerges(task Task, neededByProducer, checkOnly bool) bool {
	return !task.DoesNotMerge && (task.Merges || task.PartOf == "" && !neededByProducer && !checkOnly)
}

func CheckOnly[S any](steps []S, typeOf func(S) Type) bool {
	return len(steps) != 0 && !slices.ContainsFunc(steps, func(step S) bool {
		typ := typeOf(step)
		return typ != TypeTesting && typ != TypeReview
	})
}
