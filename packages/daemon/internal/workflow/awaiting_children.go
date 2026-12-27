package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A parent starts no phase while a Dispatch child of it is open (dispatch://INFRA-3320 R9). In
// place of a start of planning, implementing, testing, reviewing or accepting of one of its tasks,
// the daemon holds that start on the parent's one wait on its open children, for that task alone,
// its owner (record.Issue.ChildrenWait, record.ChildrenWait.Owner), and keeps the start for the
// moment no open child is left. The parent stands in awaiting_children, where it holds no
// admission slot and no role of it works, once no other task of it runs; another task's work goes
// on beside the wait, under the admission it would have with no child open, and inherits nothing of
// it. This file holds the one move every door takes — the transition's guard (Engine.transition),
// the release of a hold (retryPhase), the restart of a stopped task (startAtFirstStep), the first
// step of a task that comes due while the run is under way (startReady, holdFirstStep) and the
// admission pass (StopForChildren, HoldPromotedStart) — what the move says, and the return the
// admission pass makes once no open child is left (ReturnFromChildren).

// AwaitingChildrenNoticeKind is the kind of the notice a parent's architect is told when the
// parent enters awaiting_children (awaitingChildrenNotice). It replaces the phase-finished notice
// of the start the move held, since that notice tells the architect that a phase started
// (dispatch://INFRA-3320 R10).
const AwaitingChildrenNoticeKind = record.NoticeKind("awaiting-children")

// waitingOnChildren is the refusal code of request_backward_move, sign_off and stop_task on a
// parent in awaiting_children (waitingRefusal), and of a stop of its task the daemon makes itself
// there (stopRefusal): each acts on a phase or on the task standing in one, and the parent stands
// in none (dispatch://INFRA-3320 R11).
const waitingOnChildren = "WAITING_ON_CHILDREN"

// parentWaitsLine and parentReturnsLine are the lines the engine writes once its fact commits at
// each move of a parent into awaiting_children (awaitChildren) and, where the return sends its held
// start back, at each return out of it (ReturnFromChildren).
const (
	parentWaitsLine   = "workflow: a parent waits on its open children"
	parentReturnsLine = "workflow: a parent's open children are finished, so it goes back to the step its return takes"
)

// childrenHold is one move of a parent into awaiting_children (Engine.awaitChildren): the start
// the move holds and what the move tells. Each caller fills it from what it has already read —
// the transition from the row it chose and the task it built, the release of a hold from the
// phase it restores, and the admission pass from the phase the parent stands in (StopForChildren)
// — so the one move writes the same record, the same notice and the same message whichever door
// it came through.
type childrenHold struct {
	// Start is the phase whose start the move holds, one of planning through accepting or step,
	// where a role the issue's plan defines works (record.OpenChildHolds).
	Start phase.Phase
	// Task is the task that start gives its worker, which the return carries
	// (record.ChildrenWait.Task): the task a transition built, a retry's, or the task the run of
	// the role's entry keeps as the one its worker was given (entryWork), whether its start is
	// written and not delivered or its worker is in the middle of that phase. Each is kept as
	// it was composed, with none of the daemon's decorations of a send, the base-merge sentence
	// and the reviewer's round sentences (task, record.RunEntry.Given). The return starts it
	// where the start goes back as it was held, and builds a task of its own where a held testing,
	// reviewing or accepting comes back as the first step of the walk after the implementer's
	// (ReturnFromChildren); the start decorates either once (start).
	Task     string
	TaskPull record.PullRequestSnapshot
	// Cause is what the start was for: the reason the notice the move replaces carried — a worker's
	// own move back with its words — or else the completion, review, retry or stop that raised it
	// (heldCause). The move adds the open children to it for the held start's reason
	// (childrenWaitReason).
	Cause string
	// Open is each open Dispatch child of the parent, with the status that holds it and the issue
	// above it a blocked_by link of its own names (record.OpenChild, Engine.childrenOpen). A move
	// names at least one.
	Open []record.OpenChild
	// Summary and Verdict are the worker's summary and the tester's verdict the replaced
	// phase-finished notice carried, and empty where it carried none.
	Summary, Verdict string
	// Ended is the role whose phase the move ends and that is told so on the topic of the agent
	// that worked that phase (record.PhaseEnded, its Claim): the worker the admission pass stops in
	// the middle of its phase, and "" for a move the transition's guard holds.
	Ended claim.Role
	// EndedClaim is the claim of the agent that worked Ended's phase, read once by the admission
	// pass's stop before anything of the move is written (StopForChildren, taskWorkerOf: the claim
	// of the stopped task's open run), and named by both rows of that move where it is not Ended's
	// own token (record.SuperviseClaimNamed): the retirement of its task and its phase-ended
	// message. A row resolved when it runs would reach whichever agent a later run of the role's
	// step names by then. It is "" where Ended is "".
	EndedClaim claim.Token
	// Readmission is the person's re-admission the held start would have named, which the wait
	// keeps (record.ChildrenWait.Readmission) and the return's start
	// names (ReturnFromChildren, start), nil for none: a held root's
	// release names its todo (retryPhase, startAtFirstStep, and a move of a review round the release
	// settled, holdForChildren, each reading withReadmission), a re-admitted tree's member brought
	// back names the tree's (HoldPromotedStart), a task's first step names what its start would
	// have (holdFirstStep), and the admission pass's stop names the one its queued start named
	// (StopForChildren, queuedReadmission).
	Readmission *record.Readmission
}

// awaitChildren holds the start hold names of the task of s, its owner, on the issue's one wait on
// its open children, and is the one move into that wait: the transition's guard, the release of a
// hold, the restart of a stopped task at its first step (startAtFirstStep), the first step of a
// task that comes due (holdFirstStep) and the admission pass all write it here. s's walk is where
// the caller holds its task, after any move of it (moveTask): each door has read it already, so
// the move reads it no second time. In one transaction it
//
//   - writes the held start — its owner, the stored task of s (TaskScope.taskID), its phase, its
//     task, its reason naming the open children, the moment the wait began and the keys of those
//     children, which the return reads for the ones that merged (record.ChildrenWait) — and the
//     moment of the move, which outlives the wait (record.Issue.ChildrenWaitedAt, which the workflow core reads),
//     through the one writer of the wait (record.Issue.SetChildrenWait);
//   - writes the status of where the issue's tasks then put it (tasksStanding, derivedStanding):
//     in_progress for awaiting_children, where the owner waits and no other task runs, and the
//     status of another task's work where it runs, which the issue keeps (Engine.status writes
//     only a status the record does not show): the parent's work is under way in its children.
//     Where that write would replace a status that accepts the parent
//     (record.AcceptedStatus, retro), it first ends every step of another root that waits on the
//     parent's approval request (endsAcceptedBases);
//   - writes the issue once there (putScopeAt), the owner standing at the place of the held start:
//     the transition's guard (holdForChildren), the restart of a stopped task (startAtFirstStep)
//     and the first step of a task that comes due (holdFirstStep) move the task there, and the
//     release of a hold and the admission pass hold the start of the phase the task already stands
//     at. The wait holds the start of its owner alone, so the return sends that one start
//     (ReturnFromChildren);
//   - marks the issue moved, since this is a phase write (the rule in dispatchIssue);
//   - where the issue then stands in awaiting_children, cancels every open backstop of the
//     parent's pod, since no role of it has a phase for one to wake it into (R11), where the engine
//     holds the pod tables (Config.Pods); another task's work that runs keeps its backstops;
//   - drops the merge forward the record holds on the pull request of each task of the issue where
//     it then stands in awaiting_children, and on the owner's alone where another task runs
//     (clearMergeForward, clearMergeForwardWhere), as a move into implementing drops its task's, so
//     every queued message of them finishes undelivered (MergeForwardAt) and wakes no role of the
//     waiting work (R11);
//   - tells the parent's architect once (awaitingChildrenNotice), in place of the phase-finished
//     notice the start would have sent (R10);
//   - tells the role whose phase the move ends, where there is one, that its phase ended
//     and no task of it follows (record.PhaseEnded into awaiting_children);
//   - and, where the merge forward it drops on the pull request of s's task, the task whose start
//     the wait holds and whose worker the move ends, is the open ask of the head
//     (record.OpenMergeForward: not landed, on a pull request that is open) and the implementer was
//     not told it is no longer its work (record.MergeForward.Withdrawn), tells the role it was asked of
//     (record.MergeForward.Asked, the implementer for an ask that names none) of it, named with
//     its head and its base, and of what to do with a merge of it begun or not (R10): in the
//     phase-ended message where the phase the move ends is that role's, and otherwise in one role
//     message on that role's topic (record.DroppedMergeForward.RoleMessageBody), addressed as
//     mergeForward addresses its ask: the recorded worker of that task's run. When the stopped
//     worker holds that same claim, only the role message names the dropped merge forward.
//     Otherwise its phase-ended message also tells it not to write in the shared workspace.
//
// A released role gets nothing of that role message, which the outbox ends with no publish and no
// wake as it ends every role message to a released role (the daemon's outbox.roleMessage).
//
// A task that stands in awaiting_children already (from) is left as it stands and nothing is sent
// again: its start is the one the wait holds. No door passes one — each moves a task standing in
// planning through accepting, except startAtFirstStep, whose task stands in the phase its stopped
// task's hold is from (its from), the retro or the merge among them, and holdFirstStep, whose task
// waiting for its first step stands at admitted, and the admission pass's next look at a parent
// that waits adds any child newly open under it to the wait's children (KeepWaitChildren) and moves
// nothing — so that test is a defensive one. The issue keeps one wait, for one task: while it waits,
// an open child holds the start of no other task of it (childrenHoldingStart), so no door reaches
// here for another task, and a move that would hold another task's start on the wait refuses before
// anything of it is written, as a move of a scope that names no stored task does. A move of the
// owner that finds its own wait standing writes it again as it stands, its start, task, reason,
// moment and the moment the parent began to wait among it, with each child the move names added. It
// writes no count: a move back counted before the call counts what it counts today (recordPass),
// and the move itself counts nothing more (R10).
//
// s is the scope of the task whose start the wait holds, its walk where the task stands for the
// wait (the place of the held start), and from the phase the task stood in before the move that
// the wait takes the place of; the issue is written where its tasks put it, in awaiting_children
// over that start unless another task runs (putScopeAt, which reads the wait set on s's issue).
//
// The admission pass (internal/admit) reaches it through StopForChildren for a parent in
// accepting, an undelivered start or a worker in the middle of a phase, and through
// HoldPromotedStart for a re-admitted member or a handed-over root whose worker has not started.
// A root still waiting for promotion keeps todo: only promotion writes it in_progress.
func (e *Engine) awaitChildren(ctx context.Context, tx pgx.Tx, s TaskScope, from phase.Phase, hold childrenHold) error {
	return e.holdChildrenWait(ctx, tx, s, from, hold, true)
}

// holdChildrenWait makes awaitChildren's writes, in its order, and queues the architect's notice
// (awaitingChildrenNotice) only where tells: the workflow core's move into awaiting_children tells
// that notice itself.
func (e *Engine) holdChildrenWait(ctx context.Context, tx pgx.Tx, s TaskScope, from phase.Phase, hold childrenHold, tells bool) error {
	issue, w := s.issue, s.walk
	if from == phase.AwaitingChildren {
		return nil
	}
	if !record.OpenChildHolds(hold.Start) || hold.Task == "" || hold.Cause == "" || len(hold.Open) == 0 {
		return fmt.Errorf("a move of %s into awaiting_children holds a start of planning through accepting or of step with its task and its cause, for an open child; this one holds %q with a task of %d bytes, cause %q and %d open children",
			issue.Key, hold.Start, len(hold.Task), hold.Cause, len(hold.Open))
	}
	if s.taskID == (record.TaskID{}) {
		return fmt.Errorf("a move of %s into awaiting_children holds the start of %s of task %s, which names no stored task: a wait holds the start of a task of the issue's plan", issue.Key, hold.Start, w.Task)
	}
	now := e.now()
	reason := childrenWaitReason(issue.Key, hold)
	wait := record.ChildrenWait{Owner: s.taskID, Start: hold.Start, Task: hold.Task, TaskPull: hold.TaskPull,
		Reason: reason, Since: now, Readmission: hold.Readmission}
	if held := s.issue.ChildrenWait; held != nil {
		if held.Owner != s.taskID {
			return fmt.Errorf("a move of task %s of %s into awaiting_children holds the start of %s, while the issue's wait holds the start of task %s: one wait holds the start of one task",
				w.Task, issue.Key, hold.Start, held.Owner)
		}
		wait = *held
	}
	wait.Children = addOpenChildren(slices.Clip(wait.Children), hold.Open)
	s.issue.SetChildrenWait(&wait)
	at, heldAt, stored, err := e.tasksStanding(ctx, tx, s)
	if err != nil {
		return err
	}
	waits := at == phase.AwaitingChildren
	writeStatus := true
	if issue.Status == "todo" && issue.HandedOver && claim.IsTreeRoot(issue.Key, issue.Tree) {
		// A wait does not open a queued root's tree or take it out of the admission line.
		// Use the same promotion rule that prevents a run from opening before promotion.
		writeStatus, err = e.generationStarted(ctx, tx, issue, nil)
		if err != nil {
			return err
		}
	}
	if status := PhaseStatus(at); status != "" && writeStatus {
		if err := e.endsAcceptedBases(ctx, tx, issue, status); err != nil {
			return err
		}
		if err := e.status(ctx, tx, issue, status, ""); err != nil {
			return err
		}
		s.issue.Status = status
	}
	if writeStatus {
		_, err = e.putScopeAt(ctx, tx, &s, at, heldAt, stored)
	} else {
		// putScopeAt would write the new phase's status too; this root's promotion owns it.
		s.issue, err = e.putStanding(ctx, tx, s.issue, at, heldAt)
	}
	if err != nil {
		return err
	}
	issue = s.issue
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
		return err
	}
	if waits && e.cfg.Pods != nil {
		if err := e.cfg.Pods.CancelPodBackstops(ctx, tx, issue.Key); err != nil {
			return err
		}
	}
	// Nothing asks again during the wait (no merge forward stands in awaiting_children, which is on
	// no task's line, classify.MergeForwardStands), and the return asks for none: a conflict still
	// there fails the tester's merge with the base, and the implementer merges forward once GitHub
	// reads the pull request CONFLICTING (R10). The merge forward the clear drops on the pull
	// request of s's task, the one its run names, ended or not, and before any run its first row
	// (ownAmong), is named to the role it was asked of where it was the open ask of the head
	// (record.OpenMergeForward) and not withdrawn, as withdrawnBy reads it: the implementer for an
	// ask made before merging, and the merger for one made in merging that a move back out of
	// merging left in the record. The phase the issue stands in does not decide it, as it decides
	// record.MergeForwardOwedAt, since a merger moved back may still be at work on it. The clear
	// drops the ask of every pull request of s's task (pullRequestTask). Where the issue waits, the
	// asks the clear drops on the pull requests of the other tasks are named to nobody: their queued
	// rows end undelivered, as every row of a waiting parent's does. Where another task runs, its
	// pull request keeps its ask.
	owned := s.pullRequestTask()
	cleared, err := e.clearMergeForwardWhere(ctx, tx, issue.Key, func(pr record.PullRequest) bool { return waits || pr.Task == owned })
	if err != nil {
		return err
	}
	var dropped *record.DroppedMergeForward
	before, err := e.ownAmong(ctx, tx, s, cleared)
	if err != nil {
		return err
	}
	if before != nil {
		if asked, open := record.OpenMergeForward(*before); open && !asked.Withdrawn {
			dropped = &record.DroppedMergeForward{Head: asked.Head, Base: asked.Base, Role: asked.Asked()}
		}
	}
	e.logOnCommit(ctx, parentWaitsLine, "issue", issue.Key, "tree", issue.Tree,
		"from", from, "holds", hold.Start, "children", openChildNames(hold.Open))
	if tells {
		if err := e.notice(ctx, tx, issue.Key, awaitingChildrenNotice(issue.Key, from, hold, w.childrenReturn(hold.Start))); err != nil {
			return err
		}
	}
	// The role the dropped merge forward was asked of is told at its task's planned step, or its
	// last recorded task row if the plan removed that place (mergeForwardAskedWorkerOf). oneAgent
	// is whether that claim is the claim whose phase the move ends (hold.EndedClaim, the agent of
	// the ended step of s's task), one agent on both steps as the steps of one key make it, so that
	// agent is told the dropped merge forward by the role message alone, and its phase-ended
	// message tells it to commit and push what it has, as to a worker no
	// merge forward was asked of: the other form would tell it to write nothing because the role
	// asked, itself, may be merging.
	oneAgent := false
	if dropped != nil && hold.Ended != dropped.Role {
		to := roleRecipient{issue: issue.Key, role: dropped.Role, row: issue.Key}
		if to.worker, err = e.mergeForwardAskedWorkerOf(ctx, tx, s, dropped.Role); err != nil {
			return err
		}
		addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{to}, nil, nil)
		if err != nil {
			return err
		}
		for _, to := range addressed {
			if err := e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: dropped.RoleMessageBody(issue.Key)}); err != nil {
				return err
			}
			oneAgent = oneAgent || (hold.EndedClaim != "" && to.token == hold.EndedClaim)
		}
	}
	if hold.Ended == "" {
		return nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, hold.Ended, hold.EndedClaim)
	if err != nil {
		return err
	}
	ended := record.PhaseEnded{Role: hold.Ended, Claim: named, From: from, To: phase.AwaitingChildren, Reason: reason, MergeForward: dropped}
	if oneAgent {
		ended.MergeForward = nil
	}
	return e.enqueue(ctx, tx, issue.Key, ended)
}

// addOpenChildren is children with the key of each of open it does not hold yet appended, in
// open's order: the children a wait is on once each open child under its parent holds it
// (awaitChildren, KeepWaitChildren). It appends to children, so each caller hands it a slice of its
// own.
func addOpenChildren(children []string, open []record.OpenChild) []string {
	for _, child := range open {
		if !slices.Contains(children, child.Key) {
			children = append(children, child.Key)
		}
	}
	return children
}

// endsAcceptedBases ends, before awaitChildren's status write to status, every step of another
// root that waits, closed, on a request of issue (endPendingOn), where that write is the daemon's
// own overwrite of a status that accepts issue: Engine.status queues it only for a status the
// record does not show, and its write lands only while Dispatch still shows the record's status
// (record.StatusWrite.ObservedStatus), here retro (record.AcceptedStatus). The authority is what the
// store shows now under the fact lock (record.BasisAcceptance), never that status alone, and the
// end names it as the pending-basis seed's read would (ancestorLeft). An event no session made, of
// issue, while the copy of Dispatch shows it in retro ends these waits in its own transaction,
// before any move that event makes reaches here (readBasisOnCue's endPendingOnLeave); this ends
// every wait still standing at this write, whichever door the move came by (the boot's release of
// a held parent among them), since a seed left to end it can run after this write lands and read
// issue in_progress, the same status it read before the acceptance, and the wait would then
// outlive the acceptance. The move still enters awaiting_children and writes in_progress (R11); a
// write from any other status ends nothing here, and its waits are left to the seed's read.
func (e *Engine) endsAcceptedBases(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	if status == issue.Status || !record.AcceptedStatus(issue.Status) {
		return nil
	}
	why, _, err := record.BasisAcceptance(ctx, e.store, tx, issue.Key)
	if err != nil || why == "" {
		return err
	}
	return e.endPendingOn(ctx, tx, issue.Key, ancestorLeft(issue.Key, why, "", true))
}

// childrenHolding is the open Dispatch children of issue that hold its start of to (R9's guard),
// stored being the plan of its run (childrenHoldingStart), none where the rule does not reach that
// start. It reaches a start of planning through accepting out of from, the phase the moved task
// stands in before the move (TaskScope.at), where from is one of those phases
// (record.OpenChildHolds), on a pull request that has not merged as the issue's own merge, so it
// leaves out the first phase (from admitted), a role's move back from retro or merging, and the
// sign-off into retro. The open children are read whatever the tree's design gate stands at
// (childrenOpen).
func (e *Engine) childrenHolding(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, from, to phase.Phase, pr *record.PullRequest) ([]record.OpenChild, error) {
	if !record.OpenChildHolds(from) {
		return nil, nil
	}
	return e.childrenHoldingStart(ctx, tx, issue, stored, to, pr)
}

// childrenHoldingStart is R9's guard on a start of to whatever issue stands in: the open Dispatch
// children of issue that hold it, none where to is no phase of planning through accepting or the
// pull request has merged. A merge into another issue's branch
// (record.PullRequest.MergedIntoIssueBase) is no merge of the issue, so its children hold the start
// as an unmerged issue's do. The guard of a move between phases reads it after the phase the issue
// leaves (childrenHolding); a start of a task's step reads it alone (childrenHoldingTaskStart),
// since that start is raised whatever place the task stood at.
//
// An open child binds no task of its parent, so the guard holds the start of a parent of one task
// alone (unboundChildrenHold: stored, the plan of the issue's run, holds one task, the default task
// or a plan's one task, or none): that task is the one the child can be work of, and its start
// becomes the wait's owner (awaitChildren). A plan of several tasks has its starts held by no open
// child: every task of it queues, joins and starts as it would with no child open. An issue that
// already waits holds the start of its owner alone, which starts nothing while it waits, so the
// guard holds no other start of it: a task a later version of the plan adds, or one whose needs end
// later, inherits nothing of the wait.
func (e *Engine) childrenHoldingStart(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, to phase.Phase,
	pr *record.PullRequest) ([]record.OpenChild, error) {
	if !record.OpenChildHolds(to) || record.IssueMerged(pr) || issue.WaitsOnChildren() || !unboundChildrenHold(stored) {
		return nil, nil
	}
	return e.childrenOpen(ctx, tx, issue, nil)
}

// unboundChildrenHold says whether an open Dispatch child of a parent, which binds no task of it,
// holds the starts of the tasks of stored, the plan of the parent's run: a plan of one task, the
// default task of a run whose owner gave no plan or the one task its owner's plan holds, and a run
// with no plan rows. A plan of two or more tasks is held by no unbound child.
func unboundChildrenHold(stored *record.StoredPlan) bool {
	return stored == nil || len(stored.Tasks) <= 1
}

// childrenHoldingTaskStart reads the open Dispatch children that hold a start of this task at to,
// and this task's pull request. A merged pull request holds no start.
func (e *Engine) childrenHoldingTaskStart(ctx context.Context, tx pgx.Tx, s TaskScope, to phase.Phase) ([]record.OpenChild, *record.PullRequest, error) {
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil {
		return nil, nil, err
	}
	open, err := e.childrenHoldingStart(ctx, tx, s.issue, s.plan, to, pr)
	return open, pr, err
}

// childrenHoldingSamePhaseStart is R9's guard on a start of the phase this task stands in, which a
// retry of a held phase (retryPhase) and the promotion of a re-admitted tree's mid-phase worker
// (HoldPromotedStart) each make: the open Dispatch children of the issue that hold it
// (childrenHoldingTaskStart), none where the role of that step stands on an entry R9 exempts
// (samePhaseExempt). The pull request is that of s's task, read whole, which it answers too: the
// retry composes its task from it, reads its review round on it and hands it to the move a settled
// round makes (settleRound, transition), whether or not children hold the start.
func (e *Engine) childrenHoldingSamePhaseStart(ctx context.Context, tx pgx.Tx, s TaskScope) ([]record.OpenChild, *record.PullRequest, error) {
	open, pr, err := e.childrenHoldingTaskStart(ctx, tx, s, s.at())
	if err != nil || len(open) == 0 {
		return nil, pr, err
	}
	if _, exempt, err := e.samePhaseExempt(ctx, tx, s); err != nil || exempt {
		return nil, pr, err
	}
	return open, pr, nil
}

// samePhaseExempt says whether R9 leaves alone a start of the step s's task stands in that open
// children would hold, because the role of that step stands on an entry a move out of retro or
// merging raised (record.Run.AcceptedEntry), and answers the run of that role's entry, read on s's
// walk (entryRunOn). The role is that of the step at s's task's place (Walk.endingRole: the step at
// the task's place on a task with plan rows, the phase's role on an issue with none), not the role
// the phase alone names, the first step at that phase on the task's line, which at step, where
// every role of the issue's plan runs, can be an earlier step's.
func (e *Engine) samePhaseExempt(ctx context.Context, tx pgx.Tx, s TaskScope) (record.Run, bool, error) {
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.at()))
	if err != nil {
		return record.Run{}, false, err
	}
	return entry, entry.AcceptedEntry(), nil
}

// holdForChildren moves the task of s to awaiting_children in place of the start of to that
// trigger's row of s's walk chose for it (awaitChildren). The move first names the end of the step
// the task stood in as the move would have (nameMoveEnd): the parent's wait is what follows the
// step, not how it ended. The task then moves to place, the place of the move's row (moveTask), as
// a move into to moves it, and stands there through the wait, which the issue's write holds it to
// (putScope). The hold keeps the task the start would have given its worker, built as transition
// builds one (task) on the task standing in to, at the standing of the work there (standingPart),
// as it was composed, with none of the decorations the start would have added, which the return's
// start adds once after the words naming the return and children that merged. A rebuilt testing
// task carries the implementer's handoff and the return's reason (taskReported). The release of a
// hold (retryPhase) holds the task the same way. The notice carries what noticeFor would have
// carried, with ended, the role whose step the move ends.
func (e *Engine) holdForChildren(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, to phase.Phase,
	place record.TaskPlace, handoff record.PhaseRow, pr *record.PullRequest, reason string, open []record.OpenChild, ended claim.Role,
	disclosure ...string,
) error {
	issue, from := s.issue, s.at()
	if err := e.nameMoveEnd(ctx, s, trigger, placeNamed(place, to), handoff); err != nil {
		return err
	}
	replaced := noticeFor(trigger, issue, from, to, handoff, reason, ended)
	moved := s
	if err := e.moveTask(ctx, tx, &moved, to, place, record.TaskRunning); err != nil {
		return err
	}
	pull, err := e.startPull(ctx, tx, moved, startPullFrom(s, pr))
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, moved, nil, pull)
	if err != nil {
		return err
	}
	// The wait is written on the issue as the move found it, its task where the move put it.
	waiting := s
	waiting.walk = moved.walk
	report := startReport(moved.issue, handoff, at.reports)
	taskReason := reason
	if len(disclosure) > 0 && disclosure[0] != "" {
		taskReason = strings.TrimSpace(reason + "\n\n" + disclosure[0])
	}
	return e.awaitChildren(ctx, tx, waiting, from, childrenHold{Start: to, Task: taskReported(moved.issue, at, report, taskReason), TaskPull: pull.snapshot(),
		Cause: heldCause(trigger, from, ended, replaced, reason), Open: open,
		Summary: replaced.Summary, Verdict: replaced.Verdict, Readmission: readmissionIn(ctx, issue.Key)})
}

// heldCause is what a start the transition's guard held was for (childrenHold.Cause): the reason
// the notice the move replaces carried — a worker's own move back, with the phase it asked for, the
// role and its words (noticeFor) — and otherwise the completion or the review that raised the
// start, with the review's own words where it asked for changes.
func heldCause(trigger TriggerKind, from phase.Phase, ended claim.Role, replaced record.Notice, reason string) string {
	switch {
	case replaced.Reason != "":
		return replaced.Reason
	case trigger == TriggerReviewApproved:
		return "a review approved the head"
	case trigger == TriggerReviewRejected && reason != "":
		return "a review asked for changes: " + reason
	case trigger == TriggerReviewRejected:
		return "a review asked for changes"
	}
	return fmt.Sprintf("the %s completed %s", ended, from)
}

// childrenWaitReason is the reason the held start keeps (record.ChildrenWait.Reason) and the
// phase-ended message carries: what the start was for, and the open children that held it.
func childrenWaitReason(parent string, hold childrenHold) string {
	return fmt.Sprintf("%s, while these Dispatch children of %s were open: %s", hold.Cause, parent, openChildNames(hold.Open))
}

// openChildNames names each open child with the status Dispatch shows it in, as the sign-off's
// refusal and the children-first notice name them: "LEGION-209 (todo), LEGION-210 (backlog)".
func openChildNames(open []record.OpenChild) string {
	named := make([]string, len(open))
	for i, child := range open {
		named[i] = fmt.Sprintf("%s (%s)", child.Key, child.Status)
	}
	return strings.Join(named, ", ")
}

// awaitingChildrenNotice is what the parent's architect is told when the parent moves out of from
// into awaiting_children (awaitChildren): the parent, the start it holds and what that start was
// for, each open child with its Dispatch status, each child whose own blocked_by link names an
// issue above it on its parent chain (ChildCycleReason), since that wait never ends by itself,
// what ends the wait, and the step the return goes to where that is another place than the held
// start's (returnClause over returns), each start named by its place (waitStart.named). returns is
// the held start at its place on the walk of the issue's run and the start the return takes it to
// where the pull request has not merged (Walk.childrenReturn of hold.Start: the first step after
// the implementer's, Walk.returnPlace), each with the role of its step. It carries the summary and
// the verdict the phase-finished notice it replaces carried, and the phase the parent left. The
// architect's levers are the children: the notice names no move of a child under another started
// issue, which would make that issue wait too (dispatch://INFRA-3320 R11).
func awaitingChildrenNotice(parent string, from phase.Phase, hold childrenHold, returns childrenReturn) record.Notice {
	reason := fmt.Sprintf("%s is in awaiting_children, holding the start of %s: %s. No phase of %s starts while Dispatch shows an open child under it: %s.",
		parent, returns.Held.named(), hold.Cause, parent, openChildNames(hold.Open)) + childCycleSentences(hold.Open)
	back := returnClause(returns)
	reason += fmt.Sprintf(" The wait ends when no child under %[1]s is open: each one released and run until it leaves the workflow, closed, moved to icebox, or moved out from under %[1]s to an issue outside its tree or to no parent."+
		" Then %[1]s goes back to the start it held by itself%[4]s, on a task that names each child that merged during the wait; the return asks for no forward merge, and each testing round of %[1]s runs on its head merged with the tip of the pull request's base branch."+
		" It holds no admission slot while it waits, and request_backward_move, sign_off and stop_task on it are refused (%[2]s)."+
		" %[3]s",
		parent, waitingOnChildren, childrenLeave, back)
	return record.Notice{Kind: AwaitingChildrenNoticeKind, Role: claim.RoleArchitect, Phase: from, Summary: hold.Summary, Verdict: hold.Verdict, Reason: reason}
}

// StopForChildren is the admission pass's move of a started parent that an open Dispatch child
// now holds (dispatch://INFRA-3320 R9), through the one move into awaiting_children
// (awaitChildren), and answers whether it moved the parent. open is the parent's open children as
// the pass judged them (record.LineFacts.StartedParentWaits), and owed the starts the parent owes
// its workers that no lane holds (its own rows of record.LineFacts.OwedRows). The pass meets three
// cases no transition raises:
//
//   - a parent in accepting, where no worker runs: it holds accepting, with the task that start
//     is given (task, over the report the acceptance accepts, acceptedReport, as the sign-off
//     reads it);
//   - a parent whose start is written and not yet delivered — a start of the phase it stands in,
//     owed its worker at its own generation: it holds that start with the task the run of the
//     role's entry keeps as the one its worker was given (entryWork),
//     which each start of that entry the daemon writes is composed from — the transition's raise
//     of the entry and a retry of it each write it there first, the send of the entry to a claim
//     behind it sends the text that raise stored, and a resume task sent at no entry names none of
//     the entry's work — and no role is told, since none has been given that phase;
//   - a parent whose worker is in the middle of its phase: it holds that phase with the task that
//     same run keeps (entryWork) — after the architect's retry or the operator's restart, the
//     retry's own, and otherwise the work the entry was raised with — whether or not the turn
//     that took that task has ended, and that worker is told on its own topic that its phase
//     ended (childrenHold.Ended, record.PhaseEnded), which wakes a pod the idle rule released.
//
// Each of those tasks is held as it was composed, before the daemon decorated its send with the
// base-merge sentence of a testing task of a parent and the reviewer's round sentences: the run of
// the entry keeps the task that way (record.RunEntry.Given), a fact of the record rather than a
// reading of the task's text, and the return's start decorates the task it gives once (start). A
// run that keeps no such task of the issue's generation, as a run the store's upgrade filled, has
// entryWork say what is held for it.
//
// Every start the parent owes is finished in the same transaction (Store.FinishOutbox), so none
// delivers later: the wait keeps its start on the record (record.ChildrenWait), and the return
// writes a start of its own from the moment the wait ended (ReturnFromChildren). The phase stops
// at this pass, and the slot it held is the pass's own release to free, since awaiting_children
// keeps none (record.PhaseKeepsSlot). Where a start of the stopped role's phase is still queued,
// the person's re-admission it names (queuedReadmission) is the held start's, which the return's
// start names in its place, so a held root's release whose child opened before the outbox ran its
// start launches its worker at the return without waiting out the hour.
//
// A parent standing anywhere else is left as it stands, by the phase check that opens this
// function (record.OpenChildHolds): held, whose release is a start the guard in retryPhase reads,
// retro, merging, admitted, and awaiting_children itself, so that a second pass sends nothing
// again. So is a parent that waits on its children already, wherever another task's work puts it:
// its wait holds the start of its one owner (record.ChildrenWait.Owner), and no other task's work
// is stopped for it (childrenHoldingStart). So is a parent whose pull request has merged, whose
// worker R9 leaves unmessaged, but for a merge into another issue's branch
// (record.PullRequest.MergedIntoIssueBase), no merge of the parent, which stops it as an unmerged
// parent is stopped.
//
// So is a parent whose phase's role stands on an entry a move out of retro or merging raised
// (record.RunEntry.From, record.Run.AcceptedEntry): a role's move back after the daemon accepted the
// issue, the implementer's out of retro or the merger's out of merging. R9 holds only the starts
// each from a phase before retro, and the transition's guard leaves that move's start alone
// (childrenHolding), so the pass leaves it too, whether that start is still written and not
// delivered or its worker is in the middle of the phase it gave. The exemption is that entry's
// alone: the parent's next start, out of that phase, is a start from a phase before retro, and the
// transition's guard holds it while a child is open.
//
// The worker the move stops has the task its claim holds for the stopped phase retired, in this
// transaction (a `retire_task` row, record.SuperviseRequest, which the outbox runs through
// supervise.Machine.RetireStoppedTask), bounded by the run and by the entry the phase stood on,
// so the return's own start, on an entry of its own, is never taken. While the parent waits,
// every send of a pending delivery drops such a task already (supervise's check of the run the
// delivery is of, record.Store.StepStands: the wait ended that run, and no run of the held start
// is open), but the return puts the issue back in that same phase at the same run, where a task
// held back all the wait would pass that question again and reach the worker before the return's
// start has its slot.
func (e *Engine) StopForChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, open []record.OpenChild, owed []record.OwedStart) (bool, error) {
	if !record.OpenChildHolds(issue.Phase) || len(open) == 0 || issue.WaitsOnChildren() {
		return false, nil
	}
	// The task whose step the stop holds is the one that stands where the issue stands
	// (standingScope), and the phase, the pull request, the entry R9's exemption reads and the role
	// whose step the stop ends are that task's: the phase it stands at (TaskScope.at), its pull
	// request's row alone, the one the run of the place it stands at names, an ended run's too,
	// and before any run its own among each task's (scopePullRequestRow), the issue's own for a plan
	// of one task and a run with no plan rows, the entry of its step's role (samePhaseExempt), and
	// that role (Walk.endingRole), which the undelivered start, the retirement, the stopped worker's
	// claim and the phase-ended message each name. The first step that runs at the issue's phase
	// (record.Issue.RunningAt) can be another task's, held, which the scope passes over.
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	// An open child binds no task, so it stops the work of a parent of one task alone
	// (unboundChildrenHold): a task of a plan of several runs on whatever child is open.
	stands := s.at()
	if !record.OpenChildHolds(stands) || !unboundChildrenHold(s.plan) {
		return false, nil
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return false, err
	}
	if record.IssueMerged(pr) {
		return false, nil
	}
	entry, exempt, err := e.samePhaseExempt(ctx, tx, s)
	if err != nil || exempt {
		return false, err
	}
	role := s.walk.endingRole(stands)
	w := s.walk
	hold := childrenHold{Start: stands, Open: open}
	if stands == phase.Accepting {
		pull, err := e.startPull(ctx, tx, s, startPullFrom(s, pr))
		if err != nil {
			return false, err
		}
		at, err := e.standingPart(ctx, tx, s, nil, pull)
		if err != nil {
			return false, err
		}
		report, stepBefore, err := e.acceptedReport(ctx, tx, issue, w)
		if err != nil {
			return false, err
		}
		hold.Cause = "the head the step before accepting passed waited in accepting for the architect's sign-off"
		if !stepBefore {
			hold.Cause = "the task, whose first step is accepting, waited in accepting for the architect's sign-off"
			if w.PullRequestWork {
				hold.Cause = "the pull request waited in accepting for the architect's sign-off"
			}
		}
		hold.Task = task(issue, at, report, "")
		hold.TaskPull = pull.snapshot()
	} else {
		if hold.Task, hold.TaskPull, err = e.entryWork(ctx, tx, s, entry); err != nil {
			return false, err
		}
		var worker claim.Token
		if recordsSteps(issue) {
			if worker, err = e.taskWorkerOf(ctx, tx, s, role); err != nil {
				return false, err
			}
		}
		if hold.Readmission, err = e.queuedReadmission(ctx, tx, s, role, worker); err != nil {
			return false, err
		}
		if undeliveredStart(issue, stands, role, owed) {
			hold.Cause = fmt.Sprintf("its start of %s was written and had not reached the %s", stands, role)
		} else {
			// The stopped worker is read once, before anything of the move is written, and both rows
			// of the move name it where it is not the role's own token (record.SuperviseClaimNamed,
			// EndedClaim): this retirement and the phase-ended message, since a row naming none
			// reaches that token. The worker is the claim of the open run of the stopped task that
			// the role works (taskWorkerOf). An issue whose key names no claim has no worker token
			// (recordsSteps), and both rows name none.
			var named claim.Token
			if recordsSteps(issue) {
				project, err := claim.ProjectToken(issue.Project)
				if err != nil {
					return false, err
				}
				if named, err = record.SuperviseClaimNamed(project, issue.Key, role, worker); err != nil {
					return false, err
				}
			}
			hold.Cause, hold.Ended, hold.EndedClaim = fmt.Sprintf("the admission pass stopped the %s's %s phase", role, stands), role, worker
			if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "retire_task", Tree: issue.Tree, Role: role, Claim: named,
				Generation: issue.Generation, Phase: stands, Entry: entry.Entry.Entry}); err != nil {
				return false, err
			}
		}
	}
	for _, start := range owed {
		if err := e.store.FinishOutbox(ctx, tx, start.ID, start.LeaseToken); err != nil {
			return false, fmt.Errorf("finish the start of %s's %s before its wait on its children: %w", issue.Key, start.Role, err)
		}
		if err := e.OwedStartFinished(ctx, tx, start); err != nil {
			return false, err
		}
	}
	return true, e.awaitChildren(ctx, tx, s, stands, hold)
}

// StopPromotedWorker moves issue to awaiting_children through the admission pass's stop
// (StopForChildren), owed being its owed starts, where open Dispatch children hold the phase it
// stands in (childrenHoldingStart, on the plan of its run), and otherwise changes nothing. It
// answers whether it moved the issue.
func (e *Engine) StopPromotedWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, owed []record.OwedStart) (bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	open, err := e.childrenHoldingStart(ctx, tx, issue, stored, issue.Phase, nil)
	if err != nil {
		return false, err
	}
	return e.StopForChildren(ctx, tx, issue, open, owed)
}

// queuedReadmission is the person's re-admission that the newest queued start of s's role for
// the phase s's task stands at names (record.SuperviseRequest.Readmission), nil for none or where
// the issue's key makes no claim token (recordsSteps): the start the admission pass's stop holds
// for open children (StopForChildren), which keeps the re-admission for the return's start. worker
// is the claim of that task's open run the role works (taskWorkerOf), read by the caller before
// anything of the move is written. The start was queued under that claim (started's
// taskWorkerNamed), so the held start of a second agent of the role keeps its re-admission too.
// A start the outbox ran is no longer queued, and the claim took its re-admission when it ran.
func (e *Engine) queuedReadmission(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, worker claim.Token) (*record.Readmission, error) {
	issue := s.issue
	if !recordsSteps(issue) {
		return nil, nil
	}
	run, err := e.store.RoleRun(ctx, tx, worker, issue, role)
	if err != nil {
		return nil, err
	}
	at := s.at()
	var readmission *record.Readmission
	for _, queued := range run.Queued {
		if startActs(queued, 0, at) && queued.Request.Readmission != nil {
			readmission = queued.Request.Readmission
		}
	}
	return readmission, nil
}

// HoldPromotedStart is R9's guard on a phase worker's start at promotion, the first pass that
// finds its re-admitted tree running, or the hand-over of a parent whose old wait ended with its
// generation. It returns true when it holds task without a launch, a new entry, a retirement or a
// phase-ended message. Besides the merged pull request and accepted-entry exemptions
// (childrenHoldingSamePhaseStart), carriedSlot
// exempts the start: it is k12's exemption of "a root handed over from another tree carrying its
// slot in `implementing` (`record.QueuedRoot`)".
func (e *Engine) HoldPromotedStart(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, task string, pull record.PullRequestSnapshot, carriedSlot bool,
	readmission *record.Readmission) (bool, error) {
	if carriedSlot {
		return false, nil
	}
	issue, at := s.issue, s.at()
	open, _, err := e.childrenHoldingSamePhaseStart(ctx, tx, s)
	if err != nil || len(open) == 0 {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: a re-admitted tree's first run holds a member's phase for its open Dispatch children", "issue", issue.Key,
		"tree", issue.Tree, "phase", at, "role", role, "children", openChildNames(open))
	return true, e.awaitChildren(ctx, tx, s, at, childrenHold{Start: at, Task: task, TaskPull: pull, Open: open,
		Cause: fmt.Sprintf("the re-admitted tree's first run brought the %s's %s phase back", role, at), Readmission: readmission})
}

// undeliveredStart says whether owed holds a start of at, the phase issue's task stands in, that
// it owes role, the worker of the step the stop holds (StopForChildren), at its own generation: a
// start written and not yet delivered, which StopForChildren finishes undelivered with every start
// the parent owes, names in the held start's cause, and tells no worker of. The held task is the
// one the run of the role's entry keeps (entryWork), as for a phase stopped in its middle, and
// never the start row's own.
func undeliveredStart(issue record.Issue, at phase.Phase, role claim.Role, owed []record.OwedStart) bool {
	for _, start := range owed {
		if start.Phase == at && start.Generation == issue.Generation && start.Role == role {
			return true
		}
	}
	return false
}

// ReturnFromChildren takes issue back from awaiting_children (dispatch://INFRA-3320 R12), with
// nobody acting: issue is a parent in awaiting_children under which no open Dispatch child stands
// any longer. An issue in any other phase, or one that holds no start, is left as it stands.
//
//   - A held start of planning or implementing starts that phase, with the task the start held,
<<<<<<< HEAD
//     which carries the reason its transition wrote. A held start of testing, reviewing or
//     accepting starts the first step of the issue's walk after the implementer's, which stands
//     at or before the held start (Walk.returnPlace): testing on today's line, and reviewing on
//     a walk of an implementer, a reviewer and the owner's acceptance, since no round before the
//     wait ran on a base that carries the children's merges. That step's worker, read on its
//     task's walk at the place the return moved it to (Walk.endingRole), gets a task of its own that
//     carries the Handoff line of the implementer's last handoff and names the held start and its
//     reason (returnTask).
//   - A return onto a step whose role the engine's deployment no longer defines (Walk.lostAt)
||||||| merged common ancestors
//     which carries the reason its transition wrote. A held start of testing, reviewing or
//     accepting starts the first step of the issue's walk after the implementer's, which stands
//     at or before the held start (record.ReturnStep): testing on today's line, and reviewing on
//     a walk of an implementer, a reviewer and the owner's acceptance, since no round before the
//     wait ran on a base that carries the children's merges. That step's worker, read on its
//     task's walk at the place the return moved it to (Walk.endingRole), gets a task of its own that
//     carries the Handoff line of the implementer's last handoff and names the held start and its
//     reason (returnTask).
//   - A return onto a step whose role the engine's deployment no longer defines (Walk.lostAt)
=======
//     which carries the reason its transition wrote. A held start of testing, reviewing, step or
//     accepting starts the step of the issue's walk right after the last step of the type
//     implementation at or before the held start's place (Walk.returnPlace): testing on today's
//     line, and reviewing on a walk of an implementer, a reviewer and the owner's acceptance, since
//     no round after that step ran on a base that carries the children's merges; a held step of
//     that type starts itself. That step's worker, read on its task's walk at the place the return
//     moved it to (Walk.endingRole), gets a task of its own that carries the Handoff line of the
//     implementer's last handoff and names the held start and its reason (returnTask).
//   - A return onto a step whose role's model the engine's deployment no longer lists (Walk.lostAt)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
//     starts no role: the task moves to that step as the return moves it (goBack). The return
//     then writes the issue once, as for every return, where its tasks put it with that task at
//     step, and writes the status of that phase once. After that write, the task stops at step
//     as stop_task stops it, naming the step and the role (stopLostRole), on its scope read again
//     (scopeAgain). Where no other task of the issue runs, the stop holds the issue from step and
//     keeps the status the return wrote; where another task runs, the issue stands where its tasks
//     then put it, as after every stop_task. The task's owner is told once. Only a rebuilt return
//     lands on such a step: a step that runs as a phase of its own is one of Legion's own roles,
//     and a role of an issue's plan runs as step. Nothing below
//     is made for that task (childrenBack.stopped): no task is built, no handoff cleared and no
//     start sent, and a return that starts no task queues no news.
//   - Each task it starts names every child of the wait (record.ChildrenWait.Children) that
//     merged during it, with its pull request (mergedChildren). The task is composed here, and
//     its start decorates it once, as every start into a phase does (start, enter): a testing
//     task of a parent ends with the base-merge sentence (withBaseMergeRun), and a reviewer's
//     with the sentences of its round, which name the entry the return raises
//     (namingTheReviewRound); the held task carries neither (childrenHold.Task). No task asks for
//     a forward merge: the tester's merge with the base finds a conflict that is still there, and
//     the implementer merges forward once GitHub reads the pull request CONFLICTING (R10).
//   - A parent whose pull request merged during the wait goes back to the very start it held, on
//     the task it held, and keeps today's path for a merged pull request from there: the return
//     starts what a move into that phase starts (start). A merge into another issue's branch
//     (record.PullRequest.MergedIntoIssueBase) is no merge of the parent, which comes back as an
//     unmerged parent does. A held accepting goes back to accepting, where no worker starts: a
//     child's own architect whose claim failed is started again (reviveArchitect), as at every
//     phase start of a child, and the accepting step starts under the architect that owns the
//     issue, so the sign_off ends its run. Its architect learns of an issue entering accepting
//     from the notice of the move that took it there, which the wait's own notice replaced, so
//     the return tells it once, under the wait's kind (AwaitingChildrenNoticeKind), that the
//     issue waits on its sign_off. A held accepting on a walk with no step between the
//     implementer's and the owner's acceptance comes back to accepting whatever its pull request
//     did, and is told the same way.
//   - The start raises a new phase entry (enter, through start), not a resend of the entry the
//     wait stopped (restart), and marks it as a move back's out of awaiting_children
//     (record.RunEntry.MovedBack, record.RunEntry.From): the return asks for the
//     phase's work to be done again now that the children's work is in, so the workflow core
//     refuses a completion of an entry from before the wait whatever head it names, the head the
//     record holds among them (HANDOFF_STALE_ENTRY), and one of a phase the issue has left. The
//     starting role's handoff is cleared, as a transition clears it (clearHandoff).
//   - The held start goes with the wait, its owner with it (record.Issue.ChildrenWait), and the
//     moment of the last wait stays (record.Issue.ChildrenWaitedAt), which the workflow core reads
//     after the return.
//   - The return sends the issue's one held start to its owner alone, the task the wait names
//     (record.ChildrenWait.Owner, ownerStart), on that task's own canonical place, role, claim and
//     task text, as above and to its own task's agent (start names that task as its plan task),
//     whatever the plan's count of tasks. A start that goes back as itself carries the task the
//     wait keeps, which the owner's held start composed for that task; a rebuilt start is built for
//     the owner (returnTask). No other task is started here, one at the same phase among them: its
//     step runs on, or it starts by its own rule. A wait whose owner the plan at the issue's
//     generation does not hold, or holds standing elsewhere than in the wait, is refused before
//     anything is written, and no other task takes its start. The issue is written once, where its
//     tasks put it, with no wait, and Dispatch is written the status of that phase once
//     (tasksStanding), never the status of the phase the owner goes back to where its other tasks
//     put the issue elsewhere.
//   - News of the approved design reaches the return as it reaches every move into a phase. The
//     start the return makes carries what its holder is owed when the start runs, as every
//     entry's start does (the daemon's start executor), so the held task is sent with that news
//     once and the merged children's sentence and the base-merge sentence once each: the held task
//     carries none of the three (record.RunEntry.Given). A task of news alone that the holder has
//     not taken gives way to that start, since it raises an entry (supervise's queue). The return
//     then queues the reconcile of the tree's news where the move leaves the holder owed news
//     (queueMovedNews), as a transition does, so news whose change set no start could carry yet
//     is sent once the reconcile has recorded it. While the parent waits it is owed nothing
//     (record.UntoldAwaitingChildren).
//
// It counts nothing — no pass, no pair, no round — and does not wait for the design gate, which
// holds no phase already under way. The start goes through the one writer of a phase worker's
// start (start, StartOrOwe), and the parent holds no admission slot, since awaiting_children
// keeps none: a start of planning through reviewing therefore waits in the line for one, among the
// issues whose work came back, from the moment this return wrote it (record.Waiting, OwedStart),
// or there as a waiting issue while a blocked_by link still holds the parent
// (record.LineWaitingOnIssue), ordered by that same moment.
func (e *Engine) ReturnFromChildren(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !issue.WaitsOnChildren() {
		return nil
	}
	c, err := e.ownerStart(ctx, tx, issue)
	if err != nil {
		return err
	}
	if err := e.goBack(ctx, tx, &c); err != nil {
		return err
	}
	// The issue is written once, after the owner is moved back: where its tasks put it
	// (putScopeAt), with the one status of the phase they put it in (tasksStanding, read once for
	// both), so Dispatch is written that status alone, and none of the phase the owner goes back to
	// where the tasks put the issue elsewhere. For a parent of one task that phase is the one the
	// task goes back to.
	back := &c.back
	at, hold, stored, err := e.tasksStanding(ctx, tx, *back)
	if err != nil {
		return err
	}
	status := PhaseStatus(at)
	if err := e.status(ctx, tx, issue, status, ""); err != nil {
		return err
	}
	if status != "" {
		back.issue.Status = status
	}
	if _, err := e.putScopeAt(ctx, tx, back, at, hold, stored); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
	// A return onto a step whose role's model the deployment no longer lists stops the owner there only
	// now, after the one write of the issue, on its scope read again (scopeAgain), so the status
	// above is written once.
	if c.stopped {
		s, err := e.scopeAgain(ctx, tx, c.back)
		if err != nil {
			return err
		}
		return e.stopLostRole(ctx, tx, s, c.lost, stepStopped)
	}
	e.logOnCommit(ctx, parentReturnsLine, "issue", issue.Key,
		"tree", issue.Tree, "task", c.back.walk.Task, "held", c.held.Start, "to", c.back.workPhase(), "merged", c.prMerged())
	if err := e.clearHandoff(ctx, tx, c.back.issue, c.back.walk, c.role); err != nil {
		return err
	}
	// The return sends the held bytes with their saved selection. A wait for the agent keeps
	// both, including an unknown selection for work composed before snapshots existed.
	begun := record.WaitedStart{StartTask: c.work, StartPull: c.pull.snapshot(),
		StepWaitFrom: phase.AwaitingChildren, StartMovedBack: true, Readmission: c.held.Readmission}
	if c.back.walk.joins() {
		begun.StartReport, begun.StartReason = c.report, c.reason
	}
	if err := e.start(ctx, tx, c.back, c.role, begun, c.pull); err != nil {
		return err
	}
	if err := e.queueMovedNews(ctx, tx, back.issue); err != nil {
		return err
	}
	if c.starts {
		return nil
	}
	why := "its pull request merged during the wait"
	if !c.prMerged() {
		why = fmt.Sprintf("its walk holds no step between the implementer's and %s", c.back.workPhase())
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: AwaitingChildrenNoticeKind, Role: claim.RoleArchitect, Phase: phase.AwaitingChildren,
		Reason: fmt.Sprintf("%s left awaiting_children: no Dispatch child of it is open now, and %s, so it is back in %s with no forward merge. It waits on your sign_off, as an issue in %s does.",
			issue.Key, why, c.back.workPhase(), c.back.workPhase())})
}

// childrenBack is the start the return out of awaiting_children sends (ReturnFromChildren): back,
// the scope of the wait's owner, and held, the wait that start was held on (ownerStart); then,
// once the task is taken back (goBack), back moved where the return takes it, the role the return
// starts there and the task it gives that role, with the report and reason for joined starts;
// whether it starts a worker (starts); the task's pull request and its saved selection; and whether
// it instead stopped at a lost role, at lost.
type childrenBack struct {
	back            TaskScope
	held            record.ChildrenWait
	role            claim.Role
	work            string
	report, reason  string
	pr              *record.PullRequest
	pull            taskPull
	lost            record.TaskPlace
	starts, stopped bool
}

// prMerged says whether the pull request of c's task, as the return read it (pr), merged during
// the wait. A merge into another issue's branch is no merge of the parent.
func (c childrenBack) prMerged() bool {
	return record.IssueMerged(c.pr)
}

// ownerStart is the start issue's wait on its open Dispatch children holds
// (record.Issue.ChildrenWait) on the scope of its owner (record.ChildrenWait.Owner), the task of
// the plan at the issue's generation whose stored identity the wait names and which stands in the
// wait (record.Issue.WaitHolds), which the return out of awaiting_children sends
// (ReturnFromChildren); its pull request is read by the return (goBack). The owner alone holds the
// start: no other task, one at the same phase or of the same name at another generation among
// them, takes it. A wait whose plan holds no such owner, a plan gone or the task removed or moved
// elsewhere, is refused, naming the owner, before the return writes anything: the return guesses
// no task, and nothing changes until the record is mended.
func (e *Engine) ownerStart(ctx context.Context, tx pgx.Tx, issue record.Issue) (childrenBack, error) {
	wait := *issue.ChildrenWait
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return childrenBack{}, err
	}
	s, ok := scopeOn(issue, stored, wait.Owner.String())
	if !ok || s.taskID != wait.Owner || s.at() != phase.AwaitingChildren {
		return childrenBack{}, fmt.Errorf("return %s from awaiting_children: its wait holds the start of %s of task %s at generation %d, and its plan at generation %d holds no such task waiting there; nothing is written, and no other task takes that start",
			issue.Key, wait.Start, wait.Owner, wait.Owner.Generation(), issue.Generation)
	}
	return childrenBack{back: s, held: wait}, nil
}

// goBack takes the task of c back from awaiting_children to where the return takes the start c
// holds (ReturnFromChildren), and composes what the return starts there. It moves the task and
// fills in its pull request, role and task, or marks a step no role may start, one of a role the
// plan defines on a model the deployment no longer lists (childrenBack.lost). It writes no status and stops no task: ReturnFromChildren writes the
// issue and its status once, and then stops that task (stopLostRole).
func (e *Engine) goBack(ctx context.Context, tx pgx.Tx, c *childrenBack) error {
	s, held := c.back, c.held
	// The historical pull request still judges the held work's merge. The saved selection
	// decides the new start, while unknown work keeps the preceding release's branch lookup.
	var err error
	if c.pr, err = e.scopePullRequestRow(ctx, tx, s); err != nil {
		return err
	}
	w := s.walk
	back := s
	back.issue.SetChildrenWait(nil)
	returns := w.childrenReturn(held.Start)
	rebuilt := !c.prMerged() && returns.Past
	to := held.Start
	// The run's task goes where the return goes, as a move into that phase moves it: an issue with
	// plan rows stood at the place of the held start through the wait (awaitChildren), and a return
	// to an earlier step moves it to the place of that step (Walk.childrenReturn). A walk with plan
	// rows whose task stands at no place of the held start refuses the return (noPlaceOfStart),
	// which would otherwise read the miss as the place of a task at no act.
	place, found := w.placeIn(held.Start)
	if !found && w.Stored {
		return w.noPlaceOfStart(s.issue.Key, held.Start)
	}
	if rebuilt {
		place, to = returns.Back.Place, returns.Back.At
	}
	if err := e.moveTask(ctx, tx, &back, to, place, record.TaskRunning); err != nil {
		return err
	}
	// A return onto the step of a role whose model the deployment no longer lists starts no role: the task
	// stays at that step, where the return moved it, and c is marked stopped there. The task is not
	// stopped here: a stop writes the issue, and a later task can still hold its start. The return
	// writes the issue once, then stops the task (ReturnFromChildren).
	if lost, ok := back.walk.lostAt(place, e.cfg.Deployment); ok {
		c.back, c.stopped, c.lost = back, true, lost
		return nil
	}
	// The role the return starts is read on the walk moveTask moved: the role the step at the task's
	// place names (Walk.endingRole), so a step of the task is never read as another task's step at
	// the same phase.
	role := back.walk.endingRole(back.workPhase())
	starts := role != "" && role != claim.RoleArchitect
	// The owner's acceptance starts no worker, and its owner is told it with the whole task the
	// agent of the step would get, as a worker's start is given its own (start,
	// tellOwnersAcceptance): the held task, which holdForChildren built for the place of the
	// acceptance, with the children that merged during the wait.
	tells := back.workPhase() == phase.Accepting
	work := ""
	if starts || tells {
		if c.pull, err = e.savedPull(ctx, tx, back, held.TaskPull); err != nil {
			return err
		}
		at, err := e.standingPart(ctx, tx, back, nil, c.pull)
		if err != nil {
			return err
		}
		if work, c.report, c.reason, err = e.returnTask(ctx, tx, held, back.issue, back.walk, at, returns, rebuilt); err != nil {
			return err
		}
	}
	c.back, c.role, c.work, c.starts = back, role, work, starts
	return nil
}

// returnTask composes the return's task before the start decorates it. A rebuilt return uses the
// implementation report and the task-specific standing; other returns retain the held task.
func (e *Engine) returnTask(ctx context.Context, tx pgx.Tx, held record.ChildrenWait, back record.Issue, w Walk, at Standing,
	returns childrenReturn, rebuilt bool,
) (work, report, reason string, err error) {
	merged, err := e.mergedChildren(ctx, tx, back.Key, held.Children)
	if err != nil {
		return "", "", "", err
	}
	if !rebuilt && !w.joins() {
		work = held.Task
		if merged != "" {
			work += " " + merged + "."
		}
		return work, "", "", nil
	}
	implementer, err := e.phaseRowOn(ctx, tx, back, w, claim.RoleImplementer)
	if err != nil {
		return "", "", "", err
	}
	report = startReport(back, implementer, at.reports)
	if !rebuilt {
		work = held.Task
		reason = fmt.Sprintf("%s goes back from awaiting_children now that no Dispatch child of it is open, to the start of %s it held. The held start was for this: %s",
			back.Key, returns.Held.named(), held.Reason)
		if merged != "" {
			work += " " + merged + "."
			reason += ". " + merged
		}
		return work, report, reason, nil
	}
	ran := "tested its head"
	if at.phase != phase.Testing {
		ran = "ran"
	}
	reason = fmt.Sprintf("%s goes back from awaiting_children now that no Dispatch child of it is open, and starts %s, since no round before the wait %s on a base that carries its children's merges. The held start of %s was for this: %s",
		back.Key, returnStarts(returns), ran, returns.Held.named(), held.Reason)
	if merged != "" {
		reason += ". " + merged
	}
	return taskReported(back, at, report, reason), report, reason, nil
}

// mergedChildren names each of children, the children a wait of parent was on
// (record.ChildrenWait.Children), whose record stands at done with its pull request recorded
// merged, each with that pull request, in the order the wait recorded them: the words with which a
// task the return starts names the children that merged during the wait, "" where none did. A
// child the daemon holds no record of, one that left the workflow another way, one whose pull
// request did not merge and one whose pull request merged into another issue's branch
// (record.PullRequest.MergedIntoIssueBase), which is no merge of the child, is no child that merged.
func (e *Engine) mergedChildren(ctx context.Context, tx pgx.Tx, parent string, children []string) (string, error) {
	if len(children) == 0 {
		return "", nil
	}
	records, err := e.store.IssuesOf(ctx, tx, e.cfg.Project, children)
	if err != nil {
		return "", err
	}
	var done []string
	for _, child := range records {
		if child.Phase == phase.Done {
			done = append(done, child.Key)
		}
	}
	if len(done) == 0 {
		return "", nil
	}
	prs, err := e.store.PullRequestsOf(ctx, tx, done)
	if err != nil {
		return "", err
	}
	var named []string
	for _, key := range children {
		if pr, ok := prs[key]; ok && record.IssueMerged(&pr) {
			named = append(named, fmt.Sprintf("%s (pull request %s)", key, prName(pr.Repo, pr.Number)))
		}
	}
	if len(named) == 0 {
		return "", nil
	}
	return fmt.Sprintf("These Dispatch children of %s merged during the wait: %s", parent, strings.Join(named, ", ")), nil
}

// KeepWaitChildren adds to the children issue's wait was on (record.ChildrenWait.Children) each of
// open, the children the admission pass finds open under it while it waits (admit's
// childrenWaits), in awaiting_children or beside another task's work, that the list does not hold
// yet: a child filed or released under the parent during the wait holds the wait as one the move
// named does, and the return names each of them that merged (ReturnFromChildren). The wait keeps
// its owner. It answers whether it wrote. It moves nothing and marks no movement, since the parent
// stays where it stands.
func (e *Engine) KeepWaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, open []record.OpenChild) (bool, error) {
	if !issue.WaitsOnChildren() {
		return false, nil
	}
	wait := *issue.ChildrenWait
	wait.Children = addOpenChildren(slices.Clip(wait.Children), open)
	if len(wait.Children) == len(issue.ChildrenWait.Children) {
		return false, nil
	}
	issue.SetChildrenWait(&wait)
	return true, e.WriteIssue(ctx, tx, issue)
}

// waitingRefusal refuses act — stop_task (actStopTask) — of requester on issue, which stands in
// awaiting_children (the sign-off's and the move back's are the workflow core's) (WAITING_ON_CHILDREN,
// dispatch://INFRA-3320 R11): it acts on a phase or on the task standing in one, and the parent
// stands in none, so it writes nothing. The reason names the open children as the daemon reads them
// now, the start the parent holds and where the return takes it on w, the walk of its run, which
// the caller has read (goesBack). To the architect, whose stop this is, it ends with the
// architect's levers, which are the children, the sentence on a status not taken yet and the rules
// for ending a child (record.StatusNotTakenYet, record.EndChildRule), as every refusal over
// children still in the workflow does; to any other requester it names the architect that acts on
// them. The move back's refusal says the same in the workflow core's words (its
// waitingRefusalWords). A parent whose last open child has gone since the last admission pass is
// told that the next pass brings it back.
func (e *Engine) waitingRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, act architectAct, requester claim.Role) (intake.Result, error) {
	open, err := e.childrenOpen(ctx, tx, issue, nil)
	if err != nil {
		return intake.Result{}, err
	}
	held := phase.Phase("")
	if issue.ChildrenWait != nil {
		held = issue.ChildrenWait.Start
	}
	returns := w.childrenReturn(held)
	back := goesBack(returns)
	if len(open) == 0 {
		return refused(waitingOnChildren, fmt.Sprintf("%s waits in awaiting_children, holding the start of %s, and no Dispatch child of it is open now: at the next admission pass it %s. It stands in no phase that %s acts on, so this %s changed nothing",
			issue.Key, returns.Held.named(), back, act, act)), nil
	}
	var ending string
	if requester == claim.RoleArchitect {
		ending = fmt.Sprintf("Act on the children: release one that should run, or move one out from under %s to an issue outside its tree or to no parent. %s %s",
			issue.Key, otherProjectChild, endChildWords)
	} else {
		ending = fmt.Sprintf("The architect of %s acts on its children; tell it what you found.", issue.Key)
	}
	return refused(waitingOnChildren, fmt.Sprintf("%[1]s waits in awaiting_children on these open Dispatch children of it: %[2]s. It stands in no phase that %[3]s acts on, so this %[3]s changed nothing; once no child under it is open, %[1]s %[4]s. %[5]s",
		issue.Key, openChildNames(open), act, back, ending)), nil
}

// returnPlace is where the return out of awaiting_children takes a start held at start
// (ReturnFromChildren), on w, the walk of the issue's run, whose task stood at the held start's
// place through the wait (awaitChildren): the place it starts, the phase that place runs as, and
// whether the held start comes back past the implementation (record.ReturnsPastImplementing). A
// held testing, reviewing, step or accepting comes back as the step right after the last step of
// the type implementation at or before its place (coreworkflow.ImplementationBefore, read
// backward), since every round after that step ran on a base without the children's merges; that
// step can be the held start's own. The core's texts of the wait read the same rule
// (childrenReturnPlace). A held step of that type, a held start with no such step before it, as a
// first acceptance before the implementation, and every other held start come back at their own
// place. A walk that holds no place of start answers the zero place and start itself: a walk with
// no plan rows moves no task (moveTask), and the return of a walk with plan rows whose task stands
// at no place of start is refused before it asks (noPlaceOfStart).
func (w Walk) returnPlace(start phase.Phase) (record.TaskPlace, phase.Phase, bool) {
	held, ok := w.placeIn(start)
	if !ok || !record.ReturnsPastImplementing(start) || held.Kind != record.PlaceStep {
		return held, start, false
	}
	implemented := coreworkflow.ImplementationBefore(min(held.Position, len(w.Steps)), true, func(place int) bool {
		return w.Steps[place-1].Type == plan.TypeImplementation
	})
	if implemented == 0 || implemented == held.Position {
		return held, start, false
	}
	return placeAt(w.Line, implemented), w.steps()[implemented], true
}

// noPlaceOfStart is the error that refuses the return out of awaiting_children of w's task, the
// task of issue key on a walk with plan rows, to start, where the task stands at no place of start
// (Walk.placeIn): its line holds no such phase, or the task stands at a place that runs as another.
func (w Walk) noPlaceOfStart(key string, start phase.Phase) error {
	if _, onLine := w.PlaceOf(start); !onLine {
		return fmt.Errorf("move task %s of %s to %s: its line %v holds no such phase", w.Task, key, start, w.Line)
	}
	return fmt.Errorf("move task %s of %s to %s: it stands at %+v of its line %v, which runs as %q", w.Task, key, start, w.Place, w.Line,
		record.PhaseAt(w.Line, w.Place, record.TaskRunning))
}

// waitStart is one start a wait on children names: the place of the issue's task it runs at on
// the walk of the issue's run, the phase that place runs as, and at step the role of the step there
// (startAt).
type waitStart struct {
	Place record.TaskPlace
	At    phase.Phase
	Role  claim.Role
}

// named is how the texts of a wait on children name s: by the phase it runs as, and at step, where
// every role the issue's plan defines runs as the one phase, by the role of its step ("the
// checker's step"), which the phase alone does not name.
func (s waitStart) named() string {
	if s.At == phase.Step && s.Role != "" {
		return fmt.Sprintf("the %s's step", s.Role)
	}
	return string(s.At)
}

// childrenReturn is the start a wait on children holds (Held) and the start the return out of
// awaiting_children takes it to where the pull request has not merged (Back), with Past, whether
// the held start comes back past the implementation (returnPlace): Walk.childrenReturn. The
// move's notice (awaitingChildrenNotice), the refusals over the wait (goesBack) and the return's
// task (returnTask) each say where the return goes by it.
type childrenReturn struct {
	Held, Back waitStart
	Past       bool
}

// moves is whether the return takes the held start to another place than its own. It compares the
// two places and not the phases they run as, since several steps of a task can run as step: the
// linter's step 3 of `implementer checker linter` comes back as the checker's step 2.
func (r childrenReturn) moves() bool {
	return r.Held.Place != r.Back.Place
}

// childrenReturn is the start held at start on w, where the issue's task stands through the wait
// (placeIn), and where the return takes it (returnPlace), each with the role of its step where that
// step runs as step (startAt). A walk with no plan rows names no role, since none of its places
// runs as step.
func (w Walk) childrenReturn(start phase.Phase) childrenReturn {
	held, _ := w.placeIn(start)
	back, returned, past := w.returnPlace(start)
	return childrenReturn{Held: w.startAt(held, start), Back: w.startAt(back, returned), Past: past}
}

// startAt is the start at place on w, which runs as at (childrenReturn). At step its role is the
// role of w's step at place, a role the issue's plan defines, by which the texts of the wait name it
// (waitStart.named); every other start names none, since the texts name it by its phase. It reads
// the step's own role (record.StepRoleAt) and no phase's worker, so it answers no role for a phase
// the architect works.
func (w Walk) startAt(place record.TaskPlace, at phase.Phase) waitStart {
	start := waitStart{Place: place, At: at}
	if at == phase.Step {
		start.Role = record.StepRoleAt(w.Steps, place)
	}
	return start
}

// returnClause is what the move's notice says of where the return takes the held start of r: the
// start it goes back as where that is another place than the held start's, and "" where it goes
// back to the held start itself (awaitingChildrenNotice).
func returnClause(r childrenReturn) string {
	if !r.moves() {
		return ""
	}
	return fmt.Sprintf(", as %s unless its pull request merged meanwhile (a merge into another issue's branch is no merge of it)", r.Back.named())
}

// returnStarts is what a rebuilt return task says it starts (returnTask): the start r goes back
// as, and the held start it takes the place of where the two are at different places.
func returnStarts(r childrenReturn) string {
	if r.moves() {
		return fmt.Sprintf("%s in place of the start of %s it held", r.Back.named(), r.Held.named())
	}
	return fmt.Sprintf("%s, the start it held", r.Back.named())
}

// goesBack is where the return takes a parent holding the start r.Held, as the refusals of an act
// on it say (waitingRefusal), r.Back being the step the walk of its run returns that start to
// (Walk.returnPlace): a held testing, reviewing, step or accepting to the first step of the walk
// after the implementer's, where that step stands before the held start, testing on today's line,
// unless its pull request merged during the wait (ReturnFromChildren); and to the held start
// itself where the walk holds no such step, where the start is a held planning or implementing, or
// where the pull request merged during the wait. Each start is named by its place
// (waitStart.named).
func goesBack(r childrenReturn) string {
	if r.moves() {
		return fmt.Sprintf("goes back to %s by itself, or to %s, the start it holds, if its pull request merged during the wait (a merge into another issue's branch is no merge of it)", r.Back.named(), r.Held.named())
	}
	return fmt.Sprintf("goes back to %s, the start it holds, by itself", r.Held.named())
}
