package plan

// validate_steps.go holds the rules a plan's steps are checked by: Validate's check of the keys of
// one join (joinKeyReasons) and Supported's causes in the steps of a task (stepReasons),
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

func stepReasons(t Task, defs map[string]RoleDef, unread map[string]bool, keepsLine func(Task, map[string]RoleDef) bool, found *reasons) {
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
	if implementerAt == 0 {
		switch {
		case len(t.Needs) == 0:
			found.yet(noImplementer, t.ID, func() string {
				return fmt.Sprintf("task %s has no step implementer and needs no task, so its steps have no work to read.", t.ID)
			})
		case firstImplementation > 0:
			found.yet(noImplementer, t.ID, func() string {
				return fmt.Sprintf("task %s has no step implementer and names %s at step %d, a step of the type implementation: a task with no step implementer has no step of that type in this release.",
					t.ID, quoted(t.Steps[firstImplementation-1].Role), firstImplementation)
			})
		}
	}
	// R24: "Legion runs each step whose pass is stale again, on what changed,
	// at the head that holds the change." A later implementation commit makes
	// an early verdict stale. This release cannot rerun an early reader at the
	// final head, so accepting that order could leave the task ready to merge
	// without a current verdict. A reader after the last implementation can
	// attest the final head on its first run.
	// Refuse only new or changed lines. A version can keep a stored line without rerunning
	// admission's step-order check; an unread role after implementation could supply the later reader.
	if lastImplementation > 1 {
		attests := func(step Step) bool {
			return WaitStep{Step: step, Type: defs[step.Role].Type}.Attests()
		}
		early := slices.IndexFunc(t.Steps[:lastImplementation-1], attests)
		later := func(step Step) bool { return attests(step) || unread[step.Role] }
		if early >= 0 && !slices.ContainsFunc(t.Steps[lastImplementation:], later) && (keepsLine == nil || !keepsLine(t, defs)) {
			for i, step := range t.Steps[early : lastImplementation-1] {
				if !attests(step) {
					continue
				}
				found.yet(readsBeforeImplementer, t.ID, func() string {
					return fmt.Sprintf("step %d of task %s names %s before step %d (%s), its last implementation step; a test or review there must run again at the final head.",
						early+i+1, t.ID, quoted(step.String()), lastImplementation, quoted(t.Steps[lastImplementation-1].String()))
				})
			}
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
