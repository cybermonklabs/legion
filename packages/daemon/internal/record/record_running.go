package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// RunningStep is one running step of an issue (Issue.Running): the step at the place of one
// running task of its run whose start was delivered, so that it waits for nothing
// (PlanTask.StepWait), while the issue stands at a step (standsAtStep). A step whose start waits
// for its agent is no running step: the task is running and stands at that step, nothing of the
// step has started, and no reader that gives work reaches it.
//
// Task and Place are the task and where it stands. Phase is the phase of that place: at a step the
// phase its role runs as (plan.RunsAs, as the walk's line reads it, plan.Line), retro at the
// retro and merging at the merge. Role is the role that works the place: at a step the worker of
// the phase its role runs as (phase.RoleFor of that phase: the architect at the owner's
// acceptance), or the role itself where it runs as step, a role the deployment defines; the
// implementer at a retro and the merger at a merge. Whether a step is held is its issue's hold
// (Issue.Hold), which holds each step the issue runs, or its own task's: Held says the step's task
// is held (TaskHeld, the row's pods.RunningRow.Held), which holds that step alone.
//
// A step has two names of the agent that works it, which PlaceAgents gives from one plan step, so
// the two never name two steps. Agent is the plan's name of that agent (PlaceAgent), under which a
// keyed agent is one agent across the tasks of its key. RunsAsAgent is the name of the agent whose
// claim runs the step (PlanStep.RunsAsAgent, the name PlaceClaim's token ends in): a keyed agent that
// works a step of another role runs it on that role's own claim. The rule of the two names, stated
// here once, which each reader's doc points to: a read that goes from a claim to its step reads
// RunsAsAgent, through StepOfClaimAgent, since a claim is a session — the completion's task
// (workflow's completionScope, api's completingTask), a move back's (workflow's backwardScope,
// api's taskOfAgent), a failure's and a restart's (workflow's scopeOfRole), a retry's held task
// (api's heldTaskOfClaim), a merge forward's (workflow's agentTask) and a start's branch
// (workflow's nameStartBranch); a read that asks whether an agent is busy or waits for it
// reads Agent — workflow's waitForAgent, agentBusyIn and handOn, and the agent waiters
// (Store.AgentWaiters). The design news is kept under RunsAsAgent too (DesignTold.Agent), so it
// follows the claim and its session: the holder of an agent's news (PhaseHolder,
// NewsClaims.HoldsRecord), the records OwedNews weighs (newsRecords), the opening a gate's move
// settles (workflow's tellGateMoved and acceptingStepAgent) and the record a start writes
// (workflow's baselineTold, through agentOf) read it.
//
// A parent held for its children (HeldForChildren) reads the step of a task that stands at its
// merge as the step of its retro, where such a parent stands on every line (StandsAt, RunningOf):
// Place is the retro's, Phase retro, Role the implementer and Agent the retro's. Where its task
// stands is the plan rows' to say, and PlacedAt's.
//
// register_plan's answer names where each running task of a plan stands from it too
// (StoredPlan.Running), which fills Task, Place and Role, what that answer names, and leaves the
// rest zero: the plan is read there with no issue, before the issue's first step may have run.
type RunningStep struct {
	Task        string
	Place       TaskPlace
	Role        claim.Role
	Phase       phase.Phase
	Agent       claim.Agent
	RunsAsAgent claim.Agent
	Held        bool
}

// RunningOf is the running steps of issue (Issue.Running) from the read of its run's plan rows
// (pods.RunningColumn, pods.DecodeRunning): none where the issue stands at no step
// (standsAtStep: at admitted, awaiting_person, awaiting_children, verifying and done, whatever
// place its task keeps); where planned, one for each of rows, in their order, which is the tasks'
// id order, and which hold no step that waits for its agent (PlanTask.StepWait); and where the run
// has no plan rows, the one step of the task default it walks on today's line (plan.DefaultTask,
// phase.Order), at the phase it stands at (StandsAt: the phase its task's place derives, which is
// the phase its hold is from while it is held) and that phase's place on the line (PlaceOn), with
// the role of that phase. A step of plan rows is Held while its own task is held (TaskHeld): a held
// task stands at its place as the running task of a held issue does, so its step reads as that
// step read.
//
// A parent held for its children (HeldForChildren) stands at its retro on every line (StandsAt),
// whatever its hold is from, and its running steps are read there: the row of a task that stands
// at its merge, where the line of the retro beside the merge holds such a parent, is read as the
// row of its retro, where a run whose row of run_retros holds retro_beside_merge false holds it.
// That is the retro's place, the phase retro, the implementer, and the agent of the task's last
// step of the type implementation, which a merge row carries for this (pods.RunningRow). With no
// plan rows the one step is the retro's of today's line. It is the one place that reading is
// made, as StandsAt is for the phase, so each reader of a running step (RunningAt, RunsAt,
// RolesAt, WorkerAt, StepOfClaimAgent, WorkingRoles and the workflow's) answers for such a parent as
// it does on that line, with no case of its own. A read that holds no hold reason (IssueStanding)
// reads the merge row as it stands, and takes no open step from a held issue. A reader of the
// task's own place reads the plan rows (StoredPlan.Running, Store.StoppedStep) or PlacedAt.
func RunningOf(issue Issue, planned bool, rows []pods.RunningRow) []RunningStep {
	if !standsAtStep(PlacedAt(issue)) {
		return nil
	}
	if !planned {
		at := StandsAt(issue)
		role := phase.RoleFor(at)
		if role == "" {
			return nil
		}
		place, _ := PlaceOn(phase.Order, at)
		agent, claimAgent := PlaceAgents(PlanStep{}, false, at)
		return []RunningStep{{Task: plan.DefaultTask, Place: place, Role: role, Phase: at, Agent: agent, RunsAsAgent: claimAgent}}
	}
	beforeRetro := HeldForChildren(issue)
	var steps []RunningStep
	for _, row := range rows {
		if beforeRetro && row.Kind == PlaceMerge {
			row.Kind = PlaceRetro
		}
		step := stepOfRow(row)
		step.Held = row.Held
		steps = append(steps, step)
	}
	return steps
}

// standsAtStep says whether an issue whose task's place derives p (PlacedAt) stands at a step of
// its task, and so has running steps: p is one of stepPhases.
func standsAtStep(p phase.Phase) bool {
	return slices.Contains(stepPhases, p)
}

// stepOfRow is the step one row of the read of an issue's plan rows works (pods.RunningRow): its
// task and place, the phase and the role of that place and the two names of the agent that works
// it (PlaceAgents), as RunningStep says. A merge is the merger's own, so the plan step its row
// carries, the one that runs the task's retro, names no agent of it. It is the one reading of a
// row: the running steps (RunningOf), the step a stop ended (Postgres.StoppedStep) and the steps
// that wait for their agent (Postgres.AgentWaiters) each read it.
func stepOfRow(row pods.RunningRow) RunningStep {
	step := RunningStep{Task: row.Task, Place: TaskPlace{Kind: row.Kind, Position: row.Position}}
	switch row.Kind {
	case PlaceRetro:
		step.Phase = phase.Retro
	case PlaceMerge:
		step.Phase = phase.Merging
	default:
		step.Phase = plan.RunsAs(row.Role)
	}
	step.Role = roleAt(step.Phase, claim.Role(row.Role))
	step.Agent, step.RunsAsAgent = PlaceAgents(PlanStep{Task: row.Task, Position: row.At, Role: row.Role, AgentKey: row.Key, Agent: claim.Agent(row.Agent)},
		row.Role != "" && row.Kind != PlaceMerge, step.Phase)
	return step
}

// PlaceAgent is the plan's name of the agent that works a place of a task whose phase is at, as
// RunningStep.Agent names it: where a plan step works the place (planned), that step's agent
// (PlanStep.AgentName, "" for a step of the key owner, whose agent has no name on the issue); and
// otherwise — the merge, a retro no step of the type implementation runs, every place of a run
// with no plan rows — the name of the role of at (phase.RoleFor), as the role's own claim token
// names it.
func PlaceAgent(step PlanStep, planned bool, at phase.Phase) claim.Agent {
	if planned {
		return step.AgentName()
	}
	return claim.Agent(phase.RoleFor(at))
}

// PlaceAgents is the two names of the agent that works a place of a task whose phase is at, read
// from the one plan step step (planned says one works the place), so the two name one step's agent
// (RunningStep): agent is the plan's name of it (PlaceAgent), and claimAgent the name of the agent
// whose claim runs the place, under which the record of what that agent took of the design is kept
// (DesignTold.Agent). For a planned step that is not the key owner's claimAgent is the name
// RunsAsAgent gives the step; "" for a planned step of the key owner, so its record is the issue's
// own, which runs on the claim of the issue's own architect (OwnerClaim). The claim a planned
// step's worker runs on is built from claimAgent (PlaceClaim), so the claim and the record never
// drift. Every place no plan step works gives both names the role of at, as PlaceAgent names it,
// the accepting place among them, where that role is the architect (OwnerClaim).
func PlaceAgents(step PlanStep, planned bool, at phase.Phase) (agent, claimAgent claim.Agent) {
	agent = PlaceAgent(step, planned, at)
	switch {
	case !planned:
		return agent, agent
	case step.PlanAgent().Owner():
		return agent, ""
	}
	return agent, step.RunsAsAgent()
}

// IssueStanding is the issue key as a read of its pod gives it (pods.StepStanding):
// standing where s says, with its running steps read from s's plan rows (pods.RunningColumn) by
// the rule of the issue's own read (RunningOf). It holds nothing else of the issue, which such a
// read does not carry: with no hold reason, a parent held for its children reads its merge row as
// the merger's, where the issue's own read gives it its retro.
func IssueStanding(key string, s pods.StepStanding) Issue {
	issue := Issue{Key: key, Phase: s.Phase}
	if s.HeldFrom != "" {
		issue.Hold = &Hold{From: s.HeldFrom}
	}
	issue.Running = RunningOf(issue, s.Planned, s.Running)
	return issue
}

// RunningAt is each running step of the issue at p (RunningStep.Phase), in task id order: none
// where no step runs at p. A held step is among them, at the phase the issue stands at (StandsAt):
// the phase its place derives, which is the phase the issue's hold is from, and the retro for a
// parent held for its children (RunningOf).
func (i Issue) RunningAt(p phase.Phase) []RunningStep {
	var at []RunningStep
	for _, step := range i.Running {
		if step.Phase == p {
			at = append(at, step)
		}
	}
	return at
}

// RunsAt says whether a running step of role runs at p (RunningAt), with no slice built.
func (i Issue) RunsAt(p phase.Phase, role claim.Role) bool {
	for _, step := range i.Running {
		if step.Phase == p && step.Role == role {
			return true
		}
	}
	return false
}

// RolesAt is the role of each running step of the issue at p (RunningAt), in task id order, each
// role once: none where no step runs at p.
func (i Issue) RolesAt(p phase.Phase) []claim.Role {
	var roles []claim.Role
	for _, step := range i.Running {
		if step.Phase == p && !slices.Contains(roles, step.Role) {
			roles = append(roles, step.Role)
		}
	}
	return roles
}

// WorkerAt is the role that works the issue at p: the role of its first running step there
// (RunningAt, in task id order), held or not, and phase.RoleFor's role of p where no step runs
// there. Outside step that is phase.RoleFor's role of p either way, since a running step at any
// other phase is that phase's role's (RunningStep.Role), and at step it is the role of the step
// the plan names, or none.
func (i Issue) WorkerAt(p phase.Phase) claim.Role {
	for _, step := range i.Running {
		if step.Phase == p {
			return step.Role
		}
	}
	return phase.RoleFor(p)
}

// roleAt is the one rule for the role that works a task's place standing in the phase p, where
// stepRole is the role the plan names for the step at that place: stepRole at phase.Step, where
// every role the deployment defines runs, so the phase alone names none, and phase.RoleFor(p) at
// every other phase. stepOfRow reads it with the role of the row's step, for an issue's running
// steps (RunningStep.Role), and StoredPlan.Running with the role StepRoleAt reads at the running
// task's place, so the two name one role.
func roleAt(p phase.Phase, stepRole claim.Role) claim.Role {
	if p == phase.Step {
		return stepRole
	}
	return phase.RoleFor(p)
}

// StepOfClaimAgent is the running step whose claim ends in agent, by the name of the claim that
// runs each step (RunningStep.RunsAsAgent), false where none does: the read every reader that goes
// from a claim to its step takes, by the rule RunningStep states. No claim's agent is named "", so
// none is its step: a step of the key owner runs on the issue's own architect's claim. The first
// match is the step because at most one running step runs on a claim at a time, which holds while
// a plan holds one task (plan.Supported refuses a plan of more than one), so a change that lets two
// steps run on one claim must change this read too.
func (i Issue) StepOfClaimAgent(agent claim.Agent) (RunningStep, bool) {
	if agent == "" {
		return RunningStep{}, false
	}
	for _, step := range i.Running {
		if step.RunsAsAgent == agent {
			return step, true
		}
	}
	return RunningStep{}, false
}

// StepIsOf says whether the step the issue stands at is role's to report on, where the phase alone
// cannot say: at phase.Step, every role the deployment defines runs as the one phase, so only the
// role of a running step there (RunsAt) works it, and a report of another such role is of a step no
// task stands at. At every other phase it answers true, and the caller's own comparison of the
// phase decides there. It reads Issue.Phase, not StandsAt, so an issue held from step answers true
// for every role.
func (i Issue) StepIsOf(role claim.Role) bool {
	return i.Phase != phase.Step || i.RunsAt(phase.Step, role)
}

// TakesWork says whether step, a running step of the issue, takes work: no step does while the
// issue is held, whose hold holds each step it runs, and of the others each one that is not held
// by its own task (RunningStep.Held) and whose role is not the architect does, since the
// architect's steps (the owner's acceptance) are its own turn rather than a worker's.
func (i Issue) TakesWork(step RunningStep) bool {
	return i.Hold == nil && !step.Held && step.Role != claim.RoleArchitect
}

// FirstOpenStep is the first of the issue's steps that take work (TakesWork), in task id order,
// and false where none does, with no slice built.
func (i Issue) FirstOpenStep() (RunningStep, bool) {
	for _, step := range i.Running {
		if i.TakesWork(step) {
			return step, true
		}
	}
	return RunningStep{}, false
}
