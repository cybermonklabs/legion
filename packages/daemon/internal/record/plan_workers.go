package record

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// StepRecipient addresses a message to role's worker. Where the owner does that work, the
// recipient is the issue's own architect, whatever claim the step's phases row names. Otherwise
// the claim is left for that row to name (WorkerClaim). Callers judge owner from the issue's
// current place or the plan step whose worker they need.
func StepRecipient(issue Issue, role claim.Role, owner bool) (claim.Role, claim.Token, error) {
	if owner {
		token, err := OwnerClaim(issue)
		return role, token, err
	}
	return role, "", nil
}

// Worker is who works one place of a task on its plan rows (PlaceWorker): the role of the place,
// the agent that does it, and the place, from 1, of the step that agent was given.
type Worker struct {
	// Role is the role of the place: a step's own role, and at the retro the role of the phase
	// retro (phase.RoleFor).
	Role claim.Role
	// Agent is the agent that does the place (plan.AgentOf): the owner of the task where its Key is
	// owner (Worker.Owner), and none at the retro of a task with no step of the type
	// implementation.
	Agent plan.Agent
	// Step is the place, from 1, of the step whose agent Agent is: the step itself, and at the
	// retro the task's last step of the type implementation; 0 for the retro of a task with no
	// such step.
	Step int
}

// Owner says whether the owner of the task does the place.
func (w Worker) Owner() bool { return w.Agent.Owner() }

// ClaimRole is the role of the claim that works the place: the architect where the owner does it,
// whose claim keeps its role at a step of its own, and Role otherwise.
func (w Worker) ClaimRole() claim.Role {
	if w.Owner() {
		return claim.RoleArchitect
	}
	return w.Role
}

// Name is the name of the agent that does the place (PlanStep.AgentName), of its step on steps,
// the task's rows PlaceWorker read: none where the owner does it, whose claim is no name on the
// issue, and none for the retro of a task with no step of the type implementation.
func (w Worker) Name(steps []PlanStep) claim.Agent {
	if w.Owner() || w.Step < 1 || w.Step > len(steps) {
		return ""
	}
	return steps[w.Step-1].AgentName()
}

// PlaceWorker is who works place of task, whose plan rows are steps, and ok false at the merge, at
// no act and at a step the task does not hold, which no agent of the plan works. At a step it is
// the step's own role and agent. At the retro it is the role of the phase retro, the implementer,
// done by the agent of the task's last step of the type implementation, read from the type each
// row records, so a keyed implementer runs the retro on its own claim and the owner runs the retro
// of a task whose last such step is its own; a task with no such step has its retro done by the
// implementer's own claim, which no step names.
//
// It is the one statement of who works a place of a task: the workflow's walk (Walk.PlaceRole,
// AgentAt, OwnerAt and RoleAt) reads it, and the store states it again in SQL
// (plansql.PlaceRole), which a test holds to this one.
func PlaceWorker(task string, place TaskPlace, steps []PlanStep) (Worker, bool) {
	agentOf := func(position int) plan.Agent {
		step := steps[position-1]
		return plan.AgentOf(task, position, plan.Step{Role: step.Role, Key: step.AgentKey})
	}
	switch place.Kind {
	case PlaceStep:
		if place.Position < 1 || place.Position > len(steps) {
			return Worker{}, false
		}
		return Worker{Role: claim.Role(steps[place.Position-1].Role), Agent: agentOf(place.Position), Step: place.Position}, true
	case PlaceRetro:
		retro := phase.RoleFor(phase.Retro)
		for i := len(steps) - 1; i >= 0; i-- {
			if steps[i].Type == plan.TypeImplementation {
				return Worker{Role: retro, Agent: agentOf(i + 1), Step: i + 1}, true
			}
		}
		return Worker{Role: retro}, true
	}
	return Worker{}, false
}

// OwnersPlaceWords is the owner's place of task, place on steps, as the architect's catch-up names
// it: `step <n> (<role>) of task <task>`, or `the retro of task <task>`.
func OwnersPlaceWords(task string, place TaskPlace, steps []PlanStep) string {
	if worker, ok := PlaceWorker(task, place, steps); ok && place.Kind == PlaceStep {
		return fmt.Sprintf("%s (%s) of task %s", PlaceWords(place), worker.Role, task)
	}
	return fmt.Sprintf("%s of task %s", PlaceWords(place), task)
}

// PlaceWords is place as a sentence names it: step <n>, the retro, the merge, or no step for a
// task at no act.
func PlaceWords(place TaskPlace) string {
	switch place.Kind {
	case PlaceStep:
		return fmt.Sprintf("step %d", place.Position)
	case PlaceRetro:
		return "the retro"
	case PlaceMerge:
		return "the merge"
	}
	return "no step"
}
