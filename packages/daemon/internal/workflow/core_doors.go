package workflow

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// These doors carry the core's effects and supply its record reads. The adapter reaches the
// engine through its own interface, so it does not import this package.

// StartStep starts role's step of task on issue, the step the task stands at as the record holds it
// once its move is written, as a move's start does (start): the task its worker is told is composed
// from where the work stands, the report of the step that ended, handoff, the row that report
// completed (startReport), and the move's reason; the entry is raised and the run opened (enter),
// and the start is queued (started), carrying the original owed identity and its opening
// generation. from is the phase the move left and movedBack whether it went back. agentWaitSince is
// the moment the core's await_agent holds the start from where owed is that await's start
// obligation, which the start keeps its wait from (keepStart), and zero otherwise. fresh, the owe's
// Fresh (the retry of a step no run has entered asks a session of its own: the core's restartEnter),
// starts the claim in a session of its own (record.SuperviseRequest.FreshSession). It answers
// whether it started the step. An unlisted model leaves the start owed (refuseLostStart).
func (e *Engine) StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
	from phase.Phase, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
	fresh bool,
) (bool, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return false, err
	}
	if why, named, lost := s.walk.lostWork(s.walk.Place, e.cfg.Deployment); lost {
		return false, e.refuseLostStart(ctx, tx, issue, task, why, named, owed, obligationGeneration)
	}
	marks := owedStartMarks(owed, obligationGeneration)
	marks.freshSession = fresh
	return true, e.startWith(ctx, tx, s, role, record.WaitedStart{StartReport: startReport(issue, handoff, priorReportsOf(s.walk)), StartReason: reason, StepWaitFrom: from,
		StartMovedBack: movedBack, AgentWaitEffect: agentWaitEffectOf(owed), AgentWaitSince: agentWaitSince}, marks, taskPull{})
}

<<<<<<< HEAD
// StartRerunStep starts role's step of task at place again in place, the step whose pass went
// stale with the approval of the task's own pull request, while the task stands at its merge
// (INFRA-3570 S3; R13, R24: "That step runs again at the new head while the task stays at its
// merge"; LEGION 2026-12-17 23:31Z, points 1-3; the core's oweRerun, or agentAvailable's release of
// its held start): the task keeps its place and its state, and the step's run at place opens with a
// new entry, its task composed from where the work stands and reason, the words the core tells a
// stale step, with no report, since no step reported it; the start carries owed and its opening
// generation, as StartStep's does. A wait for an agent the task's row holds is the rerun's own,
// which the task at its merge holds for it (the adapter's rerunWait): the start ends it, and the
// task waits for nothing. agentWaitSince is the moment the core's await_agent holds the start from
// where owed is that await's start obligation, as StartStep's is. It answers whether it started the
// step: a step whose role or model the deployment no longer defines starts nothing
// (refuseLostStart), and its obligation stays open.
func (e *Engine) StartRerunStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, role claim.Role,
	reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
) (bool, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return false, err
	}
	if why, named, lost := s.walk.lostWork(place, e.cfg.Deployment); lost {
		return false, e.refuseLostStart(ctx, tx, issue, task, s, why, named, owed, obligationGeneration)
	}
	if s.walk.Wait == record.StepWaitAgent {
		if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, task, record.StepWaitNone, nil); err != nil {
			return false, err
		}
	}
	// The start reads the step at its own place, not the merge the task stands at. An await_agent
	// (owed names a start obligation) keeps the start on the task's row for the start after the wait
	// (keepStart), which is the rerun's wait the task's row holds.
	s.walk.Place, s.walk.Wait, s.walk.WaitSince = place, record.StepWaitNone, nil
	return true, e.startWith(ctx, tx, s, role, record.WaitedStart{StartReason: reason, StepWaitFrom: phase.Merging, AgentWaitEffect: agentWaitEffectOf(owed),
		AgentWaitSince: agentWaitSince},
		owedStartMarks(owed, obligationGeneration), taskPull{})
}

// refuseLostStart refuses the start of s's step at the place its task stands, whose role or model
// the deployment no longer defines, for why (Walk.lostWork over the engine's deployment, the lookup
// the engine's own lost-role stop reads, so the check and the start cannot disagree on which roles
// and models exist). The daemon still runs (design row 3: one dropped role must not
// stop a whole project): no start is queued and nothing is stopped or held, so the step's
// obligation stays open and the owner can give the step another role (row 2). The refusal, naming
// the role or the model and the deployment's setting, is recorded against the step's owed start
// (record.Store.RecordRefusedStart, the start error StartFailure reads), and the controller is told
// once, in a core obligation notice that names the obligation: a refusal already recorded for the
// owed start tells nothing again. A start that owes no step obligation records and tells nothing,
// and is logged.
func (e *Engine) refuseLostStart(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, s TaskScope, why, role string,
||||||| merged common ancestors
// refuseLostStart refuses the start of s's step at the place its task stands, whose role or model
// the deployment no longer defines, for why (Walk.lostWork over the engine's deployment, the lookup
// the engine's own lost-role stop reads, so the check and the start cannot disagree on which roles
// and models exist). The daemon still runs (design row 3: one dropped role must not
// stop a whole project): no start is queued and nothing is stopped or held, so the step's
// obligation stays open and the owner can give the step another role (row 2). The refusal, naming
// the role or the model and the deployment's setting, is recorded against the step's owed start
// (record.Store.RecordRefusedStart, the start error StartFailure reads), and the controller is told
// once, in a core obligation notice that names the obligation: a refusal already recorded for the
// owed start tells nothing again. A start that owes no step obligation records and tells nothing,
// and is logged.
func (e *Engine) refuseLostStart(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, s TaskScope, why, role string,
=======
// refuseLostStart leaves the obligation open: restoring the model or changing the plan lets the
// task continue without losing that start. The controller is told only when a refusal is first
// recorded against an owed step.
func (e *Engine) refuseLostStart(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, why, role string,
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	owed record.ObligationRef, obligationGeneration uint64,
) error {
	refusal := why + "; no agent starts for it until the deployment's `models` setting lists the model again, or the owner gives the step another role"
	e.logOnCommit(ctx, "workflow: a step's start is refused: the deployment no longer lists its model", "issue", issue.Key,
		"task", task, "role", role, "reason", refusal)
	if owed.Kind != obligationStepKind || owed.Episode == 0 {
		return nil
	}
	written, err := e.store.RecordRefusedStart(ctx, tx, issue.Project, issue.Key, obligationGeneration, owed.Episode, refusal)
	if err != nil || !written {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.ControllerNotice{Kind: record.CoreObligationControllerNotice, Reason: refusal, Obligation: &owed})
}

// obligationStepKind is the obligation kind of an owed task or entry (workflow.ObligationStep,
// which the adapter sets on the ref): the one obligation whose start carries an owed effect. A
// start obligation (an await for an agent) has another kind, "start".
const obligationStepKind = "step"

// owedStartMarks is the start's marks of an owed obligation. Only a step obligation's start carries
// an owed effect and its ref: its episode is the owe_task effect the outbox reads back as the task
// that reached its claim (record.SuperviseRequest validate, which requires a start's obligation to
// match its owed effect and its generation). A start obligation (an await for an agent) names no
// owed task; its start carries neither, and the core tracks that obligation in its own table. A
// zero ref carries nothing.
func owedStartMarks(owed record.ObligationRef, obligationGeneration uint64) startMarks {
	if owed.Kind != obligationStepKind || owed.Episode == 0 {
		return startMarks{}
	}
	return startMarks{owedEffect: owed.Episode, obligation: &owed, obligationGeneration: obligationGeneration}
}

// obligationStartKind is the obligation kind of an await for an agent (agent_wait.go opens it): its
// start keeps the effect's id on the task's row, the mark by which the loader reads the wait as the
// core's (workflowcore's agentWaiters).
const obligationStartKind = "start"

// agentWaitEffectOf is the id a start writes to plan_tasks.agent_wait_effect: the episode of a start
// obligation (an await for an agent), 0 for a step obligation or none. KeepWaitedStart writes it
// when the step keeps its wait, and SetStepWait clears it when the wait ends.
func agentWaitEffectOf(owed record.ObligationRef) int64 {
	if owed.Kind == obligationStartKind {
		return owed.Episode
	}
	return 0
}

// StartWaitedStep starts role's step of task id of issue, which waited for its agent, as the start
// the wait kept on the task's row, whole (record.PlanTask.WaitedStart: its report, reason, mark,
// task, pull selection and re-admission), with the marks of owed, the owe_task the workflow core
// made of that wait once the agent was free (its agent_available), and its opening generation. Only
// a step waits for its agent, so the role is the role of a step place. fresh, the held start's Fresh
// (a retry's fresh session kept through the wait), starts the claim in a session of its own.
func (e *Engine) StartWaitedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, role claim.Role, owed record.ObligationRef,
	obligationGeneration uint64, fresh bool,
) error {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	row, ok := s.plan.TaskOf(id)
	if !ok {
		return fmt.Errorf("start the waited step of task %s of %s: its plan holds no such task", id, issue.Key)
	}
	agents, _ := stepAgentsAt(s.walk)
	e.logOnCommit(ctx, "workflow: a freed agent starts the step that waited for it", "issue", issue.Key, "tree", issue.Tree, "task", id,
		"place", placeWords(s.walk.Place), "role", role, "agent", agents.name())
	marks := owedStartMarks(owed, obligationGeneration)
	marks.freshSession = fresh
	return e.startWaited(ctx, tx, s, role, row.WaitedStart, marks)
}

// StartHandedStep starts role's step of task id of issue that the engine handed the workflow core
// (CoreEvents.Start) and the core owed at once because the step's agent was free, with the marks of
// owed, that owe_task, and its opening generation: the start whole, as the engine made it in the
// fact this settle ends (handOff: its begun, its caller's marks and the pull request it selected,
// which the start reads no second time), the hand-off giveStarts gives the core on ctx.
func (e *Engine) StartHandedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, role claim.Role,
	owed record.ObligationRef, obligationGeneration uint64,
) error {
	h, ok := ctx.Value(givenStartKey{}).(handOff)
	if !ok || h.issue != issue.Key || h.task != id {
		return fmt.Errorf("start the step of task %s of %s the workflow core owed at once: no start of it is handed to the core", id, issue.Key)
	}
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	owedMarks := owedStartMarks(owed, obligationGeneration)
	marks := h.marks
	marks.owedEffect, marks.obligation, marks.obligationGeneration = owedMarks.owedEffect, owedMarks.obligation, owedMarks.obligationGeneration
	return e.startWith(ctx, tx, s, role, h.begun, marks, h.pull)
}

// TreeWaits says whether issue's tree runs nothing yet for a cause other than its linger, as its
// root stands now: its root waits in the line for the promotion that opens its tree, or another
// rule of the tree's run holds it (record.TreeRunning), or the record holds no root. A root that
// lingers is the linger's (record.TreeLingers), no wait of this.
func (e *Engine) TreeWaits(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil {
		return root == nil, err
	}
	if root.Lingers() {
		return false, nil
	}
	running, err := record.TreeRunning(ctx, e.store, tx, *root, e.cfg.Steps)
	return !running, err
}

// MergeCannotLand says whether issue's own merge can no longer land in its tree's linger (the
// engine's mergeCanLand false), read from the fact the settle follows (factRuns, its closed
// lingers; none where ctx carries no fact). The core reads it only for a merge run while the tree
// lingers, so a tree with no root or a root that does not linger answers true and reads nothing
// more.
func (e *Engine) MergeCannotLand(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil || !root.Lingers() {
		return true, err
	}
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok {
		runs = &factRuns{}
	}
	canLand, err := e.mergeCanLand(ctx, tx, runs, issue, *root)
	return !canLand, err
}

// CloseHeld says whether a merge of issue GitHub already made waits in merging rather than closing
// at the move into merging, as startMove reads it: a link of the issue's set holds its close
// (setHolds), or this process's boot has not yet taken the links of the running issues (awaitsBoot).
func (e *Engine) CloseHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil || len(holds) > 0 {
		return len(holds) > 0, err
	}
	return e.awaitsBoot(ctx, tx)
}

// TellCloseHolds tells issue's architect of each link of its set that holds the close of a merge
// already made and that no notice named yet (setHolds, tellHolds), as the take of that merge at the
// move into merging does; nothing where no link holds, the boot's wait among them.
func (e *Engine) TellCloseHolds(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return err
	}
	return e.tellHolds(ctx, tx, issue, holds)
}

// BindApproval owes the slot for the pull request the core approved. The pull request named
// by the review run can differ from the task's currently preferred pull request.
func (e *Engine) BindApproval(ctx context.Context, tx pgx.Tx, issue record.Issue, binding coreworkflow.ApprovalBinding) error {
	if binding.PullRequest <= 0 || binding.Head == "" || !e.cfg.SlotRule.OrMain().BindsPastReview {
		return nil
	}
	return e.oweSlot(ctx, tx, &issue, record.SlotBinding{Tree: issue.Tree, Generation: issue.Generation, Task: binding.Task,
		PullRequest: int(binding.PullRequest), ReviewEntry: binding.Entry, Head: binding.Head, ApprovedAt: e.now()})
}

// EnterStep moves task id of issue into place, the place the workflow core chose, whose phase is
// to, through the engine's own move (arrive, then startMove), which every mover shares: the task's
// move, the Dispatch status, the issue's write and its marks; the waits the move ends, the clear of
// the starting role's handoff, the start of the step with the sign-off mark and owed, the core's
// owe_task effect it carries out; the retro beside the merge, the news, the merge forward and the
// take of a merge already made. It enters place and no other: the move's own place is the core's.
// The end of the run the task left is the core's too (its end_step): arrive's naming of that end
// is put back as the core left it. handoff is the report of the step that ended, movedBack whether
<<<<<<< HEAD
// the move went back and reason its reason; agentWaitSince is StartStep's. The core tells the
// move's notices itself, so the move tells none. It answers whether it started the step: where the
// deployment no longer defines the role or model of the step at place, the move stands and nothing
// of the step's start runs (refuseLostStart), so its obligation stays open.
||||||| merged common ancestors
// the move went back and reason its reason; agentWaitSince is StartStep's. The core tells the move's
// notices itself, so the move tells none. It answers whether it started the step: where the
// deployment no longer defines the role or model of the step at place, the move stands and nothing
// of the step's start runs (refuseLostStart), so its obligation stays open.
=======
// the move went back and reason its reason; agentWaitSince is StartStep's. The core tells the move's
// notices itself, so the move tells none. An unlisted model leaves the move in place and the
// step's start owed (refuseLostStart).
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func (e *Engine) EnterStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, place record.TaskPlace, to phase.Phase,
	handoff record.PhaseRow, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
) (bool, error) {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return false, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return false, err
	}
	pull := startPullFrom(s, pr)
	runs, err := factRunsOf(ctx)
	if err != nil {
		return false, err
	}
	left, standing := standingStep(s)
	at := runAt{issue: issue.Key, generation: issue.Generation, place: left.place}
	named, wasNamed := runs.ends[at]
	from, _, err := e.arrive(ctx, tx, &s, coreTrigger(s.at(), handoff, movedBack), to, place, nil, handoff, pr, reason)
	if err != nil {
		return false, err
	}
	switch {
	case standing && wasNamed:
		runs.ends[at] = named
	case standing:
		delete(runs.ends, at)
	}
	if s.walk.Place != place {
		return false, fmt.Errorf("enter task %s of %s at %v: the engine's move left it at %v", id, issue.Key, place, s.walk.Place)
	}
	if why, lost, refused := s.walk.lostWork(place, e.cfg.Deployment); refused {
		return false, e.refuseLostStart(ctx, tx, issue, id, why, lost, owed, obligationGeneration)
	}
	m := owedStartMarks(owed, obligationGeneration)
	move := moveStart{into: to, role: s.walk.endingRole(to), pull: pull, owedEffect: m.owedEffect, obligation: m.obligation,
		obligationGeneration: m.obligationGeneration,
		start: record.WaitedStart{StartReport: startReport(issue, handoff, priorReportsOf(s.walk)), StartReason: withCarried(reason, runs.carried[issue.Key+"/"+id]),
			StepWaitFrom: from, StartMovedBack: movedBack, AgentWaitEffect: agentWaitEffectOf(owed), AgentWaitSince: agentWaitSince}}
	return true, e.startMove(ctx, tx, s, pr, move)
}

// TakeMergeInPlace carries the core's take after the last stale step passed again. Entering the
// merge a second time would create another merge entry and redo its opening work.
func (e *Engine) TakeMergeInPlace(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, merge coreworkflow.PullRequestKey) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	if s.walk.Place != place || !s.awaitsMerge() {
		return fmt.Errorf("take the merge of task %s of %s at %v: it stands at %v in %s", task, issue.Key, place, s.walk.Place, s.standsAt())
	}
	pr, err := e.pullRequestRow(ctx, tx, merge.Repo, int(merge.Number))
	if err != nil {
		return err
	}
	if !record.IssueMerged(pr) || pr.Issue != issue.Key {
		return fmt.Errorf("take the merge of task %s of %s: %s#%d is not recorded as a merge of the issue", task, issue.Key, merge.Repo, merge.Number)
	}
	_, err = e.takeMerge(ctx, tx, s, pr, nil)
	return err
}

// coreTrigger is the trigger of the engine's table a move the core chose names in the engine's
// journal, from the phase from the move left ("" where the caller names none) and the report
// handoff it carried: the architect's sign-off for a move out of the owner's acceptance that does
// not go back (the core's settle of sign-offs, which carries the report of the step the owner
// accepted, and its settle of attestations); else the planner's, the implementer's, the tester's
// and the reviewer's own, the architect's sign-off for the architect's report, and a step's pass or
// fail for any other role.
func coreTrigger(from phase.Phase, handoff record.PhaseRow, movedBack bool) TriggerKind {
	if from == phase.Accepting && !movedBack {
		return TriggerSignOff
	}
	switch handoff.Role {
	case claim.RolePlanner:
		return TriggerPlannerCompleted
	case claim.RoleImplementer:
		return TriggerImplementationReady
	case claim.RoleTester:
		if movedBack {
			return TriggerTesterFailed
		}
		return TriggerTesterPassed
	case claim.RoleReviewer:
		if movedBack {
			return TriggerReviewRejected
		}
		return TriggerReviewApproved
	case claim.RoleArchitect:
		if !movedBack {
			return TriggerSignOff
		}
	}
	if movedBack {
		return TriggerStepFailed
	}
	return TriggerStepPassed
}

// SendOwedEntryOfStep sends run's original entry with the exact obligation identity and opening
// generation, then applies the engine's sent-worker hold. The entry is the one the role's row
// already names, which the claim may hold already (a retry of its step, its worker lost, a report
// of an older entry), so the start is marked a resend (record.SuperviseRequest.ResendEntry) and the
// claim's given entry does not decline it (supervise's given). fresh, a retry's Fresh, starts the
// claim in a session of its own (record.SuperviseRequest.FreshSession), and reason, a retry's
// reason, is named last in the work sent (startMarks.retryReason).
func (e *Engine) SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run,
	owed record.ObligationRef, obligationGeneration uint64, fresh bool, reason string,
) error {
	s, err := e.ScopeOfStep(ctx, tx, issue, step)
	if err != nil {
		return err
	}
	marks := owedStartMarks(owed, obligationGeneration)
	marks.freshSession, marks.resend, marks.retryReason = fresh, true, reason
	if err := e.sendOwedEntry(ctx, tx, s, step.Role, run, nil, marks); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, s, step.Role, run.Claim, nil)
}

// CarryReturn carries each open defect reported in issue's generation that no change carries yet for
// task (carryReturn), which a move back out of its retro or its merge returns: the workflow core's
// carry_defects, carried before the start of the place the move reaches. The defects it carried, and
// every one an earlier return carried for task, are kept on the fact for that start's task to name
// (EnterStep, withCarried).
func (e *Engine) CarryReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	carried, err := e.carryReturn(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	if runs.carried == nil {
		runs.carried = map[string][]record.Defect{}
	}
	runs.carried[issue.Key+"/"+task] = carried
	return nil
}

// JudgeClose is the judge of issue's close (judgeClose), which the merger's completion in verifying
// asks again once the record no longer owes it.
func (e *Engine) JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.judgeClose(ctx, tx, issue)
}

// FactOpen says whether ctx carries one of the engine's facts already (OpenFact): the fact of a
// handler whose event the core applies inside it, which that fact settles.
func (e *Engine) FactOpen(ctx context.Context) bool {
	_, ok := ctx.Value(factRunsKey{}).(*factRuns)
	return ok
}

// PutTaskStanding saves the standing after a core move or a change to the task's verification wait.
// A new hold for children begins now; a task already held retains its original hold time.
func (e *Engine) PutTaskStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	stood, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if stood == nil {
		return fmt.Errorf("write the standing of task %s of %s: the record holds no such issue", task, issue.Key)
	}
	written, err := e.putScope(ctx, tx, &s)
	if err != nil {
		return err
	}
	if heldAsWritten(written) {
		return e.holdBegan(ctx, tx, issue.Key, stood.Phase)
	}
	return nil
}

// StartReady starts each task of issue's plan that waits and whose needs are done (startReady),
// once the workflow core moved task past its last step, a step of role: the start the engine's own
// move of a task past its last step makes after it (transition), on the trigger a completion of
// role's would be (coreTrigger), naming task as what made the tasks ready. An issue the move put in
// done starts nothing, since that move leaves the workflow instead.
func (e *Engine) StartReady(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) error {
	if issue.Phase == phase.Done {
		return nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	return e.startReady(ctx, tx, issue, stored, coreTrigger("", record.PhaseRow{Role: role}, false), fmt.Sprintf("task %s passed its last step", task))
}

// NameStepEnd names how the run of the step at place of issue ended, which the fact's settle, or
// the start of the next step before it (settleStart), writes (nameEnd): result, the step place the
// work returns to (nil for none), the handoff record of the completion that ended it, and the commit
// it ended at ("" for the head of the run's pull request).
// Pull is the request a review decision's commit was read from, when the decision recorded it.
func (e *Engine) NameStepEnd(ctx context.Context, issue record.Issue, place record.StepPlace, result string, returnedTo *int, report, commit string, pull *record.StepPullRequest) error {
	return e.nameEnd(ctx, issue, standing{place: place}, StepEnd{Result: StepResult(result), ReturnedTo: returnedTo, Report: report, Commit: commit, PullRequest: pull})
}

// ReportEndedStep adds report, a completion's handoff record, to the record of ref, a run of task's
// step that a move already ended (reportEndedStep).
func (e *Engine) ReportEndedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ref record.StepRef, report string) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.reportEndedStep(ctx, tx, s, ref, report)
}

// RateRetro writes the retro's rating of the plan onto the record of task's retro (rateRetro).
func (e *Engine) RateRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rating record.PlanRating) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.rateRetro(ctx, tx, s, rating)
}

// ReadMergeStateOnCommit asks GitHub's merge state of the pull request repo#number once the
// transaction on ctx commits, as a reviewer's completion whose read is owed asks it; nothing where
// the deployment reads none.
func (e *Engine) ReadMergeStateOnCommit(ctx context.Context, repo string, number int) {
	if e.cfg.ReadMergeState == nil {
		return
	}
	read := PullRequestKey{Repo: repo, Number: number}
	pg.OnCommit(ctx, func() { e.cfg.ReadMergeState(read) })
}

// LinkedPullRequests is each open linked pull request issue's roles work beside own, its own pull
// request (nil for none), as the review round reads them (issuePullRequests).
func (e *Engine) LinkedPullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) ([]record.PullRequest, error) {
	pulls, err := e.issuePullRequests(ctx, tx, issue, own)
	return pulls.scoped, err
}

// PutPullRequestReview writes the review record the workflow core keeps of the pull request
// repo#number (INFRA-3570 S3, LEGION's Q5): decision, nil for none, as the review decision it holds
// of its own, seen as the newest deciding review it consumed, and approval, nil for none, as its
// approval as the task's own. The core alone writes these; no fact handler does.
func (e *Engine) PutPullRequestReview(ctx context.Context, tx pgx.Tx, repo string, number int, seen record.ReviewOrder,
	decision *record.ReviewDecision, approval *record.Approval) error {
	pr, err := e.pullRequest(ctx, tx, repo, number)
	if err != nil || pr == nil {
		return err
	}
	pr.ReviewDecision, pr.ReviewSeen, pr.Approval = decision, seen, approval
	return e.putPullRequest(ctx, tx, *pr)
}

// HeadChecks is the line of each check run GitHub reported on pr's head (headChecks).
func (e *Engine) HeadChecks(pr record.PullRequest) string { return headChecks(pr) }

// ProvenReview is the head run proves a review read (provenReview), "" for none: the head
// reviewHistoryRow credits from before the review history to such a run.
func (e *Engine) ProvenReview(run record.Run) string { return provenReview(run) }

// TaskWorker is the claim of the worker on role's step of task on issue (taskWorkerOf): the claim of
// the task's open run of role where it is the project's, else the role's own claim.
func (e *Engine) TaskWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) (claim.Token, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return "", err
	}
	return e.taskWorkerOf(ctx, tx, s, role)
}

// ChildrenOpen is each open Dispatch child under issue that holds a phase's start (childrenOpen).
func (e *Engine) ChildrenOpen(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, error) {
	return e.childrenOpen(ctx, tx, issue, nil)
}

// AwaitChildren holds the start of start, the phase of the place the workflow core moved task id
// to, on issue's wait on its open children, as holdForChildren does after its move: the wait keeps
// the task that start would have given, built on the report of the step that ended, handoff, at
// the standing of the work there, with the start's pull request and the fact's re-admission; the
// issue is written where its tasks put it, the pod's backstops cancelled and the merge forward
// dropped as awaitChildren does (holdChildrenWait). from is the phase the move left, movedBack
// whether it went back and reason the move's own reason, which the held task names as the engine's
// held move did (holdForChildren's taskReason). cause is what the held start was for as the core
// names it (its heldCause: a move back's own notice words first, as the engine's heldCause read
// the notice the move replaced); "" names it as the engine's own move would have, reason naming a
// review's request for changes (heldCause), as the engine's own move on a rejected round named it.
// The core tells the awaiting-children notice itself, so this tells none.
func (e *Engine) AwaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, start, from phase.Phase, handoff record.PhaseRow,
	movedBack bool, reason, cause string,
) error {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	open, err := e.childrenOpen(ctx, tx, issue, nil)
	if err != nil {
		return err
	}
	pull, err := e.startPull(ctx, tx, s, startPullFrom(s, nil))
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, s, nil, pull)
	if err != nil {
		return err
	}
	var trigger TriggerKind
	if from == phase.Reviewing {
		trigger = TriggerReviewApproved
		if movedBack {
			trigger = TriggerReviewRejected
		}
	}
	return e.holdChildrenWait(ctx, tx, s, from, childrenHold{Start: start, Task: task(s.issue, at, handoff, reason), TaskPull: pull.snapshot(),
		Cause: cmp.Or(cause, heldCause(trigger, from, handoff.Role, record.Notice{}, reason)), Open: open, Summary: handoff.Summary, Verdict: handoff.Verdict,
		Readmission: readmissionIn(ctx, issue.Key)}, false)
}

// RecordPass counts the core's move of task back from from to to as a move back does (recordPass):
// the task's pass and the move's pair, unless an open merge forward of the head excuses it, and
// each deployment hook that counts it fires, unless waiting, the move's start held by an open
// child. A move back out of merging (from), the return of a task whose stale step ran again at its
// merge and failed, first ends the open retro beside the merge of the run stopped, as a return
// (endRetroBesideMerge, record.RetroEndReturn), as the engine's own move back out of merging does
// (transition): the core's every move of a task back from its place is counted here before it is
// written, whether its start then enters the step (EnterStep), waits for its agent or waits on open
// children (AwaitChildren), so no such move leaves the retro open. A return that stays in merging
// (to, a return in place, which the core counts too) leaves the merge for no step and ends nothing,
// and so does a move back (request_backward_move) that the core applies for a role
// (movedBackByRequest): it ends no retro beside the merge (the core's applyBackward), so the retro
// can still report on that run.
func (e *Engine) RecordPass(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, from, to phase.Phase, waiting bool) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	if from == phase.Merging && to != phase.Merging && !movedBackByRequest(ctx, s.issue.Key) {
		if err := e.endRetroBesideMerge(ctx, tx, s.issue, record.RetroEndReturn); err != nil {
			return err
		}
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	return e.recordPass(ctx, tx, s, from, to, pr, waiting)
}

// AttestationReport is the report of row, an attesting step's completion, as a return of its failed
// input and the late report of a rejected review tell it (attestationReport).
func (e *Engine) AttestationReport(issue record.Issue, row record.PhaseRow) string {
	return attestationReport(issue, row)
}

// Enqueue queues payload for issue now, as the engine queues each of its own rows (enqueue).
func (e *Engine) Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	return e.enqueue(ctx, tx, issue, payload)
}
