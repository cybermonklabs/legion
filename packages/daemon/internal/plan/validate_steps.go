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

// StepAttests is whether step, whose role has the type typ, attests the work it reads: a step of
// the type testing or review, but acceptance and a step of the key owner (Agent.Owner), since the
// owner's sign-off does not attest the work it signs off. Both readers of a step's attestation
// apply it: the engine to a stored step at the type stored with it (record.AttestingStep), and
// unattestedTasks to a step of a plan at the type the step will run at. They share the predicate,
// not its inputs: a role's type can change after a step of it is stored, and the stored step keeps
// its type, so the check reads the stored type of each step the workflow keeps (StepTypes) and the
// type the roles give a role (RolesOf) only for a step the workflow writes, none for a role nobody
// defines.
func StepAttests(step Step, typ Type) bool {
	return step.Role != "acceptance" && !(Agent{Key: step.Key}).Owner() && (typ == TypeTesting || typ == TypeReview)
}

// StepTypes is the type of each step of a plan's tasks, by task id and then in step order: the type
// stored with each step the workflow stored (record.PlanStep.Type), which the engine judges the
// step's attestation at (record.AttestingStep). A task it holds no types for, or not one for each
// of its steps, takes for each step the type its role has (RolesOf).
type StepTypes map[string][]Type

type unattestedTask struct{ at, last int }

func (u unattestedTask) add(p Plan, found *reasons) {
	task := p.Tasks[u.at]
	found.add(unattested, task.ID, func() string {
		return fmt.Sprintf("task %s has no step that attests its work: add a tester or reviewer step after its last step of the type implementation, "+
			"%s at step %d, or a task that needs %s with a tester or reviewer step and no step of the type implementation.",
			task.ID, quoted(task.Steps[u.last].Role), u.last+1, task.ID)
	})
}

func unattestedTasks(p Plan, roles map[string]RoleDef, kept StepTypes) []unattestedTask {
	typeOf := func(task Task, n int) Type {
		if types := kept[task.ID]; len(types) == len(task.Steps) {
			return types[n]
		}
		return roles[task.Steps[n].Role].Type
	}
	attestsFrom := func(task Task, from int) bool {
		for n := from; n < len(task.Steps); n++ {
			if StepAttests(task.Steps[n], typeOf(task, n)) {
				return true
			}
		}
		return false
	}
	at := make(map[string]int, len(p.Tasks))
	lastAt := make([]int, len(p.Tasks))
	implements := make([]bool, len(p.Tasks))
	for i, task := range p.Tasks {
		at[task.ID] = i
		lastAt[i] = -1
		for n := range task.Steps {
			if typeOf(task, n) == TypeImplementation {
				lastAt[i] = n
			}
		}
		implements[i] = lastAt[i] >= 0 || !task.NamesSteps() && task.Owner == ""
	}
	reached := make([]bool, len(p.Tasks))
	var reading []int
	for i, task := range p.Tasks {
		if !implements[i] && attestsFrom(task, 0) {
			reached[i] = true
			reading = append(reading, i)
		}
	}
	for len(reading) > 0 {
		task := p.Tasks[reading[len(reading)-1]]
		reading = reading[:len(reading)-1]
		for _, need := range task.Needs {
			needed, ok := at[need]
			if !ok || reached[needed] {
				continue
			}
			reached[needed] = true
			if !implements[needed] {
				reading = append(reading, needed)
			}
		}
	}
	var found []unattestedTask
	for i, task := range p.Tasks {
		last := lastAt[i]
		if last < 0 || reached[i] || attestsFrom(task, last+1) {
			continue
		}
		found = append(found, unattestedTask{at: i, last: last})
	}
	return found
}

// UnattestedSince splits the tasks of given whose work no step attests (Unattested) into those the
// workflow refuses and those it takes and warns of, inForce being the plan in force that given, a
// later version, follows (workflow's compareVersion). Each plan is judged at the steps the workflow
// runs: each step of inForce at the type stored with it (held), and each step of given at the type
// stored with it where the version keeps the task's stored steps (kept), and else at the type its
// role has now (RolesOf of given and d). A task is warned of only where it is unchanged:
// ChangedTasks does not list it (the same steps word for word, the same text, needs and merges, and
// the same block of each role its steps name), and no step attests its work in inForce either.
// Every other is refused: a task the version adds, a task it changes in any of those, and a task
// whose work a step attested in inForce, by its own step or by a task that needs it, which the
// version takes off or keeps at a type that attests nothing. Each list is bounded as reasons bounds
// a kind.
func UnattestedSince(given, inForce Plan, d Deployment, held, kept StepTypes) (refused, warned []Refusal) {
	changed := ChangedTasks(inForce, given)
	unchanged := map[string]bool{}
	for _, task := range unattestedTasks(inForce, RolesOf(inForce, d), held) {
		id := inForce.Tasks[task.at].ID
		if _, found := slices.BinarySearch(changed, id); !found {
			unchanged[id] = true
		}
	}
	var refusing, warning reasons
	for _, task := range unattestedTasks(given, RolesOf(given, d), kept) {
		if unchanged[given.Tasks[task.at].ID] {
			task.add(given, &warning)
		} else {
			task.add(given, &refusing)
		}
	}
	return refusing.refusals(), warning.refusals()
}

var readsPullRequest = map[string]bool{"tester": true, "reviewer": true, "acceptance": true}

func stepReasons(t Task, defs map[string]RoleDef, found *reasons) {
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
					return fmt.Sprintf("step %d of task %s names %s, and no step before it names the role implementer, whose pull request %s reads; a role of this deployment that reports pass or fail needs none.",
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

// RolesThatRunTogether is each role runsTogether holds, sorted: the roles whose steps this release
// runs together with another step, so the starts of a join are exactly the starts of two of them
// at one phase of one task, which the write of a start leaves side by side (record's
// EnqueueStart). The answer is a fresh slice, so a caller that changes it leaves the next caller's
// answer whole.
func RolesThatRunTogether() []string {
	return slices.Sorted(maps.Keys(runsTogether))
}
