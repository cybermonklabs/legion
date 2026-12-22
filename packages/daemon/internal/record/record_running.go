package record

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// RunningStep is one running step of an issue (Issue.Running): a step at the place of one
// running task of its run whose start was delivered, so that it waits for nothing
// (PlanTask.StepWait), while the issue stands at a step (standsAtStep). A step whose start waits
// for its agent is no running step: the task is running and stands at that step, nothing of the
// step has started, and no reader that gives work reaches it. A task that stands at a join, the
// steps its plan runs together (PlanStep.Together), has one running step for each step of the join
// whose report the join has not taken (PlanTask.JoinReported), so one task can hold two, as
// tester+reviewer does.
//
// Task and Place are the task and where it stands. Phase is the phase of that place: at a step the
// phase its role runs as (plan.RunsAs, as the walk's line reads it, plan.Line), retro at the
// retro and merging at the merge; each step of a join stands at the join's place, so its phase is
// the phase the join's first step runs as, testing for tester+reviewer. Role is the role that works
// the step (PlaceRole): at a step the role its own plan step names, so the reviewer of a join in
// testing is the reviewer, or the issue's own architect where that step names the key owner (the
// owner's acceptance); the implementer at a retro and the merger at a merge. Agent is the name
// of the agent that does the work: at a step the step's agent as PlanStep.AgentName reads it, none
// for a step of the key owner, whose claim is the issue's own architect's (OwnerClaim) and names no
// agent of the issue; at a retro the agent of the task's last step of the type implementation; and
// the role's own name where no step's agent works the place (a merge, a retro with no such step, an
// issue with no plan rows), as the role's own claim token names it (claim.Agent). Whether a step is
// held is its issue's hold (Issue.Hold), which holds each step the issue runs, or its own task's:
// Held says the step's task is held (TaskHeld, the row's pods.RunningRow.Held), which holds each
// step of that task.
//
// At is where the step's own plan step stands in its task: the place its phases row and its run
// are keyed by (PhaseRow.StepPlace, Run.Ref), which the holder of its news and every reader from a
// step to its run read (RunOfStep, NewsClaims.HolderOf). Each step of a join stands at the join's
// Place, and At keeps each step's own: Place for the join's first step, and its own later place
// for a step joined to it (the row's pods.RunningRow.At). Every other step's At is Place: a step
// joined to none, a retro and a merge, whose phases rows stand at place 0, and the one step of a
// run with no plan rows.
//
// A step has two names of the agent that works it, which PlaceAgents gives from one plan step, so
// the two never name two steps. Agent is the plan's name of that agent (PlaceAgent), under which a
// keyed agent is one agent across the tasks of its key. RunsAsAgent names the pre-run claim
<<<<<<< HEAD
// (PlaceAgents' claimAgent): a planned agent keeps one name across roles. Owner and unnamed
// migrated steps name no agent. A started run's worker comes from the stored run, including
// where it uses an earlier allocation. Busy-agent readers check both the logical agent and the actual claim —
||||||| merged common ancestors
// (PlaceAgents' claimAgent): an own-role step keeps its stored name unless that exact name is
// reserved for another configured role. A cross-role step or reserved-name collision uses the
// step role's canonical claim instead (PlanStep.OfAnotherRole). Owner and unnamed migrated steps
// name no agent; StepRunClaim supplies their role claim. A reader that goes from
// a claim to its step reads neither name but the claim's run (Store.RunOfClaim), since a run names
// the claim it runs on. Busy-agent readers check both the logical agent and the actual claim —
=======
// (PlaceAgents' claimAgent): an own-role step keeps its stored name unless that exact name is
// reserved for another built-in role. A cross-role step or reserved-name collision uses the
// step role's canonical claim instead (PlanStep.OfAnotherRole). Owner and unnamed migrated steps
// name no agent; StepRunClaim supplies their role claim. A reader that goes from
// a claim to its step reads neither name but the claim's run (Store.RunOfClaim), since a run names
// the claim it runs on. Busy-agent readers check both the logical agent and the actual claim —
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
// the workflow core's busy read (core/workflow's agentBusy) and its agent waits, and the agent
// waiters (Store.AgentWaiters).
// The design news is kept under RunsAsAgent (DesignTold.Agent), so it follows the claim and its
// session: the holder of an agent's news (PhaseHolder, NewsClaims.HoldsRecord), the records
// OwedNews weighs (newsRecords), the opening a gate's move settles (workflow's tellGateMoved and
// acceptingStepAgent) and the record a start writes (workflow's baselineTold, through agentOf)
// read it.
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
	At          TaskPlace
	Role        claim.Role
	Phase       phase.Phase
	Agent       claim.Agent
	RunsAsAgent claim.Agent
	Held        bool
	// AgentWaitEffect is positive where the workflow core owns this step's wait for its agent
	// (pods.RunningRow.AgentWaitEffect); the legacy hand-on skips such a step but keeps it as a
	// FIFO blocker. Zero for a legacy wait or a step that waits for nothing.
	AgentWaitEffect int64
}

// RunningOf is the running steps of an issue standing where stands says (Issue.Running) from the
// read of its run's plan rows (pods.RunningColumn, pods.DecodeRunning): none where the issue
// stands at no step (standsAtStep: at admitted, awaiting_person, awaiting_children, verifying and
// done, whatever place its task keeps); where planned, one for each of rows, in their order, which
// is the tasks' id order, and which hold no step that waits for its agent (PlanTask.StepWait); and
// where the run has no plan rows, the one step of the task default it walks on today's line
// (plan.DefaultTask, TodaysSteps on phase.Order), at the phase it stands at (StandsAtOf: the phase
// its task's place derives, which is the phase its hold is from while it is held) and that phase's
// place on the line (PlaceOn), which is its own place too (At), with the role that works that place
// (PlaceRole over the step of TodaysSteps there). A step of plan rows is Held while its own task is
// held (TaskHeld): a held task stands at its place as the running task of a held issue does, so its
// step reads as that step read. The issue's own read hands it the copy it scanned (scanIssue); the
// workflow hands it where the task it moves or holds stands (workflow's runningAt), and neither
// writes a phase on an issue for the read.
//
// A parent held for its children (HoldForChildren) stands at its retro on every line (StandsAtOf),
// whatever its hold is from, and its running steps are read there: the row of a task that stands
// at its merge, where the line of the retro beside the merge holds such a parent, is read as the
// row of its retro, where a run whose row of run_retros holds retro_beside_merge false holds it.
// That is the retro's place, the phase retro, the implementer, and the agent of the task's last
// step of the type implementation, which a merge row carries for this (pods.RunningRow). With no
// plan rows the one step is the retro's of today's line. It is the one place that reading is
// made, as StandsAtOf is for the phase, so each reader of a running step (RunningAt, RunsAt,
// RolesAt, RunWorkerAt, WorkingRoles and the workflow's) answers for such a parent as
// it does on that line, with no case of its own. A read that holds no hold reason (IssueStanding)
// reads the merge row as it stands, and takes no open step from a held issue. A reader of the
// task's own place reads the plan rows (StoredPlan.Running, Store.StoppedStep) or PlacedAtOf.
func RunningOf(stands PhaseCopy, planned bool, rows []pods.RunningRow) []RunningStep {
	if !standsAtStep(PlacedAtOf(stands.Phase, stands.Hold)) {
		return nil
	}
	if !planned {
		at := StandsAtOf(stands.Phase, stands.Hold)
		place, _ := PlaceOn(phase.Order, at)
		role := PlaceRoleAt(TodaysSteps, place)
		if role == "" {
			return nil
		}
		agent, claimAgent := PlaceAgents(PlanStep{}, false, role)
		return []RunningStep{{Task: plan.DefaultTask, Place: place, At: place, Role: role, Phase: at, Agent: agent, RunsAsAgent: claimAgent}}
	}
	beforeRetro := HeldForOf(stands.Phase, stands.Hold, HoldForChildren)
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
// task and place, its own place (At), the phase of that place, the role that works it (PlaceRole)
// and the two names of the agent that works it (PlaceAgents), as RunningStep says. A step of a join
// stands at the phase of the join's first step (the row's Lead), the phase the issue stands in
// while the join runs, and keeps its own role, the role its own plan step names: the reviewer of
// tester+reviewer runs at testing, as the reviewer, and its own place, the place of the plan step
// its row carries (the row's At), so a later step of a join keeps the place the join's first step
// stands at apart from its own. A retro and a merge keep the task's place as their own: their
// phases rows stand at place 0, whichever plan step the row carries. A merge is the merger's own,
// so the plan step its row carries, the one that runs the task's retro, names no agent of it. It is
// the one reading of a row: the running steps (RunningOf), the step a stop ended
// (Postgres.StoppedStep) and the steps that wait for their agent (Postgres.AgentWaiters) each read
// it.
func stepOfRow(row pods.RunningRow) RunningStep {
	place := TaskPlace{Kind: row.Kind, Position: row.Position}
	step := RunningStep{Task: row.Task, Place: place, At: place, AgentWaitEffect: row.AgentWaitEffect}
	switch row.Kind {
	case PlaceRetro:
		step.Phase = phase.Retro
	case PlaceMerge:
		step.Phase = phase.Merging
	default:
		step.At.Position = row.At
		step.Phase = plan.RunsAs(cmp.Or(row.Lead, row.Role))
	}
	step.Role = PlaceRole(row.Kind, PlanStep{Role: row.Role, AgentKey: row.Key})
	if row.Kind == PlaceRetro && row.Role == "" {
		return step
	}
	step.Agent, step.RunsAsAgent = PlaceAgents(PlanStep{AgentKey: row.Key, Agent: claim.Agent(row.Agent)}, row.Role != "" && row.Kind != PlaceMerge, step.Role)
	return step
}

// PlaceAgent is the plan's name of the agent that works a place of a task, whose role is role
// (PlaceRole), as RunningStep.Agent names it: where a plan step works the place (planned), that
// step's agent (PlanStep.AgentName, "" for a step of the key owner, whose agent has no name on the
// issue); and otherwise — the merge, a retro no step of the type implementation runs, every place
// of a run with no plan rows — the name of role, as the role's own claim token names it.
func PlaceAgent(step PlanStep, planned bool, role claim.Role) claim.Agent {
	if planned {
		return step.AgentName()
	}
	return claim.Agent(role)
}

<<<<<<< HEAD
// PlaceAgents returns the logical agent name and the claim name for a new run. A key keeps its
// stored claim across steps, independent of the role that claim runs next. An unnamed migrated
// step falls back to the role's claim; a reader of an existing run uses its stored claim.
||||||| merged common ancestors
// PlaceAgents returns the logical agent name and the claim name selected before a run starts.
// Own-role steps keep the stored name, regardless of spelling. Cross-role steps and retained
// names reserved for another configured role use the step role's own claim (PlanStep.OfAnotherRole).
// Owner and unnamed migrated steps return two empty names; StepRunClaim supplies their role
// claim. A place without a plan step returns the canonical role name twice.
// Design news uses the selected claim name. After a start, readers use the stored run's claim.
=======
// PlaceAgents returns the logical agent name and the claim name selected before a run starts.
// Own-role steps keep the stored name, regardless of spelling. Cross-role steps and retained
// names reserved for another built-in role use the step role's own claim (PlanStep.OfAnotherRole).
// Owner and unnamed migrated steps return two empty names; StepRunClaim supplies their role
// claim. A place without a plan step returns the canonical role name twice.
// Design news uses the selected claim name. After a start, readers use the stored run's claim.
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
func PlaceAgents(step PlanStep, planned bool, role claim.Role) (agent, claimAgent claim.Agent) {
	agent = PlaceAgent(step, planned, role)
	return agent, agent
}

// StepRunClaim selects the worker before a run begins. An owner's step always uses its issue's
// architect claim, even where the step's work is of another role. A migrated step with no stored
// agent name uses its own role's claim. A running step keeps the claim recorded on its run.
func StepRunClaim(project, issue string, role claim.Role, step PlanStep, planned bool) (claim.Token, error) {
	project, err := claim.ProjectToken(project)
	if err != nil {
		return "", err
	}
	if planned && step.PlanAgent().Owner() {
		return claim.NewToken(project, issue, claim.RoleArchitect)
	}
	if _, agent := PlaceAgents(step, planned, role); planned && agent != "" {
		return claim.AgentToken(project, issue, agent)
	}
	return claim.NewToken(project, issue, role)
}

// EntryWorker is the claim of entry at generation where it belongs to project, the project's
// token. Otherwise placeStep supplies the caller's plan step for the pre-run claim
// (StepRunClaim). The fallback is read only when no current entry names this project's claim.
func EntryWorker(project, issue string, generation uint64, role claim.Role, entry Run, placeStep func() (PlanStep, bool)) (claim.Token, error) {
	if entry.Ref.Generation() == generation {
		if worker, ours := entry.ClaimOf(project); ours {
			return worker, nil
		}
	}
	step, planned := placeStep()
	return StepRunClaim(project, issue, role, step, planned)
}

// IssueStanding is the issue key as a read of its pod gives it (pods.StepStanding): its running
// steps read from s's plan rows (pods.RunningColumn) by the rule of the issue's own read
// (RunningOf), standing where s says. It holds nothing else of the issue, which such a read does
// not carry, its phase and its hold among them: a reader of where it stands reads s. With no hold
// reason, a parent held for its children reads its merge row as the merger's, where the issue's
// own read gives it its retro; a held issue's steps are its held tasks', each marked held
// (RunningStep.Held), so none takes work (TakesWork).
func IssueStanding(key string, s pods.StepStanding) Issue {
	stands := PhaseCopy{Phase: s.Phase}
	if s.HeldFrom != "" {
		stands.Hold = &Hold{From: s.HeldFrom}
	}
	return Issue{Key: key, Running: RunningOf(stands, s.Planned, s.Running)}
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

// PlaceRole is the role that works a place of a task whose kind is kind, where step is the plan
// step at that place (StepOfPlace): the merger at the merge, the last implementation role at the
// retro (implementer where no implementation step names a role), and at a step the issue's own
// architect where the step names the key owner (the owner's acceptance, OwnerClaim), else the role
// the step names; "" for a step place no plan step names, and for a task at no act. It is the rule
// a start writes on the run it inserts, over the plan rows in force then: the retro's step record
// names it and the store's step_run_role reads other places (Run.Role). Here, an issue's
// running steps (stepOfRow, RunningOf), the held tasks (HeldTasks) and the running tasks of a plan
// (StoredPlan.Running) each read it.
func PlaceRole(kind string, step PlanStep) claim.Role {
	if (kind == PlaceStep || kind == PlaceRetro) && step.PlanAgent().Owner() {
		return claim.RoleArchitect
	}
	switch kind {
	case PlaceMerge:
		return claim.RoleMerger
	case PlaceRetro:
		return cmp.Or(claim.Role(step.Role), claim.RoleImplementer)
	case PlaceStep:
		return claim.Role(step.Role)
	}
	return ""
}

// TakesWork says whether step, a running step of the issue, takes work: no step does while the
// issue is held, whose hold holds each step it runs, and of the others each one that is not held
// by its own task (RunningStep.Held) and whose role is not the architect does, since the
// architect's steps (the owner's acceptance) are its own turn rather than a worker's.
func (i Issue) TakesWork(step RunningStep) bool {
	return StepTakesWork(i.Hold, step)
}

// StepTakesWork is the phase-worker work rule over an explicit standing's hold and running step.
// An owner's acceptance is its architect's turn, not a phase worker's work.
func StepTakesWork(hold *Hold, step RunningStep) bool {
	return hold == nil && !step.Held && step.Role != claim.RoleArchitect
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

// ReviewOpen says whether the issue stands where its reviewer's step runs: in reviewing, the phase
// the reviewer runs as, or at a join whose reviewer's step runs (a running step of the reviewer at
// the phase the issue stands in, RunsAt), as the reviewer of tester+reviewer runs at testing. A
// held issue's reviewer runs neither way: the hold stops its step until the retry restores the
// phase. So in testing, where the plan runs no reviewer beside the tester, no reviewer's step
// runs. The readers of the reviewer's own work read it; whether the round itself is open, at every
// join that holds the reviewer's step, is ReviewRoundOpen.
func (i Issue) ReviewOpen() bool {
	return i.Phase == phase.Reviewing || i.RunsAt(i.Phase, claim.RoleReviewer)
}

// ReviewRoundOpen says whether the issue's review round is open: ReviewOpen, or, for an issue that
// is not held and stands at a step, a join of one of its tasks
// that holds the reviewer's step (JoinedReviewTasks), whether that step runs, waits for its agent
// or has reported. The readers that decide, wait on or re-ask the round read it here (the
// workflow's reviewRound, reaskRound and mergeStateOwed, classify.RoundWaitsOnMergeState and the
// state's mergeWait through it), so the engine and the state agree on the round of a join whatever
// its reviewer's step is doing; the retry of a phase (the workflow's retryPhaseAs) settles the
// round only where the reviewer's step runs (ReviewOpen). It starts and marks no step.
func (i Issue) ReviewRoundOpen() bool {
	return i.ReviewOpen() || i.Hold == nil && standsAtStep(i.Phase) && i.joinsReview()
}

// ReviewRoundStands is ReviewRoundOpen read where the issue stands, as ReviewStands reads
// ReviewOpen: a hold from reviewing, from a join whose review step ran, or from a join that holds
// the reviewer's step, counts as standing there.
func (i Issue) ReviewRoundStands() bool {
	return i.ReviewStands() || standsAtStep(StandsAt(i)) && i.joinsReview()
}

// joinsReview says whether a task of the issue's run stands at a join that holds the reviewer's
// step (JoinedReviewTasks). A reader of one task's standing reads that task's own entry of
// JoinedReviewTasks (the workflow's TaskScope).
func (i Issue) joinsReview() bool {
	return len(i.JoinedReviewTasks) > 0
}

// ReviewStands is ReviewOpen read where the issue stands (StandsAt), so a hold from reviewing, or
// from a join whose review step ran, counts as standing there: the round a retry puts back keeps
// the decision a review gave it during the hold (the workflow's review).
func (i Issue) ReviewStands() bool {
	return StandsIn(i, phase.Reviewing) || i.RunsAt(StandsAt(i), claim.RoleReviewer)
}
