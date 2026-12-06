package record

import "github.com/sjawhar/legion/daemon/internal/claim"

// ClaimWork is what a reader holds of the work of one role's claim on an issue, from which
// ClaimTaskOf names the plan task whose step that claim works. Each reader fills what it holds and
// leaves the rest zero, which names nothing:
//
//   - Role is the claim's role, and Token its token: "" where the reader holds none, as a fact that
//     carries its role alone (intake.ClaimFailed, intake.RestartPhase) does.
//   - Task is the plan task the claim's work names: the plan task of its pending task
//     (supervise.Delivery.PlanTask), else of the start its launch was raised for
//     (supervise.Claim.Start.PlanTask), as intake.ClaimWorkOf reads them; the plan task a fact names
//     (intake.HandoffComplete.Task, BackwardMove.Task, RestartPhase.Task, ClaimFailed.Task); or the
//     plan task a start names (SuperviseRequest.PlanTask). "" where none names one.
//   - Entry is the phases entry the claim's work is of: the entry the claim was last given
//     (supervise.Claim.GivenEntry), the entry of the turn a fact is of (intake.HandoffComplete.Entry,
//     BackwardMove.PhaseEntry, ClaimFailed.Entry), or the entry a start raised
//     (SuperviseRequest.Entry). 0 where none.
type ClaimWork struct {
	Role  claim.Role
	Token claim.Token
	Task  string
	Entry int64
}

// ClaimTaskOf is the task of stored, the plan of issue's run, whose step the claim work is of
// works, and false where nothing names a task of stored. It is the one reading of which task's
// step a role's claim, its agent or a fact of that claim is about. One claim serves each role of an
// issue (claim.NewToken), and NameAgents gives the role's own name to the first agent of a role and
// no name to the next, so two tasks' steps of one role run on the role's one claim and share one
// agent name: neither the role, nor the agent's name, nor the claim's token names the step. So it
// reads these sources in this order, and the first that applies decides:
//
//  1. the plan task the work names (ClaimWork.Task);
//  2. the task of the step whose phases row of role, among rows (the issue's rows), stands on the
//     entry the work is of (ClaimWork.Entry, PhaseRow.StepTask): each start of a role raises its
//     entry one above every row of that role (workflow's enter), so one entry names one row of the
//     role, the row of the step that start was of; an entry no row of the role stands on (that
//     step's row raised again since) names none, and the next source reads;
//  3. for a claim whose token is not the role's own (claim.NewToken), the task of the running step
//     of the agent the token names (stepOfAgent): the claim of an agent of a key, which no release
//     writes yet (NameAgents: this release takes no key but the owner's). The role's own token ends
//     in the role's own name, which the first agent of the role carries whatever step the claim
//     works, so it names no step here;
//  4. for any other claim, the role's one held task, not stopped, whose held step is role's
//     (HeldTasks): the one step of the role a hold left for the claim to come back to. Two such
//     tasks, or none, name nothing.
//
// A source that names a task stored does not hold, or a row that names no step (one raised before
// the plan, or one a new generation cleared, Store.ClearGeneration), names work of no task of
// stored, and the answer is false: a later source would name another task's step for it. So is an
// agent of a key that runs no step. A nil stored, a run with no plan rows, names no task.
//
// Each caller says by name what false means for it: a plan of one task reads its one task
// (StoredPlan.OneTask), a run with no plan rows its own reading, and otherwise the work is of no
// task, which the caller refuses, logs or reads on its own fallback, as its doc says.
func ClaimTaskOf(issue Issue, stored *StoredPlan, rows []PhaseRow, work ClaimWork) (TaskID, bool) {
	if stored == nil {
		return TaskID{}, false
	}
	if work.Task != "" {
		return taskOfPlan(stored, work.Task)
	}
	if work.Entry > 0 {
		for _, row := range rows {
			if row.Role == work.Role && row.Entry == work.Entry {
				return taskOfPlan(stored, row.StepTask)
			}
		}
	}
	if _, agent, ok := work.Token.Cut(); ok && agent != claim.Agent(work.Role) {
		step, runs := stepOfAgent(issue, agent)
		if !runs {
			return TaskID{}, false
		}
		return taskOfPlan(stored, step.Task)
	}
	var held TaskID
	for _, task := range HeldTasks(issue, stored) {
		if task.Stopped || task.Role != work.Role {
			continue
		}
		if held.id != "" {
			return TaskID{}, false
		}
		held = TaskID{id: task.Task}
	}
	return held, held.id != ""
}

// CompletionTaskOf is the task of stored, the plan of issue's run, whose step a completion of the
// claim whose work is work completes, and false where the completion is of no step of stored. It
// is the one rule the completion route (api's completingTask) and the workflow's handoff
// (workflow's completionScope, for a completion that names no task) read, so the route never names
// a task the handoff would refuse to move, nor the other way round. It is the task ClaimTaskOf
// names from work; where nothing names one, for a completion of the role's own claim
// (ClaimWork.RolesOwnClaim), the plan's one task (StoredPlan.OneTask), else the task that merges
// (StoredPlan.MergingTask) where the plan holds at most one task that merges (StoredPlan.Merging),
// whose work a row raised before the plan is of. A keyed agent's claim whose work names no task and
// whose agent runs no step completes no step: the plan's one task's step is the role's own claim's,
// not that agent's. Nor does the role's own claim that names none while several tasks merge. A nil
// stored, a run with no plan rows, names no task: its caller reads the issue itself.
func CompletionTaskOf(issue Issue, stored *StoredPlan, rows []PhaseRow, work ClaimWork) (TaskID, bool) {
	if task, named := ClaimTaskOf(issue, stored, rows, work); named {
		return task, true
	}
	if stored == nil || !work.RolesOwnClaim() {
		return TaskID{}, false
	}
	if task, named := stored.OneTask(); named {
		return task, true
	}
	if len(stored.Merging()) > 1 {
		return TaskID{}, false
	}
	merging, _ := stored.MergingTask()
	return TaskOf(merging)
}

// RolesOwnClaim says whether work's token is its role's own claim (claim.NewToken): a token that
// ends in the role's own name, or no token, as a fact built without its claim names its role alone;
// a token that names another agent is the claim of an agent of a key, which no release writes yet.
// It reads the token alone, as ClaimTaskOf's third source does: a record whose key is no issue key
// (claim.IsIssueKey refuses it, as it refuses the keys the admit tests write) builds no claim token
// (claim.AgentToken refuses its key), so a fact of it names its role alone, its role's own claim.
func (w ClaimWork) RolesOwnClaim() bool {
	_, agent, named := w.Token.Cut()
	return !named || agent == claim.Agent(w.Role)
}

// taskOfPlan is the TaskID of id where stored holds a task of that id, and false otherwise, for ""
// among them.
func taskOfPlan(stored *StoredPlan, id string) (TaskID, bool) {
	if _, ok := stored.TaskOf(id); !ok {
		return TaskID{}, false
	}
	return TaskOf(id)
}

// stepOfAgent is the running step of agent on issue, false where it runs none: ClaimTaskOf's third
// source, read only for the claim of an agent of a key. No agent is named "", so none is its step:
// a step of the key owner and a second agent of a role (NameAgents) name no agent of the issue.
func stepOfAgent(issue Issue, agent claim.Agent) (RunningStep, bool) {
	if agent == "" {
		return RunningStep{}, false
	}
	for _, step := range issue.Running {
		if step.Agent == agent {
			return step, true
		}
	}
	return RunningStep{}, false
}
