package plan

import (
	"fmt"
	"maps"
	"slices"
)

func joinKeyReasons(t Task, found *reasons) {
	for _, j := range joins(t.Steps) {
		named := map[string]int{}
		var duplicateKeys []string
		for _, step := range j.steps {
			if step.Key == "" {
				continue
			}
			if named[step.Key]++; named[step.Key] == 2 {
				duplicateKeys = append(duplicateKeys, step.Key)
			}
		}
		for _, key := range duplicateKeys {
			found.add(joinKey, t.ID, func() string {
				return fmt.Sprintf("task %s runs the steps %s together, and %d of them name the key %s: the steps of one key are one agent, which does one step at a time.",
					t.ID, quoted(j.word()), named[key], quoted(key))
			})
		}
	}
}

var readsPullRequest = map[string]bool{"tester": true, "reviewer": true, "acceptance": true}

func MissingPreparation[S any](task string, steps []S, merges bool, needs int, stepOf func(S) Step) Refusal {
	for i, item := range steps {
		step := stepOf(item)
		if step.Role == "implementer" {
			return Refusal{}
		}
		if readsPullRequest[step.Role] {
			return Refusal{Task: task, Reason: fmt.Sprintf("task %s needs an implementer before step %d, %s, to prepare its branch and open its pull request.", task, i+1, quoted(step.String())) + notYet}
		}
	}
	if len(steps) != 0 {
		switch {
		case merges:
			return Refusal{Task: task, Reason: fmt.Sprintf("task %s needs an implementer to open the pull request that merges the issue's work.", task) + notYet}
		case needs > 1:
			return Refusal{Task: task, Reason: fmt.Sprintf("task %s needs an implementer to join its input commits before they are checked.", task) + notYet}
		}
	}
	return Refusal{}
}

func PreparationAt[S any](steps []S, stepOf func(S) Step) int {
	at := slices.IndexFunc(steps, func(item S) bool { return readsPullRequest[stepOf(item).Role] })
	for at > 0 && stepOf(steps[at]).Together {
		at--
	}
	return max(at, 0) + 1
}

// PreparationRefusals checks all tasks when changed is nil. A later version checks the tasks
// named by changed (sorted by id) and a task that takes the issue's merge from previousMerge.
func PreparationRefusals(p Plan, changed []string, previousMerge string) []Refusal {
	var found reasons
	merging := Merging(p.Tasks)
	for _, task := range p.Tasks {
		merges := len(merging) == 1 && merging[0] == task.ID
		if changed != nil && (!merges || task.ID == previousMerge) {
			if _, ok := slices.BinarySearch(changed, task.ID); !ok {
				continue
			}
		}
		requirePreparation(task, merges, &found)
	}
	return found.refusals()
}

func requirePreparation(t Task, merges bool, found *reasons) {
	if refusal := MissingPreparation(t.ID, t.Steps, merges, len(t.Needs), func(s Step) Step { return s }); refusal.Reason != "" {
		found.add(readsBeforeImplementer, t.ID, func() string { return refusal.Reason })
	}
}

func stepReasons(t Task, defs map[string]RoleDef, merges, recorded bool, found *reasons) {
	firstAt := map[string]int{}
	var roles []string
	secondAt := map[string]int{}
	implementerAt := 0
	for i, step := range t.Steps {
		at := i + 1
		switch {
		case step.Role == "acceptance" && step.Key == "":
			found.yet(acceptanceNoKey, t.ID, func() string {
				return fmt.Sprintf("step %d of task %s names acceptance with no key, which asks for a fresh agent of the role acceptance.", at, t.ID)
			})
		case step.Key != "" && (step.Key == "owner") != (step.Role == "acceptance"):
			found.yet(stepKey, t.ID, func() string { return fmt.Sprintf("step %d of task %s names the key %s.", at, t.ID, quoted(step.Key)) })
		}
		if _, seen := firstAt[step.Role]; !seen {
			firstAt[step.Role] = at
			roles = append(roles, step.Role)
		} else if _, seen := secondAt[step.Role]; !seen {
			secondAt[step.Role] = at
		}
		if implementerAt == 0 && step.Role == "implementer" {
			implementerAt = at
		}
	}
	for _, role := range roles {
		if second, ok := secondAt[role]; ok {
			found.yet(roleTwice, t.ID, func() string {
				return fmt.Sprintf("task %s names the role %s at steps %d and %d.", t.ID, quoted(role), firstAt[role], second)
			})
		}
	}
	if implementerAt == 0 {
		implementsAt := slices.IndexFunc(t.Steps, func(step Step) bool { return defs[step.Role].Type == TypeImplementation }) + 1
		switch {
		case len(t.Needs) == 0:
			found.yet(noImplementer, t.ID, func() string {
				return fmt.Sprintf("task %s has no step implementer and needs no task, so its steps have no work to read.", t.ID)
			})
		case implementsAt > 0:
			found.yet(noImplementer, t.ID, func() string {
				return fmt.Sprintf("task %s has no step implementer and names %s at step %d, a step of the type implementation: a task with no step implementer has no step of that type in this release.",
					t.ID, quoted(t.Steps[implementsAt-1].Role), implementsAt)
			})
		case !recorded:
			requirePreparation(t, merges, found)
		}
	}
	for i, step := range t.Steps {
		at := i + 1
		switch {
		case implementerAt == 0:
		case at < implementerAt:
			if readsPullRequest[step.Role] {
				found.yet(readsBeforeImplementer, t.ID, func() string {
					word := quoted(step.String())
					return fmt.Sprintf("step %d of task %s names %s, and no step before it names the role implementer, whose pull request %s reads; a role of the issue's plan that reports pass or fail needs none.",
						at, t.ID, word, word)
				})
			}
		case at > implementerAt && step.Role != "implementer" && defs[step.Role].Type == TypeImplementation:
			found.yet(implementationAfter, t.ID, func() string {
				return fmt.Sprintf("task %s names %s at step %d, a step of the type implementation after the step implementer at step %d, and Legion's retro is done by the implementer in this release.",
					t.ID, quoted(step.Role), at, implementerAt)
			})
		}
	}
	for _, j := range joins(t.Steps) {
		found.yet(joinOff, t.ID, func() string {
			return fmt.Sprintf("task %s runs the steps %s together, at steps %d to %d.",
				t.ID, quoted(j.word()), j.at, j.last())
		})
		if slices.ContainsFunc(j.steps, func(step Step) bool { return !runsTogether[step.Role] }) {
			found.yet(joinRole, t.ID, func() string {
				return fmt.Sprintf("task %s runs the steps %s together, at steps %d to %d, and this release runs together the steps of the tester and the reviewer alone.",
					t.ID, quoted(j.word()), j.at, j.last())
			})
		}
	}
}

var runsTogether = map[string]bool{"tester": true, "reviewer": true}

func RolesThatRunTogether() []string {
	return slices.Sorted(maps.Keys(runsTogether))
}
