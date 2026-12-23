package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// AwaitingChildrenNoticeKind is the kind of the notice a parent's architect is told when the
// parent enters awaiting_children (awaitingChildrenNotice). It replaces the phase-finished notice
// of the start the move held, since that notice tells the architect that a phase started
// (dispatch://INFRA-3320 R10).
const AwaitingChildrenNoticeKind = record.NoticeKind("awaiting-children")

const waitingOnChildren = "WAITING_ON_CHILDREN"

const (
	parentWaitsLine   = "workflow: a parent waits on its open children"
	parentReturnsLine = "workflow: a parent's open children are finished, so it goes back to the step its return takes"
)

type childrenHold struct {
	Start            phase.Phase
	Task             string
	TaskPull         record.PullRequestSnapshot
	Cause            string
	Open             []record.OpenChild
	Summary, Verdict string
	Ended            claim.Role
	EndedClaim       claim.Token
	Readmission      *record.Readmission
}

func (e *Engine) awaitChildren(ctx context.Context, tx pgx.Tx, s TaskScope, from phase.Phase, hold childrenHold) error {
	return e.holdChildrenWait(ctx, tx, s, from, hold, true)
}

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
		_, err = e.putScopeAt(ctx, tx, &s, at, heldAt, stored, nil, false)
	} else {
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

func addOpenChildren(children []string, open []record.OpenChild) []string {
	for _, child := range open {
		if !slices.Contains(children, child.Key) {
			children = append(children, child.Key)
		}
	}
	return children
}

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

func (e *Engine) childrenHolding(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, from, to phase.Phase, pr *record.PullRequest) ([]record.OpenChild, error) {
	if !record.OpenChildHolds(from) {
		return nil, nil
	}
	return e.childrenHoldingStart(ctx, tx, issue, stored, to, pr)
}

func (e *Engine) childrenHoldingStart(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, to phase.Phase,
	pr *record.PullRequest) ([]record.OpenChild, error) {
	if !record.OpenChildHolds(to) || record.IssueMerged(pr) || issue.WaitsOnChildren() || !unboundChildrenHold(stored) {
		return nil, nil
	}
	return e.childrenOpen(ctx, tx, issue, nil)
}

func unboundChildrenHold(stored *record.StoredPlan) bool {
	return stored == nil || len(stored.Tasks) <= 1
}

func (e *Engine) childrenHoldingTaskStart(ctx context.Context, tx pgx.Tx, s TaskScope, to phase.Phase) ([]record.OpenChild, *record.PullRequest, error) {
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil {
		return nil, nil, err
	}
	open, err := e.childrenHoldingStart(ctx, tx, s.issue, s.plan, to, pr)
	return open, pr, err
}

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

func (e *Engine) samePhaseExempt(ctx context.Context, tx pgx.Tx, s TaskScope) (record.Run, bool, error) {
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.at()))
	if err != nil {
		return record.Run{}, false, err
	}
	return entry, entry.AcceptedEntry(), nil
}

func (e *Engine) holdForChildren(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, to phase.Phase,
	place record.TaskPlace, handoff record.PhaseRow, pr *record.PullRequest, reason string, open []record.OpenChild, ended claim.Role,
	reports []record.PhaseRow, disclosure ...string,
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
	waiting := s
	waiting.walk = moved.walk
	report := moveReport(moved.issue, handoff, reports, at.reports)
	taskReason := reason
	if len(disclosure) > 0 && disclosure[0] != "" {
		taskReason = strings.TrimSpace(reason + "\n\n" + disclosure[0])
	}
	return e.awaitChildren(ctx, tx, waiting, from, childrenHold{Start: to, Task: taskReported(moved.issue, at, report, taskReason), TaskPull: pull.snapshot(),
		Cause: heldCause(trigger, from, ended, replaced, reason), Open: open,
		Summary: replaced.Summary, Verdict: replaced.Verdict, Readmission: readmissionIn(ctx, issue.Key)})
}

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

func childrenWaitReason(parent string, hold childrenHold) string {
	return fmt.Sprintf("%s, while these Dispatch children of %s were open: %s", hold.Cause, parent, openChildNames(hold.Open))
}

func openChildNames(open []record.OpenChild) string {
	named := make([]string, len(open))
	for i, child := range open {
		named[i] = fmt.Sprintf("%s (%s)", child.Key, child.Status)
	}
	return strings.Join(named, ", ")
}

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
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return false, err
	}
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
		_, report, stepBefore, err := e.acceptedReport(ctx, tx, issue, w)
		if err != nil {
			return false, err
		}
		hold.Cause = "the head the step before accepting passed waited in accepting for the architect's sign-off"
		if !stepBefore {
			hold.Cause = "the task, whose first step is accepting, waited in accepting for the architect's sign-off"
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
//     which carries the reason its transition wrote. A held start of testing, reviewing or
//     accepting starts the first step of the issue's walk after the implementer's, which stands
//     at or before the held start (record.ReturnStep): testing on today's line, and reviewing on
//     a walk of an implementer, a reviewer and the owner's acceptance, since no round before the
//     wait ran on a base that carries the children's merges. That step's worker, read on its
//     task's walk at the place the return moved it to (Walk.endingRole), gets a task of its own that
//     carries the Handoff line of the implementer's last handoff and names the held start and its
//     reason (returnTask).
//   - A return onto a step whose role the engine's deployment no longer defines (Walk.lostAt)
//     starts no role: the task moves to that step as the return moves it (goBack). The return
//     then writes the issue once, as for every return, where its tasks put it with that task at
//     step, and writes the status of that phase once. After that write, the task stops at step
//     as stop_task stops it, naming the step and the role (stopLostRole), on its scope read again
//     (scopeAgain). Where no other task of the issue runs, the stop holds the issue from step and
//     keeps the status the return wrote; where another task runs, the issue stands where its tasks
//     then put it, as after every stop_task. The task's owner is told once. Only a rebuilt return
//     lands on such a step: a step that runs as a phase of its own is one of Legion's own roles,
//     which every deployment defines, and a role of a deployment's own runs as step. Nothing below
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
	if _, err := e.putScopeAt(ctx, tx, back, at, hold, stored, nil, false); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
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

func (c childrenBack) prMerged() bool {
	return record.IssueMerged(c.pr)
}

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

func (e *Engine) goBack(ctx context.Context, tx pgx.Tx, c *childrenBack) error {
	s, held := c.back, c.held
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
	if lost, ok := back.walk.lostAt(place, e.cfg.Deployment); ok {
		c.back, c.stopped, c.lost = back, true, lost
		return nil
	}
	role := back.walk.endingRole(back.workPhase())
	starts := role != "" && role != claim.RoleArchitect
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

func (w Walk) returnPlace(start phase.Phase) (record.TaskPlace, phase.Phase, bool) {
	held, ok := w.placeIn(start)
	if !ok || !record.ReturnsPastImplementing(start) || held.Kind != record.PlaceStep {
		return held, start, false
	}
	steps := w.steps()
	implementing := slices.Index(steps, phase.Implementing)
	if implementing < 0 || held.Position-1 <= implementing {
		return held, start, false
	}
	return placeAt(w.Line, implementing+1), steps[implementing+1], true
}

func (w Walk) noPlaceOfStart(key string, start phase.Phase) error {
	if _, onLine := w.PlaceOf(start); !onLine {
		return fmt.Errorf("move task %s of %s to %s: its line %v holds no such phase", w.Task, key, start, w.Line)
	}
	return fmt.Errorf("move task %s of %s to %s: it stands at %+v of its line %v, which runs as %q", w.Task, key, start, w.Place, w.Line,
		record.PhaseAt(w.Line, w.Place, record.TaskRunning))
}

type waitStart struct {
	Place record.TaskPlace
	At    phase.Phase
	Role  claim.Role
}

func (s waitStart) named() string {
	if s.At == phase.Step && s.Role != "" {
		return fmt.Sprintf("the %s's step", s.Role)
	}
	return string(s.At)
}

type childrenReturn struct {
	Held, Back waitStart
	Past       bool
}

func (r childrenReturn) moves() bool {
	return r.Held.Place != r.Back.Place
}

func (w Walk) childrenReturn(start phase.Phase) childrenReturn {
	held, _ := w.placeIn(start)
	back, returned, past := w.returnPlace(start)
	return childrenReturn{Held: w.startAt(held, start), Back: w.startAt(back, returned), Past: past}
}

func (w Walk) startAt(place record.TaskPlace, at phase.Phase) waitStart {
	start := waitStart{Place: place, At: at}
	if at == phase.Step {
		start.Role = record.StepRoleAt(w.Steps, place)
	}
	return start
}

func returnClause(r childrenReturn) string {
	if !r.moves() {
		return ""
	}
	return fmt.Sprintf(", as %s unless its pull request merged meanwhile (a merge into another issue's branch is no merge of it)", r.Back.named())
}

func returnStarts(r childrenReturn) string {
	if r.moves() {
		return fmt.Sprintf("%s in place of the start of %s it held", r.Back.named(), r.Held.named())
	}
	return fmt.Sprintf("%s, the start it held", r.Back.named())
}

func goesBack(r childrenReturn) string {
	if r.moves() {
		return fmt.Sprintf("goes back to %s by itself, or to %s, the start it holds, if its pull request merged during the wait (a merge into another issue's branch is no merge of it)", r.Back.named(), r.Held.named())
	}
	return fmt.Sprintf("goes back to %s, the start it holds, by itself", r.Held.named())
}
