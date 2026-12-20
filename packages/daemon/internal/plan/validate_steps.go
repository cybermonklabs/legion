package plan

// validate_steps.go holds the rules a plan's steps are checked by: Supported's causes in the steps of
// a task (stepReasons, entered through taskReasons, with the roles that read the implementer's pull
// request, readsPullRequest).

import (
	"fmt"
	"slices"
)

// readsPullRequest is each role whose step reads the pull request of its task: the tester and the
// reviewer judge its head, and the owner's acceptance reads the evidence of it. In a task with an
// implementer, that is the pull request the implementer's step opens, and the implementer's move on
// waits for it (the workflow's guard hasOpenOrMergedPR), so such a step before the implementer's
// has no pull request to read, and this release refuses it. A task that needs other tasks and has
// no step of the type implementation gets its pull request from Legion (the daemon's
// openTaskPullRequest), and its steps read that one: their work attests the work of the tasks it
// needs. A task that needs no task and has no implementer attests nothing, and this release
// refuses it (noImplementer), as it refuses a task with no implementer whose step of a role of the
// deployment has the type implementation, for which Legion opens no pull request. A role of
// the deployment reports pass or fail and reads no pull request, so it needs no implementer before
// it. The role decides, never the step's type.
var readsPullRequest = map[string]bool{"tester": true, "reviewer": true, "acceptance": true}

// stepReasons adds Supported's causes in the steps of t to found, in this order: each step that
// names the key owner on a role but acceptance, or acceptance with a key but owner or with none, in
// step order; each role named at two steps, at its first two; no implementer in a task that needs
// no task or that has a step of the type implementation, named by its first such step; each
// step of a role that reads a pull request before the task's implementer step, in step order, named
// by its word as the plan writes it; each step after the implementer's whose role defs
// (RolesOf) gives the type implementation, in step order; and each join that holds a step of the
// type implementation, the implementer among them, named by its word as the plan writes it and by
// that step. Steps of any other roles may run together (Step.Together), the owner's acceptance
// among them, and the workflow core runs them as one group on the head the step before them passed
// at; a step of the type implementation makes the head the others read, so it runs alone. A task with no implementer that needs
// other tasks and has no implementation-type step has none of the implementer causes: its steps
// read the pull request Legion opens for it (readsPullRequest). The owner does the accepting
// step, so a key on it but owner would name another agent.
func stepReasons(t Task, defs map[string]RoleDef, found *reasons) {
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
		// The first step of the type implementation, 0 for none: a task that needs other tasks
		// may lack the implementer only where it has none, as record.StoredPlan.Implements and
		// record.OwnersRetro read it, so Legion opens its pull request and its owner does its retro.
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
			// No step is before or after an implementer the task lacks: the refusal above names
			// the task where it has no work to read, and its steps read the pull request Legion
			// opens for it otherwise (readsPullRequest).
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
		at := slices.IndexFunc(j.steps, func(step Step) bool { return defs[step.Role].Type == TypeImplementation })
		if at < 0 {
			continue
		}
		found.add(joinImplementation, t.ID, func() string {
			return fmt.Sprintf("task %s runs the steps %s together, at steps %d to %d, and step %d names %s, a step of the type implementation: the steps of a join read one head, which a step of that type makes, so it runs alone.",
				t.ID, quoted(j.word()), j.at, j.last(), j.at+at, quoted(j.steps[at].Role))
		})
	}
}
