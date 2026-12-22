package plan

import (
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/phase"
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

func implementsWithDefaults(task Task, last int) bool {
	return last >= 0 || !task.NamesSteps() && task.SubOwnerRole() == ""
}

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
		implements[i] = implementsWithDefaults(task, lastAt[i])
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
	_, changes := CompareTasks(inForce, given, nil)
	changed := changes.Changed     // sorted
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

func stepReasons(t Task, defs map[string]RoleDef, found *reasons) {
	implementerAt := 0
	firstImplementation, lastImplementation := 0, 0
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
		if implementerAt == 0 && step.Role == "implementer" {
			implementerAt = at
		}
		if defs[step.Role].Type == TypeImplementation {
			if firstImplementation == 0 {
				firstImplementation = at
			}
			lastImplementation = at
		}
	}
	if implementerAt == 0 && firstImplementation > 0 {
		found.yet(noImplementer, t.ID, func() string {
			return fmt.Sprintf("task %s has no step implementer and names %s at step %d, a step of the type implementation: a task with no step implementer has no step of that type in this release.",
				t.ID, quoted(t.Steps[firstImplementation-1].Role), firstImplementation)
		})
	}
	// The reviewer's round is decided by a review of its task's pull request, and a task that
	// implements nothing and needs no task has none, so such a step could never end.
	if reviewAt := slices.IndexFunc(t.Steps, func(step Step) bool { return RunsAs(step.Role) == phase.Reviewing }) + 1; reviewAt > 0 &&
		firstImplementation == 0 && len(t.Needs) == 0 {
		found.add(reviewNoPullRequest, t.ID, func() string {
			return fmt.Sprintf("task %s implements nothing and needs no task, so its reviewer step (step %d) has no pull request to review.", t.ID, reviewAt)
		})
	}
	for i, step := range t.Steps {
		at := i + 1
		// The owner's acceptance may stand before the implementation and more than once: each
		// sign-off completes the acceptance place its task stands at (workflow's signOff), and the
		// last one reads the final head.
		if step.Role == "acceptance" && step.Key == "owner" {
			continue
		}
		typ := defs[step.Role].Type
		if at < lastImplementation && (typ == TypeTesting || typ == TypeReview) {
			found.yet(readsBeforeImplementer, t.ID, func() string {
				return fmt.Sprintf("step %d of task %s names %s before step %d (%s), its last implementation step; a test or review there must run again at the final head.",
					at, t.ID, quoted(step.String()), lastImplementation, quoted(t.Steps[lastImplementation-1].String()))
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
