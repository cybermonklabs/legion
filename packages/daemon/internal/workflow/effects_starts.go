package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// start is startWith with no mark of its caller's.
func (e *Engine) start(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart) error {
	return e.startWith(ctx, tx, s, role, begun, startMarks{})
}

// startWith starts what a move of issue into the phase it now stands in starts, from being the
// phase the move left, with marks, its caller's beside the round's sentences every start of a step
// carries (startMarks.roundNamed). Its callers are startMove, for the transition and the release of
// a retro held for children (StartHeldRetro), and, through start with no mark, the return out of
// awaiting_children (ReturnFromChildren), the start of each ready task at its first step
// (startReady), the start again of a stopped task there (startAtFirstStep) and the hand-on of a
// freed agent (handOn), so a move into a phase starts the same things whichever makes it: a held
// accepting whose pull request merged during the wait goes back on today's path into accepting.
//
// A phase worker, role, is started on work, the task composed for it, in a start stamped with that
// phase and with the entry it raises for that role (enter), which keeps work as the task the role
// was given for that entry and answers the text the worker is sent: work with the daemon's
// decorations of a send, the base-merge sentence of a testing task of a parent and the reviewer's
// round sentences. Its start carries the mark that what it sends, the task enter stored, holds
// the round's sentences already (startMarks.roundNamed), and, from startMove alone, the mark of
// the owner's sign-off; no other, a fresh session among them: the operator's
// `legion claims retry --fresh-session` reaches a retry of a held phase (restart) and never a
// transition's start.
// begun says how the entry is raised, from the phase the move into that phase left
// (record.WaitedStart.StepWaitFrom) and whether that move was a move back (StartMovedBack), each
// the caller's, since the issue record already names the phase it moved into by the time a start
// is made, and what the task tells beside where the work stands (startTaskOf). A phase with no
// worker starts nobody.
//
// The architect's two phases (phase.RoleFor), admitted and accepting, start no worker: the
// architect is already started — admission starts a root's with its tree and a child's own starts
// with the child's first phase (StartFirstPhase). They start the step the issue stands in, which
// no worker's start begins (startStandingStep): accepting's step, and nothing for admitted, which
// runs none (stepAt). The start of the owner's acceptance tells its owner, the issue's own
// architect, the step as one owner-step with the task told composes (tellOwnersAcceptance), so
// accepting is told the whole task a worker's start is given.
//
// Every phase start of a child, the move into accepting among them, first starts the child's own
// architect again when its claim has failed (reviveArchitect). This function is the one place in
// the workflow that does this, since its six callers above are the only phase starts. Outside the
// workflow, a re-admission brings a mid-phase child's failed architect back with the member's
// other roles (admit's startMidPhaseMembers), and so does an operator's retry. A restart of a held
// phase (restart), a promoted start (StartPromotedWorker), an owed entry (SendOwedEntry) and a
// resume task each hand a role the work of a phase the issue already stands in, and the owed-entry
// sweep runs every minute, so none of them revives the architect.
//
// begun composes the start's task from where the work stands (standingPart), which start reads
// only for a worker it starts or an owner it tells: a phase that starts nobody is told no task, and
// done, which holds no place in the line of an issue's plan, has no standing to name. s is the
// scope of the started task as its caller read it, after any move of its task (moveTask), which the
// standing and the entry read in place of a read of their own: a transition reads its walk once.
//
// It is the one place a phase worker's step starts, and an agent does one step at a time: where
// the step's agent does a step of another task, or a step of another task has waited for it since
// earlier, the step waits for its agent instead (waitForAgent), and nothing of it starts: no entry
// is raised, no start is counted, no start is queued and no record of the step is written. The task
// stands at the step, and its row keeps begun whole (record.Store.KeepWaitedStart), so the start
// after the wait, which the settle makes once the agent is free (handOnAgents), raises the entry
// and tells the task this start would have, through this function again. A plan of one task never
// waits: no other task holds its agent. A run with no plan rows names no agent, and passes no
// agent's check. The start after the wait carries no mark of its caller's; the merge never waits
// for its agent (Walk.stepAt holds no step of it), so the sign-off's mark is never lost there.
//
// The start names the person's re-admission that produced it (startMarks.readmission), which
// resets each claim it reaches once: the one begun keeps
// (record.WaitedStart.Readmission) — a start that waited for its agent, the return out of
// awaiting_children of a start a re-admission's held (ReturnFromChildren), the first step of a
// task a held root's release left waiting at no act (startReady) — else the one a held root's
// release names on ctx (withReadmission), which begun then keeps through a wait for its agent, else,
// for the first step's start of a generation a re-admission opened — the move out of admitted,
// whose phase the wait keeps (record.WaitedStart.StepWaitFrom) — that re-admission
// (record.Issue.Readmitted), read when the start is made. Every other start names none.
func (e *Engine) startWith(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, begun record.WaitedStart, marks startMarks) error {
	if role == "" {
		return nil
	}
	if err := e.reviveArchitect(ctx, tx, s.issue); err != nil {
		return err
	}
	if role == claim.RoleArchitect {
		if err := e.startStandingStep(ctx, tx, s); err != nil {
			return err
		}
		return e.tellOwnersAcceptance(ctx, tx, s, func(at Standing) string { return startTaskOf(begun, s.issue, at) })
	}
	if begun.Readmission == nil {
		begun.Readmission = readmissionIn(ctx, s.issue.Key)
	}
	waits, err := e.waitForAgent(ctx, tx, &s, role)
	if err != nil {
		return err
	}
	if waits {
		return e.store.KeepWaitedStart(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, begun)
	}
	at, err := e.standingPart(ctx, tx, s, nil)
	if err != nil {
		return err
	}
	entry, sent, err := e.enter(ctx, tx, &s, role, startTaskOf(begun, s.issue, at), begun.StepWaitFrom, begun.StartMovedBack, nil)
	if err != nil {
		return err
	}
	marks.roundNamed, marks.readmission = true, begun.Readmission
	if marks.readmission == nil && begun.StepWaitFrom == phase.Admitted {
		marks.readmission = s.issue.Readmitted()
	}
	return e.started(ctx, tx, s, role, sent, entry, marks)
}

// waitForAgent says whether the step at the place of s's task waits for its agent rather than
// starts, and writes what it waits for (record.Store.SetStepWait). The step's agent is the agent of
// the step that works that place (Walk.stepAt, record.PlanStep.AgentName): none for a run with no
// plan rows, for the merge and for a step of the key owner, whose start waits for nothing. The agent
// is busy where the issue's running steps, read from the store in this transaction, since each
// start before this one in it can have changed them, give it a step of another task whose own start
// is not held by a wait on open children (agentBusyIn, on the stored issue read fresh in tx only
// when issue.ChildrenWait != nil — s.issue keeps ChildrenWait, and record.StartHeldByChildren is
// false when it is nil; an issue the record does not hold is an error — and s.plan, which every
// caller of Engine.start read fresh in tx), or where a step of another task has waited for it since
// earlier, so a freed agent goes to the step that waited longest among those that can start, by
// scanning record.Store.AgentWaiters and skipping any
// waiting step whose own start the children wait holds (record.StartHeldByChildren). The step
// a move just put at s's task's place is a running step until this start (moveTask), and it is of
// s's task, so it is no busy step. A step
// that waits keeps the moment its wait began, so its place in the line holds, and the log names the
// task and the step the agent runs, or the task whose step waits before it. A step whose agent is
// free waits for nothing: a wait it had, which the settle's hand-on of its freed agent reaches,
// ends on its task's row and on s's walk, and s's copy reads the issue's running steps again, which
// now hold it.
func (e *Engine) waitForAgent(ctx context.Context, tx pgx.Tx, s *TaskScope, role claim.Role) (bool, error) {
	issue, w := s.issue, &s.walk
	step, ok := w.stepAt(w.Place)
	agent := step.AgentName()
	if !ok || agent == "" {
		return false, nil
	}
	on := issue
	if issue.ChildrenWait != nil {
		stored, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return false, err
		}
		if stored == nil {
			return false, fmt.Errorf("read whether agent %s of %s is busy for task %s: the record holds no such issue", agent, issue.Key, w.Task)
		}
		on = *stored
	}
	running, err := e.store.RunningSteps(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	holder, busy := agentBusyIn(running, on, s.plan, agent, w.Task)
	behind := ""
	if !busy {
		waiters, err := e.store.AgentWaiters(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return false, err
		}
		for _, waiter := range waiters {
			if waiter.Agent != agent || record.StartHeldByChildren(on, s.plan, waiter.Task, waiter.Phase) {
				continue
			}
			if waiter.Task != w.Task {
				behind = waiter.Task
			}
			break
		}
	}
	if !busy && behind == "" {
		if w.Wait == record.StepWaitNone {
			return false, nil
		}
		if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, w.Task, record.StepWaitNone, nil); err != nil {
			return false, err
		}
		w.Wait, w.WaitSince = record.StepWaitNone, nil
		s.issue.Running, err = e.store.RunningSteps(ctx, tx, issue)
		return false, err
	}
	if w.Wait != record.StepWaitAgent || w.WaitSince == nil {
		since := e.now()
		if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, w.Task, record.StepWaitAgent, &since); err != nil {
			return false, err
		}
		w.Wait, w.WaitSince = record.StepWaitAgent, &since
	}
	args := []any{"issue", issue.Key, "tree", issue.Tree, "task", w.Task, "place", placeWords(w.Place), "role", role, "agent", agent}
	if busy {
		args = append(args, "runs", fmt.Sprintf("%s %d", holder.Task, holder.Place.Position))
	} else {
		args = append(args, "behind", behind)
	}
	e.logOnCommit(ctx, "workflow: a step waits for its agent", args...)
	return true, nil
}

// agentBusyIn is the step of running, the issue's running steps, that holds agent busy for a step
// of task, and whether there is one: a step agent works for another task, whose own start issue's
// wait on its open children does not hold (record.StartHeldByChildren, on issue and plan). A step
// whose start that wait holds has no start under way, so it holds its agent for no other step. It
// is the one busy rule of a step's agent: the hand-on of a freed agent (handOn) and the start of a
// step (waitForAgent) each ask it.
func agentBusyIn(running []record.RunningStep, issue record.Issue, plan *record.StoredPlan, agent claim.Agent, task string) (record.RunningStep, bool) {
	at := slices.IndexFunc(running, func(step record.RunningStep) bool {
		return step.Agent == agent && step.Task != task && !record.StartHeldByChildren(issue, plan, step.Task, step.Phase)
	})
	if at < 0 {
		return record.RunningStep{}, false
	}
	return running[at], true
}

// placeWords is place as a log line names it: `step <i>`, `retro` or `merge`.
func placeWords(place record.TaskPlace) string {
	if place.Kind == record.PlaceStep {
		return fmt.Sprintf("step %d", place.Position)
	}
	return place.Kind
}

// startStandingStep starts the step s's copy stands in on s's walk (standingStep), under the agent
// that step names (startNamedStep), and nothing where it stands in no step: the start of a step no
// phase worker's start begins, accepting's (start) and a merge GitHub has already made
// (startMove).
func (e *Engine) startStandingStep(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	step, ok := standingStep(s.walk, s.issue)
	if !ok {
		return nil
	}
	return e.startNamedStep(ctx, tx, s, step)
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
// (record.Store.RoleRuns), each admission pass of the issue among them. So the start is the plain
// one (childArchitectStart), with no phase, task, entry, slot mark or kept decisions. The read is
// stable: a failed claim stays failed until something starts it, and a start already queued with
// no phase or with the phase issue now stands in is that start (architectStartQueued) — the one
// the child's first phase start queues whatever the claim's state (gateOpened), or an earlier
// phase start's the outbox has not run yet — so no second start is queued beside it. An issue
// whose key makes no claim token has no claim to revive (ownArchitectRun).
func (e *Engine) reviveArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	run, child, err := e.ownArchitectRun(ctx, tx, issue)
	if err != nil || !child {
		return err
	}
	if run.Claim == nil || run.Claim.State != supervise.StateFailed {
		return nil
	}
	if architectStartQueued(run, issue.Phase) {
		return nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, childArchitectStart(issue)); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a child's phase start starts its failed architect again", "issue", issue.Key, "tree", issue.Tree, "phase", issue.Phase)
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

// childArchitectStart is the plain start of issue's own architect, with no phase, task, entry, slot
// mark or kept decisions: its catch-up at its launch's ready is its first instruction
// (claimReady). A child's first phase start queues it (gateOpened), and so does its next phase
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
func childArchitectStart(issue record.Issue) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.GenerationOf("start", claim.RoleArchitect),
		Readmission: issue.Readmitted()}
}

// StartPromotedWorker starts the phase worker of a mid-phase member a re-admitted tree's first run
// brings back — its promotion, or the admission pass that finds the tree running when its design
// gate opened first (admit's startMidPhaseMembers, returnMembersOfRunningTrees) — on the resume
// task of the phase it stands in (resumeTaskOn), on s, the scope of the task of the role's step
// (PromotedScope), and the entry it raises, which the start ends, for the tester of a parent, with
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
// carriedSlot is k12's exemption whole (holdPromotedStart): a root that came to the promotion in
// implementing, holding a slot and the hand-over mark record.QueuedRoot reads.
func (e *Engine) StartPromotedWorker(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, carriedSlot bool,
	readmission *record.Readmission) (held bool, err error) {
	task, err := e.resumeTaskOn(ctx, tx, s, nil)
	if err != nil {
		return false, err
	}
	if held, err := e.holdPromotedStart(ctx, tx, s, role, task, carriedSlot, readmission); err != nil || held {
		return held, err
	}
	entry, sent, err := e.enter(ctx, tx, &s, role, task, "", false, nil)
	if err != nil {
		return false, err
	}
	return false, e.started(ctx, tx, s, role, sent, entry, startMarks{resumeTask: true, roundNamed: true, readmission: readmission})
}
