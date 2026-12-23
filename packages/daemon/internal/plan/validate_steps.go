package plan

// validate_steps.go holds the rules a plan's steps are checked by: Validate's check of the keys of
// one join (joinKeyReasons), the attestation of each implementation task (unattestedTasks, read by
// Unattested and UnattestedSince), Supported's causes in the steps of a task (stepReasons, entered
// through taskReasons, with the roles that read the implementer's pull request, readsPullRequest),
// and the roles whose steps this release runs together (runsTogether, RolesThatRunTogether).

import (
	"fmt"
	"maps"
	"slices"
)

// joinKeyReasons adds to found each key that two or more steps of one join of t name, the joins in
// step order and the keys of each in the order of the step that names one a second time: the steps
// of one key are one agent (AgentOf), and an agent does one step at a time, so no release runs
// such steps together. A key that one step of the join names, and a step outside it names too,
// is no cause here: the two steps run one after the other.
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

// unattestedTask is a task of a plan whose work no step attests: at is its index in the plan's
// tasks, and last the index of its last step of the type implementation.
type unattestedTask struct{ at, last int }

// add adds to found the reason of u, a task of p, which names the task, its last step of the type
// implementation and how to attest its work.
func (u unattestedTask) add(p Plan, found *reasons) {
	task := p.Tasks[u.at]
	found.add(unattested, task.ID, func() string {
		return fmt.Sprintf("task %s has no step that attests its work: add a tester or reviewer step after its last step of the type implementation, "+
			"%s at step %d, or a task that needs %s with a tester or reviewer step and no step of the type implementation.",
			task.ID, quoted(task.Steps[u.last].Role), u.last+1, task.ID)
	})
}

// unattestedTasks is each task of p with a step of the type implementation whose work no step
// attests, in task order. Each step has the type kept gives it, for a task whose stored steps the
// workflow keeps, and else the type roles give its role (StepTypes). The engine reads which work a
// step attests (record.StoredPlan.AttestedInputs and ImplementationInputs), and so does this check:
// a step that attests (StepAttests) attests its own task's work where it comes after the task's
// last step of the type implementation, and the steps of a task with no step of that type attest
// each implementation task its needs reach through tasks with none. So a task that implements
// attests its own work alone, and its tester attests no task it needs. A role nobody defines has no
// type and attests nothing. A task that names no steps runs the project's default steps, which hold
// the implementer, so it implements and is no subject here: those steps are the deployment's,
// judged where the configuration loader reads them, which warns at boot of default steps that
// attest nothing (config's checkDefaultSteps). A task of a sub-owner runs no step of its own. One
// search from every attesting task with no implementation step at once reads each task and each
// need at most once, so a chain of such tasks costs its length, not its length squared.
func unattestedTasks(p Plan, roles map[string]RoleDef, kept StepTypes) []unattestedTask {
	typeOf := func(task Task, n int) Type {
		if types := kept[task.ID]; len(types) == len(task.Steps) {
			return types[n]
		}
		return roles[task.Steps[n].Role].Type
	}
	attestsFrom := func(task Task, from int) bool { // whether a step of task at from or after attests
		for n := from; n < len(task.Steps); n++ {
			if StepAttests(task.Steps[n], typeOf(task, n)) {
				return true
			}
		}
		return false
	}
	at := make(map[string]int, len(p.Tasks))
	lastAt := make([]int, len(p.Tasks)) // each task's last step of the type implementation, -1 for none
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
	reached := make([]bool, len(p.Tasks)) // each task the search read: an implementing task read is attested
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
// CompareTasks does not list it (the same steps word for word, the same text, needs and merges, and
// the same block of each role its steps name), and no step attests its work in inForce either.
// Every other is refused: a task the version adds, a task it changes in any of those, and a task
// whose work a step attested in inForce, by its own step or by a task that needs it, which the
// version takes off or keeps at a type that attests nothing. Each list is bounded as reasons bounds
// a kind.
func UnattestedSince(given, inForce Plan, d Deployment, held, kept StepTypes) (refused, warned []Refusal) {
	_, compared := CompareTasks(inForce, given, nil)
	changed := compared.Changed    // sorted
	unchanged := map[string]bool{} // each task inForce leaves unattested and given does not change, by id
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

// readsPullRequest names the built-in roles that read the pull request their task's
// implementer opens.
var readsPullRequest = map[string]bool{"tester": true, "reviewer": true, "acceptance": true}

// MissingPreparation checks a task's explicit steps. A reader needs an earlier implementer.
// Even without such a step, merging and joining multiple inputs need branch preparation.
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

// stepReasons checks acceptance keys, repeated roles, the implementer's presence and order,
// and public joins. For registration, the workflow checks preparation on the tasks it writes.
func stepReasons(t Task, defs map[string]RoleDef, merges, recorded bool, found *reasons) {
	firstAt := map[string]int{}
	var roles []string // each role once, in the order of its first step
	secondAt := map[string]int{}
	implementerAt := 0 // the place of the first step of the implementer, 0 before it
	for i, step := range t.Steps {
		at := i + 1
		switch {
		case step.Role == "acceptance" && step.Key == "":
			found.yet(acceptanceNoKey, t.ID, func() string {
				return fmt.Sprintf("step %d of task %s names acceptance with no key, which asks for a fresh agent of the role acceptance.", at, t.ID)
			})
		// The key owner and the role acceptance go together: either one without the other is refused.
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
		// A custom implementation step cannot replace the built-in implementer.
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
			// This case was checked above.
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

// runsTogether is each role whose stored steps this release runs together with another step (Step.Together):
// the tester and the reviewer, which each read the head of the implementer's pull request and
// report on it, so the two read one head and the task returns once for both. A join of the
// implementer, the planner or acceptance, or of a role the issue's plan defines,
// whatever its type, waits for a later release that says what such steps read and what their
// return is.
var runsTogether = map[string]bool{"tester": true, "reviewer": true}

// RolesThatRunTogether is each role runsTogether holds, sorted: the roles whose steps this release
// runs together with another step, so the starts of a join are exactly the starts of two of them
// at one phase of one task, which the write of a start leaves side by side (record's
// EnqueueStart). The answer is a fresh slice, so a caller that changes it leaves the next caller's
// answer whole.
func RolesThatRunTogether() []string {
	return slices.Sorted(maps.Keys(runsTogether))
}
