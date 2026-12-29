package plan

import "slices"

func Merging(tasks []Task, produces func(Task) bool) []string {
	var merging []string
	for _, task := range tasks {
		if TaskMerges(task, produces(task), neededByProducer(tasks, task.ID, produces)) {
			merging = append(merging, task.ID)
		}
	}
	slices.Sort(merging)
	return merging
}

func TaskMerges(task Task, produces, needed bool) bool {
	return !task.DoesNotMerge && (task.Merges || task.PartOf == "" && produces && !needed)
}

func neededByProducer(tasks []Task, id string, produces func(Task) bool) bool {
	return slices.ContainsFunc(tasks, func(other Task) bool {
		return other.ID != id && produces(other) && slices.Contains(other.Needs, id)
	})
}

// ProducesWorkIn reports, for each task of a plan under a deployment, whether the task
// has work of its own to merge: a step of an implementation role, or no step at all,
// which takes the default line.
func ProducesWorkIn(p Plan, d Deployment) func(Task) bool {
	roles := RolesOf(p, d)
	return func(task Task) bool {
		return !task.NamesSteps() || slices.ContainsFunc(task.Steps, func(s Step) bool {
			return roles[s.Role].Type == TypeImplementation
		})
	}
}
