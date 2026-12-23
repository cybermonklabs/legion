package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// start is startWith with no mark of its caller's.
func (e *Engine) start(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, pull taskPull) error {
	return e.startWith(ctx, tx, s, role, begun, startMarks{}, pull)
}

// startWaited sends a persisted start after its join or agent wait, with marks. An explicit
// first-start mark keeps its text free of an own pull request and resolves it at the actual start
// (resolvedFirst), neither from its origin phase nor from its text. Otherwise a known selection
// decides the new run, while unknown legacy work keeps its old text and selection.
func (e *Engine) startWaited(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, marks startMarks) error {
	if begun.StartFirst {
		return e.startWith(ctx, tx, s, role, begun, marks, firstStartPull)
	}
	pull, err := e.savedPull(ctx, tx, s, begun.StartPull)
	if err != nil {
		return err
	}
	return e.startWith(ctx, tx, s, role, begun, marks, pull)
}

func (e *Engine) startWith(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, marks startMarks, pull taskPull) error {
	if begun.Readmission == nil {
		begun.Readmission = readmissionIn(ctx, s.issue.Key)
	}
	if role == "" && s.walk.Wait != record.StepWaitJoin {
		return nil
	}
	var err error
	switch {
	case pull.decided || pull.first || pull.legacy:
	case begun.StartPull.Known || begun.StartTask != "":
		if pull, err = e.savedPull(ctx, tx, s, begun.StartPull); err != nil {
			return err
		}
	default:
		if pull, err = e.startPull(ctx, tx, s, pull); err != nil {
			return err
		}
	}
	if !pull.legacy {
		begun.StartPull = pull.snapshot()
	}
	begun.StartFirst = pull.first
	if s.walk.Wait == record.StepWaitJoin {
		return e.waitForJoin(ctx, tx, s, role, begun)
	}
	if err := e.reviveArchitect(ctx, tx, s.issue, s.workPhase()); err != nil {
		return err
	}
	if role == claim.RoleArchitect {
		if err := e.startStandingStep(ctx, tx, s, pull); err != nil {
			return err
		}
		return e.tellOwnersAcceptance(ctx, tx, s, pull, begun.StartMovedBack || begun.StepWaitFrom == phase.Held,
			func(at Standing) string { return startTaskOf(begun, s.issue, at) })
	}
	if begun.AgentWaitEffect > 0 {
		return e.keepStart(ctx, tx, s, begun)
	}
	if marks.owedEffect == 0 {
		return e.handOff(ctx, s, role, begun, marks, pull)
	}
	dropHandOffs(ctx, s.issue.Key, s.walk.Task)
	if s.walk.Wait != record.StepWaitNone {
		if err := e.store.SetStepWait(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, record.StepWaitNone, nil); err != nil {
			return err
		}
		s.walk.Wait, s.walk.WaitSince = record.StepWaitNone, nil
		if s.issue.Running, err = e.running(ctx, tx, s); err != nil {
			return err
		}
	}
	if pull, err = e.resolvedFirst(ctx, tx, s, pull); err != nil {
		return err
	}
	for _, step := range s.stepsToStart() {
		stepRole, told := role, begun
		if step.join != "" {
			// A later step of the join is told a task of its own, composed from begun's report and
			// reason at its own standing, never the task begun holds as written, which is the
			// first step's (ReturnFromChildren).
			stepRole, told.StartTask = step.walk.endingRole(step.walk.placePhase()), ""
		}
		if err := e.startOne(ctx, tx, step, stepRole, told, marks, pull); err != nil {
			return err
		}
	}
	return nil
}

// startOne starts role's worker on the step s's task stands at, which waits for no agent: the
// entry it raises (enter), with the task composed from where the work stands and begun
// (startTaskOf), and the start that sends it (started) with marks, startWith's, on pull, the pull
// request startWith selected.
func (e *Engine) startOne(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, marks startMarks, pull taskPull) error {
	at, err := e.standingPart(ctx, tx, s, nil, pull)
	if err != nil {
		return err
	}
	entry, sent, err := e.enter(ctx, tx, &s, role, startTaskOf(begun, s.issue, at), begun.StepWaitFrom, begun.StartMovedBack, nil, pull)
	if err != nil {
		return err
	}
	if begun.StartMovedBack || begun.StepWaitFrom == phase.Held {
		if err := record.BindSendBack(ctx, tx, s.issue, s.pullRequestTask(), role, s.walk.placePhase(), entry); err != nil {
			return err
		}
	}
	marks.roundNamed, marks.readmission = true, begun.Readmission
	if marks.readmission == nil && begun.StepWaitFrom == phase.Admitted {
		marks.readmission = s.issue.Readmitted()
	}
	return e.started(ctx, tx, s, role, sent, entry, marks)
}

// waitForJoin queues the join of the needs of s's task, the task_branch row of the attempt its step
// waits for (record.TaskBranch, Walk.JoinAttempt), and keeps begun, what the start that waits would
// have raised and told, on the task's row (record.Store.KeepWaitedStart), so the start after the
// join raises the entry and tells the task this start would have. Nothing of the step starts: no
// entry is raised, no start is counted or queued and no record of the step is written.
func (e *Engine) waitForJoin(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart) error {
	issue, w := s.issue, s.walk
	if err := e.enqueue(ctx, tx, issue.Key, record.TaskBranch{Generation: issue.Generation, Task: w.Task, Attempt: w.JoinAttempt}); err != nil {
		return err
	}
	if err := e.store.KeepWaitedStart(ctx, tx, issue.Key, issue.Generation, w.Task, begun); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a step waits for the join of its task's needs", "issue", issue.Key, "tree", issue.Tree, "task", w.Task,
		"place", placeWords(w.Place), "role", role, "needs", w.Needs, "attempt", w.JoinAttempt)
	return nil
}

// stepAgents reserves both the stored claim's name and the plan's logical agent.
type stepAgents struct{ claim, planned claim.Agent }

// stepAgentsAt reads both names through PlaceAgents. No agent reserves an unstored walk,
// a merge, or a step of the key owner.
func stepAgentsAt(w Walk) (stepAgents, bool) {
	return stepAgentsOf(w, w.Place, w.endingRole(w.placePhase()))
}

// stepAgentsOf reads both names of the agent of the step at place of w's task, whose role is role,
// through PlaceAgents, as stepAgentsAt reads the step at the task's place.
func stepAgentsOf(w Walk, place record.TaskPlace, role claim.Role) (stepAgents, bool) {
	step, ok := w.stepAt(place)
	planned, claimAgent := record.PlaceAgents(step, ok, role)
	agents := stepAgents{claim: claimAgent, planned: planned}
	return agents, ok && agents.claim != ""
}

// name is the agent a's log lines and errors name: the plan's where it names one, else the claim's.
func (a stepAgents) name() claim.Agent {
	if a.planned != "" {
		return a.planned
	}
	return a.claim
}

// placeWords is place as a log line names it: `step <i>`, `retro` or `merge`.
func placeWords(place record.TaskPlace) string {
	if place.Kind == record.PlaceStep {
		return fmt.Sprintf("step %d", place.Position)
	}
	return place.Kind
}

// startStandingStep starts the step s's task stands in on s's walk (standingStep), under the agent
// that step names (startNamedStep), and nothing where it stands in no step: the start of a step no
// phase worker's start begins, accepting's (start) and a merge GitHub has already made
// (startMove).
func (e *Engine) startStandingStep(ctx context.Context, tx pgx.Tx, s TaskScope, pull taskPull) error {
	step, ok := standingStep(s)
	if !ok {
		return nil
	}
	return e.startNamedStep(ctx, tx, s, step, pull)
}

// reviveArchitect queues the start of the architect of issue, a child, when the store records its
// claim failed and holds no start of it queued that the outbox will act on: a failed sub-architect
// starts again at its child's next phase start (dispatch://INFRA-3915 R2), and until then its
// child's notices go to the architect above it (record.OwningArchitect). The outbox's start
// retries a failed claim with fresh budgets (supervise.RequestRetry), in the session it recorded,
// or a new one once supervise's Machine.forgetSession has dropped it. This start asks for no new
// session itself. A tree root's architect is admission's, started with its tree,
// so a root revives nothing here.
//
// The claim's state is read in the transaction, and no row carries a mark that asks for the
// revive: an older daemon's strict decoder refuses an outbox row with a field it does not know
// (record.DecodeOutboxPayload), and a row it refuses fails every read of its role's runs
// (record.Store.RoleRuns), each admission pass of the issue among them. The child's architect
// starts without a phase, entry, slot mark or kept decisions, but with the request's task when
// its open next change carries a request for new work (requestedTask). A failed claim stays
// failed until started, and an already queued start with no phase or with the phase at which the
// task stands (architectStartQueued) prevents a second start. An issue whose key makes no claim
// token has no claim to revive (ownArchitectRun).
func (e *Engine) reviveArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase) error {
	run, child, err := e.ownArchitectRun(ctx, tx, issue)
	if err != nil || !child {
		return err
	}
	if run.Claim == nil || run.Claim.State != supervise.StateFailed {
		return nil
	}
	if architectStartQueued(run, at) {
		return nil
	}
	start, err := e.childArchitectStart(ctx, tx, issue)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a child's phase start starts its failed architect again", "issue", issue.Key, "tree", issue.Tree, "phase", at)
	return nil
}

// ownArchitectRun is the run of issue's own architect at issue's generation, its queued rows and
// its claim (record.Store.RoleRun), and false for an issue with no architect of its own to start:
// a tree root, whose architect is admission's, started with its tree, and an issue whose key makes
// no claim token. reviveArchitect reads it.
func (e *Engine) ownArchitectRun(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.RoleRun, bool, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return record.RoleRun{}, false, nil
	}
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return record.RoleRun{}, false, err
	}
	token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return record.RoleRun{}, false, nil
	}
	run, err := e.store.RoleRun(ctx, tx, token, issue, claim.RoleArchitect)
	return run, err == nil, err
}

// architectStartQueued is whether run, an issue's own architect's, holds a queued start the outbox
// will act on for the issue standing in current: one of no phase, as a phase start queues
// (childArchitectStart), or of current, as a re-admission brings a mid-phase child's architect
// back (admit's startMidPhaseMembers). The outbox finishes, without acting, a start of a phase the
// issue has left, so a start of another phase does not count. It is queuedStartActs with no stop
// weighed against it (a stop of 0, which every row's id is above): every such start counts,
// whatever stop is queued beside it.
func architectStartQueued(run record.RoleRun, current phase.Phase) bool {
	return queuedStartActs(run, 0, "") || queuedStartActs(run, 0, current)
}

// childArchitectStart is the start of issue's own architect, with no phase, entry, slot mark or
// kept decisions. A child's first phase start queues it (gateOpened), and so does its next phase
// start while the claim has failed (reviveArchitect). The restart of a failed owner at its
// acceptance queues it too, a root's architect among them (restartFailedOwner): that start is
// the claim's retry, and the root's catch-up at the ready tells it its acceptance. A root
// architect's start at its tree's admission carries the task its record derives and the entry it
// raises instead (StartArchitect), and the rule that closes the difference between an architect's
// owed and held work reaches a tree's root alone (ArchitectAtWork).
//
// Every such start names the re-admission that opened the issue's generation
// (record.Issue.Readmitted), the revive's and the owner restart's too. Only the first start of it
// that reaches the claim resets the hour of the claim's failed launches: the claim takes it there
// whatever its state, a running claim's included (supervise.Machine.TakeReadmission), so these
// later starts of the workflow's leave the failures counted since.
//
// Every start through this function, the restart at acceptance included, carries the request's
// instruction as its task (D17, requestedTask) while the issue's open next change carries a
// request for new work, read in the caller's transaction (changeCarriesRequest). That task names
// none of the change's reasons: the first start of the change's phase names each. Otherwise the
// start carries no task, and its catch-up at its launch's ready is its first instruction
// (claimReady).
func (e *Engine) childArchitectStart(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.SuperviseRequest, error) {
	requested, err := changeCarriesRequest(ctx, tx, e.store, issue)
	if err != nil {
		return record.SuperviseRequest{}, err
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.GenerationOf("start", claim.RoleArchitect),
		Readmission: issue.Readmitted()}
	if requested {
		start.Task = requestedTask(issue)
	}
	return start, nil
}

// StartPromotedWorker starts the phase worker of a mid-phase member a re-admitted tree's first run
// brings back — its promotion, or the admission pass that finds the tree running when its design
// gate opened first (admit's startMidPhaseMembers, returnMembersOfRunningTrees) — on the resume
// task of the phase it stands in (resumeTaskOn), on s, the scope of the task of the role's step
// (OpenStepWorkers' Scope), and the entry it raises, which the start ends, for the tester of a parent, with
// the sentence that asks it to test the head merged with its base's tip (enter). Both are the
// promotion's start here: the pass's return is the one the promotion would have made. Its start
// names the plan task of the step (startRequest), as every start of a run with plan rows does.
//
// It raises the entry, where the promotion's other role starts raise none: the promotion is
// handing that role its work again, and the re-admission cleared the task its entry named with
// the rest of the generation (Engine.ClearTreeGeneration), so the entry the record now
// holds names work nothing would send. The start is marked a resume task, so the outbox still
// hands no second prompt to a claim that holds its phase's task
// (record.SuperviseRequest.ResumeTask), and it sends the task enter stored, which holds the
// round's sentences already (startMarks.roundNamed). The entry it raises is of no move back: the
// promotion hands the role the phase it already stands in, and moves the issue nowhere. It names
// readmission, the re-admission of the tree that brings the member back (startMarks.readmission):
// a person's or the controller's todo, which starts the hour of the worker's failed launches over
// once; nil for a caller that brings back no re-admission's member.
//
// R9 holds this start as it holds other starts of planning through accepting. It returns held
// when the issue moved to awaiting_children without launching a worker or raising an entry.
// carriedSlot is k12's exemption whole (HoldPromotedStart): a root that came to the promotion in
// implementing, holding a slot and the hand-over mark record.QueuedRoot reads.
func (e *Engine) StartPromotedWorker(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, carriedSlot bool,
	readmission *record.Readmission) (held bool, err error) {
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return false, err
	}
	task, err := e.resumeTaskOn(ctx, tx, s, nil, pull)
	if err != nil {
		return false, err
	}
	if held, err := e.HoldPromotedStart(ctx, tx, s, role, task, pull.snapshot(), carriedSlot, readmission); err != nil || held {
		return held, err
	}
	begun := record.WaitedStart{StartTask: task, StartPull: pull.snapshot(), Readmission: readmission}
	marks := startMarks{resumeTask: true, roundNamed: true, readmission: readmission}
	if role == claim.RoleArchitect {
		// The member's own architect at accepting is no step's worker the core starts: the core
		// hands no architect's start back, and the promotion brings that architect back with the
		// member's claims (CHECK's S2 promotion note). The engine makes a promotion of it: its
		// resume task on the entry it raises (enter, started).
		entry, sent, err := e.enter(ctx, tx, &s, role, task, "", false, nil, pull)
		if err != nil {
			return false, err
		}
		return false, e.started(ctx, tx, s, role, sent, entry, marks)
	}
	return false, e.handOff(ctx, s, role, begun, marks, pull)
}

// StartCarriedAgentWaits makes, at issue's generation, the start of each task whose step waited for
// its agent at generation from, the generation a re-admitted orphan's carry copied its run from
// (admit's readmit, record.Store.CarryPlan). The carry ends such a wait, which is the workflow
// core's of the generation that opened it, and keeps none of its start on the new row; so the start
// that wait kept on the task's row at from (record.PlanTask.WaitedStart: the report and reason of
// the move, its mark, task and pull selection) is made again here, whole, for a task that still runs
// at that place, and handed to the core, which owes it at once where the step's agent is free and
// holds it on a wait of the new generation where that agent is busy. A start the issue's wait on
// its open children holds, and any start in a tree that lingers, is not made, as the hand-on of a
// waiting step makes none there.
func (e *Engine) StartCarriedAgentWaits(ctx context.Context, tx pgx.Tx, issue record.Issue, from uint64) error {
	left, err := e.store.Plan(ctx, tx, issue.Key, from)
	if err != nil || left == nil {
		return err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil || lingers {
		return err
	}
	for _, row := range left.Tasks {
		if row.State != record.TaskRunning || row.StepWait != record.StepWaitAgent {
			continue
		}
		s, err := e.scopeOf(ctx, tx, issue, row.Task)
		if err != nil {
			return err
		}
		w := s.walk
		if w.State != record.TaskRunning || w.Place != row.Place || w.Wait != record.StepWaitNone ||
			record.StartHeldByChildren(issue, s.plan, row.Task, w.placePhase()) {
			continue
		}
		if err := e.startWaited(ctx, tx, s, w.endingRole(w.placePhase()), row.WaitedStart, startMarks{}); err != nil {
			return err
		}
	}
	return nil
}
