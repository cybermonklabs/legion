package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A parent starts no phase while a Dispatch child of it is open (dispatch://INFRA-3320 R9). In
// place of a start of planning, implementing, testing, reviewing or accepting, the daemon moves
// the parent to awaiting_children, where it holds no admission slot and no role of it works, and
// keeps the start it held for the moment no open child is left (record.Issue.ChildrenWait). This
// file holds the one move every door takes — the transition's guard (Engine.transition), the
// release of a hold (retryPhase), the restart of a stopped task (restartTask) and the admission
// pass (StopForChildren) — what the move says, and the return the admission pass makes once no
// open child is left (ReturnFromChildren).

// waitingOnChildren is the refusal code of request_backward_move, sign_off and stop_task on a
// parent in awaiting_children (waitingRefusal): each acts on a phase or on the task standing in
// one, and the parent stands in none (dispatch://INFRA-3320 R11).
const waitingOnChildren = "WAITING_ON_CHILDREN"

// parentWaitsLine and parentReturnsLine are the lines the engine writes once its fact commits at
// each move of a parent into awaiting_children (awaitChildren: its issue, its tree, the phase it
// left, the start it holds and its open children) and at each return out of it
// (ReturnFromChildren: its issue, its tree, the start it held, the phase it goes back to and
// whether its pull request merged during the wait).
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
	// Start is the phase whose start the move holds, one of planning through accepting
	// (record.OpenChildHolds).
	Start phase.Phase
	// Task is the task that start gives its worker, which the return carries
	// (record.ChildrenWait.Task): the task a transition built, a retry's, or the task the role's
	// phases row keeps as the one its worker was given for the entry the phase stands on, a start
	// of which is written and not delivered or in whose middle its worker stands (entryWork). Each
	// is kept as it was composed, with none of the daemon's decorations of a send, the base-merge
	// sentence and the reviewer's round sentences (task, record.PhaseRow.Given). The return starts
	// it where the start goes back as it was held, and builds a task of its own where a held
	// testing, reviewing or accepting comes back as the first step of the walk after the
	// implementer's (ReturnFromChildren); the start decorates either once (start).
	Task string
	// Cause is what the start was for, in the daemon's own sentence of the trigger, the phase and the
	// role: a worker's own move back, a review that asked for changes, or else the completion,
	// retry or stop that raised it (heldCause). It holds no word of any author's, and the move adds
	// the open children to it for the held start's reason (childrenWaitReason), which the daemon
	// keeps for the return's task. The phase-ended message carries Cause alone as its held reason.
	Cause string
	// CauseWords is the words of another author behind Cause, nil where there are none: the reason
	// of a worker's move back, the body of the review that asked for changes, or the reason of the
	// architect's retry. The move's notice carries them in a block of their own, by their author at
	// their time (awaitingChildrenNotice), and the wait keeps them apart from its reason
	// (record.ChildrenWait.Words) for the task a rebuilt return gives (returnTask).
	CauseWords *record.WaitWords
	// CauseReview is the review whose body CauseWords is, where a review that asked for changes
	// raised the move: the pull request (owner/name#n) and GitHub's id of the review, which the
	// move's notice names beside the words, where a cut body is read whole (dispatch://INFRA-3686's
	// R1, "the item's reference"). The zero value for any other cause.
	CauseReview heldReview
	// Open is each open Dispatch child of the parent, with the status that holds it and the issue
	// above it a blocked_by link of its own names (record.OpenChild, Engine.childrenOpen). A move
	// names at least one.
	Open []record.OpenChild
	// Replaced is the phase-finished notice the move replaces, whose worker's summary, by that
	// worker, and tester's verdict the move's notice carries; the zero record where the move
	// replaces none.
	Replaced texts.PhaseFinishedRecord
	// Ended is the role whose phase the move ends and that is told so on its own topic
	// (record.PhaseEnded): the worker the admission pass stops in the middle of its phase, and ""
	// for a move the transition's guard holds.
	Ended claim.Role
	// Back is the phase the return starts for Start where the pull request has not merged
	// (record.ReturnStep on the walk of the issue's run), which the notice names; the move fills
	// it (awaitChildren), and "" reads as Start.
	Back phase.Phase
}

// heldReview is the pull request and GitHub's id of the review behind a held start's cause
// (childrenHold.CauseReview), each zero where the record holds none.
type heldReview struct {
	PullRequest string
	ID          int64
}

// awaitChildren moves issue into awaiting_children in place of the start hold names, and is the
// one move into that phase: the transition's guard, the release of a hold, the restart of a
// stopped task at its first step (restartTask) and the admission pass all write it here. w is the
// walk of issue's run as the caller holds it, after any move of its task (moveTask): each door has
// read it already, so the move reads it no second time. In one transaction it
//
//   - writes in_progress where the record shows another status (Engine.status): the parent's
//     work is under way in its children (dispatch://INFRA-3320 R11). Where that write would
//     replace a status that accepts the parent (record.AcceptedStatus, retro), it first ends every
//     step of another root that waits on the parent's approval request (endsAcceptedBases);
//   - writes the phase with the held start — its phase, its task, its reason naming the open
//     children, the moment the wait began and the keys of those children, which the return reads
//     for the ones that merged (record.ChildrenWait) — and the moment of the move, which outlives
//     the phase (record.Issue.ChildrenWaitedAt, leftItsPhase), through the one write of an issue
//     on w (writeIssueOn), which holds an issue with plan rows to its task standing at the place
//     of the held start: the transition's guard (holdForChildren) and the restart of a stopped
//     task (restartTask) move the task there, and the release of a hold and the admission pass
//     hold the start of the phase the task already stands at;
//   - marks the issue moved, since this is a phase write (the rule in dispatchIssue);
//   - cancels every open backstop of the parent's pod, since no role of it has a phase for one to
//     wake it into (R11), where the engine holds the pod tables (Config.Pods);
//   - drops the merge forward the pull request's record holds (clearMergeForward), as a move into
//     implementing does, so every queued message of it finishes undelivered (MergeForwardAt) and
//     wakes no role of the waiting parent (R11);
//   - tells the parent's architect once (awaitingChildrenNotice), in place of the phase-finished
//     notice the start would have sent (R10);
//   - tells the role whose phase the move ends, where there is one, that its phase ended
//     (record.PhaseEnded into awaiting_children); that no task of it follows is its prompt's;
//   - and, where the merge forward it drops is the open ask of the head (record.OpenMergeForward:
//     not landed, on a pull request that is open) and the implementer was not told it is no
//     longer its work (record.MergeForward.Withdrawn), tells the role it was asked of
//     (record.MergeForward.Asked, the implementer for an ask that names none) of it, named with
//     its head and its base (R10): in the phase-ended message where the phase the move ends is
//     that role's, and otherwise in a merge-forward-dropped role message on that role's topic
//     (record.DroppedMergeForward.Record), addressed as mergeForward addresses its ask
//     (addressRoles). The phase-ended message of any other worker names it too, with the role it
//     was asked of, which may be merging in the workspace they share (record.PhaseEnded.Record).
//     What each role does with it is its prompt's. A merge forward that landed, one on a pull
//     request that closed, and one withdrawn are dropped with no word of it: a role told to merge
//     nothing for the head, or a pull request that takes no push, leaves no merge to finish.
//
// A released role gets nothing of that role message, which the outbox ends with no publish and no
// wake as it ends every role message to a released role (the daemon's outbox.roleMessage).
//
// An issue already in awaiting_children is left as it stands and nothing is sent again. No door
// passes one — each moves an issue standing in planning through accepting, except restartTask,
// whose issue stands in the phase its stopped task's hold is from (its from), the retro or the
// merge among them, and the admission pass's next look at a parent that waits adds any child
// newly open under it to the wait's children (KeepWaitChildren) and moves nothing — so that test
// is a defensive one. It writes no count: a move back counted before the call counts what it
// counts today (recordPass, recordRound), and the move itself counts nothing more (R10).
//
// The admission pass (internal/admit) reaches it through StopForChildren, which moves a parent in
// accepting, one whose start is written and not delivered, and one whose worker is in the middle
// of a phase through this same function.
func (e *Engine) awaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, hold childrenHold) error {
	if issue.Phase == phase.AwaitingChildren {
		return nil
	}
	if !record.OpenChildHolds(hold.Start) || hold.Task == "" || hold.Cause == "" || len(hold.Open) == 0 {
		return fmt.Errorf("a move of %s into awaiting_children holds a start of planning through accepting with its task and its cause, for an open child; this one holds %q with a task of %d bytes, cause %q and %d open children",
			issue.Key, hold.Start, len(hold.Task), hold.Cause, len(hold.Open))
	}
	hold.Back = record.ReturnStep(w.steps(), hold.Start)
	from, now := issue.Phase, e.now()
	reason := childrenWaitReason(issue.Key, hold)
	status := PhaseStatus(phase.AwaitingChildren)
	if err := e.endsAcceptedBases(ctx, tx, issue, status); err != nil {
		return err
	}
	if err := e.status(ctx, tx, issue, status, ""); err != nil {
		return err
	}
	issue.Phase, issue.Hold, issue.Status = phase.AwaitingChildren, nil, status
	children := make([]string, len(hold.Open))
	for i, child := range hold.Open {
		children[i] = child.Key
	}
	issue.ChildrenWait = &record.ChildrenWait{Start: hold.Start, Task: hold.Task, Reason: reason, Since: now, Children: children,
		Words: hold.CauseWords}
	issue.ChildrenWaitedAt = &now
	if err := e.writeIssueOn(ctx, tx, issue, w); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
		return err
	}
	if e.cfg.Pods != nil {
		if err := e.cfg.Pods.CancelPodBackstops(ctx, tx, issue.Key); err != nil {
			return err
		}
	}
	// Nothing asks again during the wait (no merge forward stands in awaiting_children, which is on
	// no task's line, classify.MergeForwardStands), and the return asks for none: a conflict still there fails the
	// tester's merge with the base, and the implementer merges forward once GitHub reads the pull
	// request CONFLICTING (R10). The merge forward the clear drops is named to the role it was
	// asked of where it was the open ask of the head (record.OpenMergeForward) and not withdrawn, as
	// withdrawnBy reads it: the implementer for an ask made before merging, and the merger for one
	// made in merging that a move back out of merging left in the record. The phase the issue stands
	// in does not decide it, as it decides record.MergeForwardOwedAt, since a merger moved back may
	// still be at work on it.
	before, err := e.clearMergeForward(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var dropped *record.DroppedMergeForward
	if before != nil {
		if asked, open := record.OpenMergeForward(*before); open && !asked.Withdrawn {
			dropped = &record.DroppedMergeForward{Head: asked.Head, Base: asked.Base, Role: asked.Asked()}
		}
	}
	e.logOnCommit(ctx, parentWaitsLine, "issue", issue.Key, "tree", issue.Tree,
		"from", from, "holds", hold.Start, "children", openChildNames(hold.Open))
	if err := e.notice(ctx, tx, issue.Key, awaitingChildrenNotice(issue.Key, from, hold)); err != nil {
		return err
	}
	if dropped != nil && hold.Ended != dropped.Role {
		addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{{issue: issue.Key, role: dropped.Role, row: issue.Key}}, nil, nil)
		if err != nil {
			return err
		}
		for _, to := range addressed {
			if err := e.roleMessage(ctx, tx, to.issue, to.token, dropped.Record(issue.Key),
				to.urgency(texts.MergeForwardDropped, nil)); err != nil {
				return err
			}
		}
	}
	if hold.Ended == "" {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.PhaseEnded{Role: hold.Ended, From: from, To: phase.AwaitingChildren, Reason: hold.Cause,
		Project: issue.Project, Children: openChildStatuses(hold.Open), MergeForward: dropped})
}

// endsAcceptedBases ends, before awaitChildren's status write to status, every step of another
// root that waits, closed, on a request of issue (endPendingOn), where that write is the daemon's
// own overwrite of a status that accepts issue: Engine.status queues it only for a status the
// record does not show, and its write lands only while Dispatch still shows the record's status
// (record.StatusWrite.ObservedStatus), here retro (record.AcceptedStatus). The authority is what the
// store shows now under the fact lock (record.BasisAccepted), never that status alone, and the
// end names it as the pending-basis seed's read would (ancestorLeft): a seed the same event queued
// (readBasisOnCue) can run after this write lands and read issue in_progress, the same status
// it read before the acceptance, so without this the wait would outlive the
// acceptance (dispatch://INFRA-3320 R1). The move still enters awaiting_children and writes
// in_progress (R11); a write from any other status ends nothing here, and its waits are left to
// the seed's read.
func (e *Engine) endsAcceptedBases(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	if status == issue.Status || !record.AcceptedStatus(issue.Status) {
		return nil
	}
	acceptance, _, err := record.BasisAccepted(ctx, e.store, tx, issue.Key)
	if err != nil || acceptance == (record.Acceptance{}) {
		return err
	}
	return e.endPendingOn(ctx, tx, issue.Key, ancestorLeft(issue.Key, acceptance, "", true))
}

// childrenHolding is the open Dispatch children of issue that hold its start of to (R9's guard),
// none where the rule does not reach that start. It reaches a start of planning through accepting
// of an issue standing in one of those phases (record.OpenChildHolds) whose pull request has not
// merged, so it leaves out the first phase (from admitted), a role's move back from retro or
// merging, and the sign-off into retro. The open children are read whatever the tree's
// design gate stands at (childrenOpen).
func (e *Engine) childrenHolding(ctx context.Context, tx pgx.Tx, issue record.Issue, to phase.Phase, pr *record.PullRequest) ([]record.OpenChild, error) {
	if !record.OpenChildHolds(issue.Phase) {
		return nil, nil
	}
	return e.childrenHoldingStart(ctx, tx, issue, to, pr)
}

// childrenHoldingStart is R9's guard on a start of to whatever issue stands in: the open Dispatch
// children of issue that hold it, none where to is no phase of planning through accepting or the
// pull request has merged. The guard of a move between phases reads it after the phase the issue
// leaves (childrenHolding); the restart of a stopped task at its first step reads it alone
// (restartTask), since that start is raised from held whatever place the stop stood at.
func (e *Engine) childrenHoldingStart(ctx context.Context, tx pgx.Tx, issue record.Issue, to phase.Phase, pr *record.PullRequest) ([]record.OpenChild, error) {
	if !record.OpenChildHolds(to) || (pr != nil && pr.State == record.PullRequestMerged) {
		return nil, nil
	}
	return e.childrenOpen(ctx, tx, issue, nil)
}

// childrenHoldingSamePhaseStart is R9's guard on a start of the phase issue stands in, which a
// retry of a held phase (retryPhase) and the promotion of a re-admitted tree's mid-phase worker
// (holdPromotedStart) each make: the open Dispatch children of issue that hold it
// (childrenHoldingStart, which holds no start once the pull request has merged), none where the
// phase's role stands on an entry R9 exempts (samePhaseExempt). It answers the pull request it
// read too, which the retry composes its task from and reads its review round on, whether or not
// children hold the start.
func (e *Engine) childrenHoldingSamePhaseStart(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, *record.PullRequest, error) {
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	open, err := e.childrenHoldingStart(ctx, tx, issue, issue.Phase, pr)
	if err != nil || len(open) == 0 {
		return nil, pr, err
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return nil, pr, err
	}
	if _, exempt, err := e.samePhaseExempt(ctx, tx, issue, w); err != nil || exempt {
		return nil, pr, err
	}
	return open, pr, nil
}

// samePhaseExempt says whether R9 leaves alone a start of the phase issue stands in that open
// children would hold because the role of that phase stands on an entry a move out of retro or
// merging raised (acceptedEntry), and answers that role's phases row, read on w, the walk of
// issue's run as the caller read it.
func (e *Engine) samePhaseExempt(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (record.PhaseRow, bool, error) {
	entry, err := e.phaseRowOn(ctx, tx, issue, w, issue.WorkerAt(issue.Phase))
	if err != nil {
		return record.PhaseRow{}, false, err
	}
	return entry, acceptedEntry(entry), nil
}

// holdForChildren moves issue to awaiting_children in place of the start of to that trigger's row
// of w, the walk of issue's run, chose for it (awaitChildren). The move first names the end of
// the step the issue stood in as the move would have (nameMoveEnd): the parent's wait is what
// follows the step, not how it ended. The run's task then moves to the place of to (moveTask), as
// a move into to moves it, and stands there through the wait, which the issue's write holds it to
// (writeIssueOn). The hold keeps the task the start would have given its worker, built as
// transition builds one (task) on a copy of issue standing in to, at the standing of the work
// there (standingPart), as it was composed, with none of the decorations the start would have
// added, which the return's start adds once to the task it gives, after the words that name the
// return and the children that merged (ReturnFromChildren, start). So the testing task the return
// builds for a held testing that the implementer's completion raised names the same handoff as
// the held task, since both are built over the implementer's handoff. The release of a hold
// (retryPhase) holds the task the same way, built on the issue it has put back in the held phase.
// The notice it sends carries the worker's summary, by that worker, the tester's verdict and the
// words of a move back that the one it replaces (noticeFor) would have carried. It tells no role
// that its phase ended: each move it holds is the completion or the move back of the role it
// leaves, or the daemon's own move on a review it read, which leaves the reviewer that has just
// made that review.
func (e *Engine) holdForChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, trigger TriggerKind, to phase.Phase,
	handoff record.PhaseRow, pr *record.PullRequest, reason string, open []record.OpenChild, ended claim.Role,
) error {
	if err := e.nameMoveEnd(ctx, w, issue, trigger, to, handoff); err != nil {
		return err
	}
	now := e.now()
	hold := heldMove(trigger, issue, to, handoff, pr, reason, open, ended, now)
	moved := issue
	if err := e.moveTask(ctx, tx, &moved, &w, to, record.TaskRunning); err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, moved, w, nil)
	if err != nil {
		return err
	}
	hold.Task = task(moved, at, handoff, pr, phaseMove(trigger, issue.Phase, ended, handoff, reason, now))
	return e.awaitChildren(ctx, tx, issue, w, hold)
}

// heldMove is the hold of a transition of issue, out of the phase it stands in, on trigger into to
// that open holds (holdForChildren), but for the task it keeps, which its caller builds on the
// issue moved into to: what the start was for, with the words behind it apart (heldCause) and,
// where they are the body of the review that asked for changes, that review's pull request (pr)
// and GitHub's id of it, and the phase-finished notice the move replaces (noticeFor), whose
// summary and verdict the move's notice carries.
func heldMove(trigger TriggerKind, issue record.Issue, to phase.Phase, handoff record.PhaseRow, pr *record.PullRequest, reason string,
	open []record.OpenChild, ended claim.Role, now time.Time,
) childrenHold {
	cause, causeWords := heldCause(trigger, issue.Phase, to, ended, handoff, reason, now)
	hold := childrenHold{Start: to, Cause: cause, CauseWords: causeWords, Open: open}
	if review := handoff.Decision; trigger == TriggerReviewRejected && review != nil && causeWords != nil {
		hold.CauseReview.ID = review.ID
		if pr != nil && pr.Number != 0 {
			hold.CauseReview.PullRequest = pullRequestRef(*pr)
		}
	}
	if finished, ok := noticeFor(trigger, issue, issue.Phase, to, handoff, reason, ended, now).(texts.PhaseFinishedRecord); ok {
		hold.Replaced = finished
	}
	return hold
}

// ChildrenHoldNotice is the awaiting-children notice a transition of issue on trigger into to tells where
// open holds its start (holdForChildren): ended is the role whose step the move ends, handoff the
// row the trigger read, pr the pull request's record, reason a move back's words and now the move's
// time, and the return goes to the held start. It is the builder of the notice the daemon's own
// samples of a held review are made with (internal/daemon's golden file).
func ChildrenHoldNotice(issue record.Issue, trigger TriggerKind, to phase.Phase, ended claim.Role, handoff record.PhaseRow, pr *record.PullRequest,
	reason string, open []record.OpenChild, now time.Time,
) texts.AwaitingChildrenRecord {
	return awaitingChildrenNotice(issue.Key, issue.Phase, heldMove(trigger, issue, to, handoff, pr, reason, open, ended, now))
}

// heldCause is what a start the transition's guard held was for (childrenHold.Cause), the daemon's
// own sentence of the trigger, the phase and the role, with no word of any author's, and the words
// behind it apart, for a block to carry (childrenHold.CauseWords): a worker's own move back names
// the phase it asked for and the role, ended, the role whose step the move ends (noticeFor), and
// its reason is that role's words, whole, by that role at now, as noticeFor carries them
// (Dispatch's own bound already holds them, backwardReasonRefusal); a review that asked for
// changes names no more than that, and its body is
// its author's words, by the reviewer or by the login of the person who wrote it, at the time of
// the review, cut where a person wrote it as the next implementer's task cuts it (rejectionBody).
// The other triggers have no words.
func heldCause(trigger TriggerKind, from, to phase.Phase, ended claim.Role, handoff record.PhaseRow, reason string, now time.Time) (string, *record.WaitWords) {
	switch trigger {
	case TriggerBackward:
		return fmt.Sprintf("moved back to %s by the %s", to, ended), record.WaitWordsOf(wordsOf(reason, string(ended), now))
	case TriggerReviewApproved:
		return "a review approved the head", nil
	case TriggerReviewRejected:
		if handoff.Decision == nil {
			return "a review asked for changes", nil
		}
		return "a review asked for changes", record.WaitWordsOf(rejectionBody(*handoff.Decision))
	}
	return fmt.Sprintf("the %s completed %s", RoleFor(from), from), nil
}

// childrenWaitReason is the reason the held start keeps (record.ChildrenWait.Reason, which the
// return's task names): what the start was for, in the daemon's own sentence, and the open
// children that held it. It holds none of the words behind the cause (childrenHold.CauseWords),
// which only the notice carries, each in a block of their own. The phase-ended message carries
// the cause alone, with each open child in a field of its own (openChildStatuses).
func childrenWaitReason(parent string, hold childrenHold) string {
	return fmt.Sprintf("%s, while these Dispatch children of %s were open: %s", hold.Cause, parent, openChildNames(hold.Open))
}

// openChildStatuses is each open child with the status Dispatch shows it in, in the order of open,
// as the phase-ended message names them (record.PhaseEnded.Children).
func openChildStatuses(open []record.OpenChild) []texts.NotDoneIssue {
	children := make([]texts.NotDoneIssue, len(open))
	for i, child := range open {
		children[i] = texts.NotDoneIssue{Key: child.Key, Status: child.Status}
	}
	return children
}

// openChildNames names each open child with the status Dispatch shows it in, as the sign-off's
// refusal names them: "LEGION-209 (todo), LEGION-210 (backlog)".
func openChildNames(open []record.OpenChild) string {
	named := make([]string, len(open))
	for i, child := range open {
		named[i] = fmt.Sprintf("%s (%s)", child.Key, child.Status)
	}
	return strings.Join(named, ", ")
}

// awaitingChildrenNotice is what the parent's architect is told when the parent moves out of from
// into awaiting_children (awaitChildren), the record of its kind (texts.AwaitingChildrenRecord):
// the phase the parent left, the start it holds and what that start was for in the daemon's own
// sentence, with the words behind that cause, where there are any, in a block of their own by
// their author at their time (HeldWords, childrenHold.CauseWords) and, where they are a review's
// body, beside the pull request and GitHub's id of that review, where a cut body is read whole
// (childrenHold.CauseReview), each open child with
// its Dispatch status, whether it was released and the issue above it that a blocked_by link of its
// own names, since that wait never ends by itself, and the step the return goes to where that is
// not the held start (childrenHold.Back). It carries the summary, by its worker, and the verdict
// the phase-finished notice it replaces carried, with that notice's cut and rest (held to 1,000
// characters with the rest counted where the completion named a handoff record, and whole where it
// named none, as NoticeFor wrote it) and its handoff reference, each part of it where the replaced
// notice has one (handoff_phase, handoff_version, handoff_commit), and the rules for ending a
// child word for word (record.EndChildRule). What ends the wait and what the return does are the
// architect's prompt's.
// The architect's levers are the children: the notice names no move of a child under another
// started issue, which would make that issue wait too (dispatch://INFRA-3320 R11).
func awaitingChildrenNotice(parent string, from phase.Phase, hold childrenHold) texts.AwaitingChildrenRecord {
	notice := texts.AwaitingChildrenRecord{NoticeHead: texts.NoticeHead{Kind: texts.AwaitingChildren, Issue: parent}, Phase: from,
		HeldStart: hold.Start, HeldFor: hold.Cause, Children: openChildFacts(hold.Open), Verdict: hold.Replaced.Verdict,
		HandoffPhase: hold.Replaced.HandoffPhase, HandoffVersion: hold.Replaced.HandoffVersion, HandoffCommit: hold.Replaced.HandoffCommit,
		EndChildRule: record.EndChildRule}
	if hold.Back != "" && hold.Back != hold.Start {
		notice.ReturnsTo = hold.Back
	}
	words := map[string]texts.WordsMeta{}
	if summary := hold.Replaced.Summary; summary != "" {
		notice.Summary = summary
		words["summary"] = hold.Replaced.Words["summary"]
	}
	// A string words field with no text is no field of the payload (texts.WordsPaths), so a cause
	// whose words were cut to none keeps its mark in the held start alone, as the summary above does,
	// and names no review either.
	if held := hold.CauseWords; held != nil && held.Text != "" {
		notice.HeldWords = held.Text
		words["held_words"] = held.WordsMeta
		notice.PullRequest, notice.ReviewID = hold.CauseReview.PullRequest, hold.CauseReview.ID
	}
	if len(words) > 0 {
		notice.Words = words
	}
	return notice
}

// AwaitingChildrenNotice is awaitingChildrenNotice for a parent that moves out of from into
// awaiting_children holding the start of start for cause, over open and the phase-finished notice
// the move replaces (replaced, the zero record where it replaces none), with no words behind the
// cause and the return going to the held start. It is the builder of the notice the daemon's own
// samples of the kind are made with (internal/daemon's golden file).
func AwaitingChildrenNotice(parent string, from, start phase.Phase, cause string, open []record.OpenChild, replaced texts.PhaseFinishedRecord) texts.AwaitingChildrenRecord {
	return awaitingChildrenNotice(parent, from, childrenHold{Start: start, Cause: cause, Open: open, Replaced: replaced})
}

// StopForChildren is the admission pass's move of a started parent that an open Dispatch child
// now holds (dispatch://INFRA-3320 R9), through the one move into awaiting_children
// (awaitChildren), and answers whether it moved the parent. open is the parent's open children as
// the pass judged them (record.LineFacts.StartedParentWaits), and owed the starts the parent owes
// its workers that no lane holds (its own rows of record.LineFacts.OwedRows). The pass meets three
// cases no transition raises:
//
//   - a parent in accepting, where no worker runs: it holds accepting, with the task that start
//     is given (task, over the handoff of the step before accepting, acceptedRoleOn, as the
//     sign-off reads it);
//   - a parent whose start is written and not yet delivered — a start of the phase it stands in,
//     owed its worker at its own generation: it holds that start with the task the role's phases
//     row keeps as the one its worker was given for the entry the phase stands on (entryWork),
//     which each start of that entry the daemon writes is composed from — the transition's raise
//     of the entry and a retry of it each write it there first, the send of the entry to a claim
//     behind it sends the text that raise stored, and a resume task sent at no entry names none of
//     the entry's work — and no role is told, since none has been given that phase;
//   - a parent whose worker is in the middle of its phase: it holds that phase with the task that
//     same row keeps (entryWork) — after the architect's retry or the operator's restart, the
//     retry's own, and otherwise the work the entry was raised with — whether or not the turn
//     that took that task has ended, and that worker is told on its own topic that its phase
//     ended (childrenHold.Ended, record.PhaseEnded), which wakes a pod the idle rule released.
//
// Each of those tasks is held as it was composed, before the daemon decorated its send with the
// base-merge sentence of a testing task of a parent and the reviewer's round sentences: the row
// keeps the task that way (record.PhaseRow.Given), a fact of the record rather than a reading of
// the task's text, and the return's start decorates the task it gives once (start). A row that
// keeps no such task for its entry in the issue's generation, as on an entry a release before this
// one raised, has entryWork say what is held for it.
//
// Every start the parent owes is finished in the same transaction (Store.FinishOutbox), so none
// delivers later: the wait keeps its start on the record (record.ChildrenWait), and the return
// writes a start of its own from the moment the wait ended (ReturnFromChildren). The phase stops
// at this pass, and the slot it held is the pass's own release to free, since awaiting_children
// keeps none (record.PhaseKeepsSlot).
//
// A parent standing anywhere else is left as it stands, by the phase check that opens this
// function (record.OpenChildHolds): held, whose release is a start the guard in retryPhase reads,
// retro, merging, admitted, and awaiting_children itself, so that a second pass sends nothing
// again. So is a parent whose pull request has merged, whose worker R9 leaves unmessaged.
//
// So is a parent whose phase's role stands on an entry a move out of retro or merging raised
// (record.PhaseRow.EntryFrom, acceptedEntry): a role's move back after the daemon accepted the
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
// every send of a pending delivery drops such a task already (supervise's PhaseHolds), but the
// return puts the issue back in that same phase at the same run, where a task held back all the
// wait would pass that question again and reach the worker before the return's start has its
// slot.
func (e *Engine) StopForChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, open []record.OpenChild, owed []record.OwedStart) (bool, error) {
	if !record.OpenChildHolds(issue.Phase) || len(open) == 0 {
		return false, nil
	}
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil || (pr != nil && pr.State == record.PullRequestMerged) {
		return false, err
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	entry, exempt, err := e.samePhaseExempt(ctx, tx, issue, w)
	if err != nil || exempt {
		return false, err
	}
	role := issue.WorkerAt(issue.Phase)
	at, err := e.standingPart(ctx, tx, issue, w, nil)
	if err != nil {
		return false, err
	}
	hold := childrenHold{Start: issue.Phase, Open: open}
	if issue.Phase == phase.Accepting {
		accepted, err := acceptedRoleOn(issue, w)
		if err != nil {
			return false, err
		}
		report, err := e.phaseRowOn(ctx, tx, issue, w, accepted)
		if err != nil {
			return false, err
		}
		hold.Task, hold.Cause = task(issue, at, report, pr, PhaseMove{}), "the head the step before accepting passed waited in accepting for the architect's sign-off"
	} else {
		hold.Task = entryWork(issue, entry, at)
		if undeliveredStart(issue, owed) {
			hold.Cause = fmt.Sprintf("its start of %s was written and had not reached the %s", issue.Phase, role)
		} else {
			hold.Cause, hold.Ended = fmt.Sprintf("the admission pass stopped the %s's %s phase", role, issue.Phase), role
			if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "retire_task", Tree: issue.Tree, Role: role,
				Generation: issue.Generation, Phase: issue.Phase, Entry: entry.Entry}); err != nil {
				return false, err
			}
		}
	}
	for _, start := range owed {
		if err := e.store.FinishOutbox(ctx, tx, start.ID, start.LeaseToken); err != nil {
			return false, fmt.Errorf("finish the start of %s's %s before its wait on its children: %w", issue.Key, start.Role, err)
		}
	}
	return true, e.awaitChildren(ctx, tx, issue, w, hold)
}

// StopPromotedWorker moves issue to awaiting_children through the admission pass's stop
// (StopForChildren), owed being its owed starts, where open Dispatch children hold the phase it
// stands in, and otherwise changes nothing. It answers whether it moved the issue.
func (e *Engine) StopPromotedWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, owed []record.OwedStart) (bool, error) {
	open, err := e.childrenHoldingStart(ctx, tx, issue, issue.Phase, nil)
	if err != nil {
		return false, err
	}
	return e.StopForChildren(ctx, tx, issue, open, owed)
}

// holdPromotedStart is R9's guard on a phase worker's start at promotion or the first pass that
// finds its re-admitted tree running. It returns true when the issue moves to awaiting_children
// holding the resume task, without a launch, a new entry or a phase-ended message. Besides the
// merged pull request and accepted-entry exemptions (childrenHoldingSamePhaseStart), carriedSlot
// exempts the start: it is k12's exemption of "a root handed over from another tree carrying its
// slot in `implementing` (`record.QueuedRoot`)".
func (e *Engine) holdPromotedStart(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role, task string, carriedSlot bool) (bool, error) {
	if carriedSlot {
		return false, nil
	}
	open, _, err := e.childrenHoldingSamePhaseStart(ctx, tx, issue)
	if err != nil || len(open) == 0 {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: a re-admitted tree's first run holds a member's phase for its open Dispatch children", "issue", issue.Key,
		"tree", issue.Tree, "phase", issue.Phase, "role", role, "children", openChildNames(open))
	return true, e.awaitChildren(ctx, tx, issue, w, childrenHold{Start: issue.Phase, Task: task, Open: open,
		Cause: fmt.Sprintf("the re-admitted tree's first run brought the %s's %s phase back", role, issue.Phase)})
}

// undeliveredStart says whether owed holds a start of the phase issue stands in that it owes that
// phase's worker at its own generation: a start written and not yet delivered, which
// StopForChildren finishes undelivered with every start the parent owes, names in the held start's
// cause, and tells no worker of. The held task is the one the role's phases row keeps
// (entryWork), as for a phase stopped in its middle, and never the start row's own.
func undeliveredStart(issue record.Issue, owed []record.OwedStart) bool {
	for _, start := range owed {
		if start.Phase == issue.Phase && start.Generation == issue.Generation && start.Role == issue.WorkerAt(issue.Phase) {
			return true
		}
	}
	return false
}

// acceptedEntry says whether row's entry was raised by a move out of retro or merging, the phases
// past the daemon's acceptance of the issue (record.PhaseRow.EntryFrom): a role's move back out of
// one of them, whose start R9 does not hold. samePhaseExempt reads it, for StopForChildren,
// retryPhase and holdPromotedStart.
func acceptedEntry(row record.PhaseRow) bool {
	return record.AcceptedPhase(row.EntryFrom)
}

// ReturnFromChildren takes issue back from awaiting_children once no open Dispatch child stands
// under it (dispatch://INFRA-3320 R12): the admission pass calls it on the pass that finds the
// last open child gone (admit's childrenWaits), with nobody acting.
//
//   - A held start of planning or implementing starts that phase, with the task the start held,
//     which carries the reason its transition wrote. A held start of testing, reviewing or
//     accepting starts the first step of the issue's walk after the implementer's, which stands
//     at or before the held start (record.ReturnStep): testing on today's line, and reviewing on
//     a walk of an implementer, a reviewer and the owner's acceptance, since no round before the
//     wait ran on a base that carries the children's merges. That step's worker, read on the issue
//     its task moved there (record.Issue.WorkerAt), gets a task of its own that names the
//     implementer's last handoff in its handoff fields (handoff_phase, handoff_version,
//     handoff_commit), the held start and its reason (returnTask).
//   - Each task it starts names every child of the wait (record.ChildrenWait.Children) that
//     merged during it, with its pull request, in a children-merged record joined after the task
//     (mergedChildren). The task is composed here, and its start decorates it once, as every
//     start into a phase does (start, enter): a testing task of a parent ends with the base-merge
//     sentence (withBaseMergeRun), and a reviewer's with the sentences of its round, which name
//     the entry the return raises
//     (namingTheReviewRound); the held task carries neither (childrenHold.Task). No task asks for
//     a forward merge: the tester's merge with the base finds a conflict that is still there, and
//     the implementer merges forward once GitHub reads the pull request CONFLICTING (R10).
//   - A parent whose pull request merged during the wait goes back to the very start it held, on
//     the task it held, and keeps today's path for a merged pull request from there: the return
//     starts what a move into that phase starts (start). A held accepting goes back to
//     accepting, where no worker starts: a child's own architect whose claim failed is started
//     again (reviveArchitect), as at every phase start of a child, and the accepting step starts
//     under the architect that owns the issue, so the sign_off ends its run. Its architect learns
//     of an issue entering accepting from the notice of the move that took it there, which the
//     wait's own notice replaced, so the return tells it once, under the wait's kind
//     (texts.AwaitingChildren), that the issue is back in accepting, where it waits on its
//     sign_off. A held accepting on a walk with no step between the implementer's and the owner's
//     acceptance comes back to accepting whatever its pull request did, and is told the same way.
//   - The start raises a new phase entry (enter, through start), not a resend of the entry the
//     wait stopped (restart), and marks it as a move back's out of awaiting_children
//     (record.PhaseRow.EntryMovedBack, record.PhaseRow.EntryFrom): the return asks for the
//     phase's work to be done again now that the children's work is in, so the entry fence
//     (intake.EntryFence, which the completion route judges and the workflow's handoff again)
//     refuses a completion of an entry from before the wait whatever head it names, the head the
//     record holds among them (HANDOFF_STALE_ENTRY), and leftItsPhase refuses one of a phase the
//     issue has left. The starting role's handoff is cleared, as a transition clears it
//     (clearHandoff).
//   - The held start goes with the phase (record.Issue.ChildrenWait), and the moment of the last
//     wait stays (record.Issue.ChildrenWaitedAt), which leftItsPhase reads after the return.
//   - News of the approved design reaches the return as it reaches every move into a phase. The
//     start the return makes carries what its holder is owed when the start runs, as every
//     entry's start does (the daemon's start executor), so the held task is sent with that news
//     once and the merged children's record and the base-merge sentence once each: the held task
//     carries none of the three (record.PhaseRow.Given). A task of news alone that the holder has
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
	if issue.Phase != phase.AwaitingChildren || issue.ChildrenWait == nil {
		return nil
	}
	held := *issue.ChildrenWait
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	back := issue
	back.Phase, back.Hold, back.ChildrenWait = held.Start, nil, nil
	merged := pr != nil && pr.State == record.PullRequestMerged
	rebuilt := !merged && record.ReturnsPastImplementing(held.Start)
	if rebuilt {
		back.Phase = record.ReturnStep(w.steps(), held.Start)
	}
	// The run's task goes where the return goes, as a move into that phase moves it: an issue with
	// plan rows stood at the place of the held start through the wait (awaitChildren), and a return
	// to an earlier step moves it to the place of that step.
	if err := e.moveTask(ctx, tx, &back, &w, back.Phase, record.TaskRunning); err != nil {
		return err
	}
	// The role the return starts is read on the issue moveTask moved (record.Issue.WorkerAt).
	role := back.WorkerAt(back.Phase)
	starts := role != "" && role != claim.RoleArchitect
	// The owner's acceptance starts no worker, and its owner is told it with the whole task the
	// agent of the step would get, as a worker's start is given its own (start,
	// tellOwnersAcceptance): the held task, which holdForChildren built for the place of the
	// acceptance, with the children that merged during the wait.
	tells := back.Phase == phase.Accepting
	work := ""
	if starts || tells {
		at, err := e.standingPart(ctx, tx, back, w, nil)
		if err != nil {
			return err
		}
		if work, err = e.returnTask(ctx, tx, held, back, w, at, pr, rebuilt); err != nil {
			return err
		}
	}
	status := PhaseStatus(back.Phase)
	if err := e.status(ctx, tx, issue, status, ""); err != nil {
		return err
	}
	if status != "" {
		back.Status = status
	}
	if err := e.writeIssueOn(ctx, tx, back, w); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
	e.logOnCommit(ctx, parentReturnsLine, "issue", issue.Key,
		"tree", issue.Tree, "held", held.Start, "to", back.Phase, "merged", merged)
	if _, err := e.clearHandoff(ctx, tx, back, w, role); err != nil {
		return err
	}
	if err := e.start(ctx, tx, back, w, role, func(Standing) string { return work }, phase.AwaitingChildren, true); err != nil {
		return err
	}
	if err := e.queueMovedNews(ctx, tx, back); err != nil {
		return err
	}
	if starts {
		return nil
	}
	why := texts.ReturnMerged
	if !merged {
		why = texts.ReturnNoStepBetween
	}
	return e.notice(ctx, tx, issue.Key, texts.AwaitingChildrenRecord{NoticeHead: texts.NoticeHead{Kind: texts.AwaitingChildren, Issue: issue.Key},
		Phase: phase.AwaitingChildren, To: back.Phase, HeldStart: held.Start, Why: why})
}

// returnTask is the task the return out of awaiting_children hands the role it starts, back being
// the issue in the phase the return takes it to (ReturnFromChildren), as it is composed: the start
// decorates it once (start). rebuilt is a held testing, reviewing or accepting that comes back on
// an open pull request as the first step of the walk after the implementer's (record.ReturnStep):
// its task is built as a transition builds one (task) over the implementer's phases row, so it
// carries the handoff of the implementer's last handoff, which that step's worker reads, and names
// the held start and its reason (PhaseMove.HeldStart). Every other start goes back on the task it
// held, which carries the reason its transition wrote. Either task is followed by the record of the
// children of held that merged during the wait (mergedChildren), joined after it (texts.Joined):
// the task held is kept as it was composed, and one an earlier release held is prose, so the
// record cannot be the task's own.
// at is the standing of the work in the phase back stands in (standingPart), which a task built
// here carries as every start's task does, and w the walk of back's run, which the implementer's
// row is read on (phaseRowOn).
func (e *Engine) returnTask(ctx context.Context, tx pgx.Tx, held record.ChildrenWait, back record.Issue, w Walk, at Standing, pr *record.PullRequest,
	rebuilt bool,
) (string, error) {
	merged, err := e.mergedChildren(ctx, tx, back.Key, held.Children)
	if err != nil {
		return "", err
	}
	work := held.Task
	if rebuilt {
		implementer, err := e.phaseRowOn(ctx, tx, back, w, claim.RoleImplementer)
		if err != nil {
			return "", err
		}
		work = task(back, at, implementer, pr, PhaseMove{HeldStart: held.Start, HeldReason: held.Reason, HeldWords: held.Words.Words()})
	}
	if merged != nil {
		work = texts.Joined(work, taskText(*merged))
	}
	return work, nil
}

// mergedChildren is the children-merged record (texts.ChildrenMergedRecord) of each of children,
// the children a wait of parent was on (record.ChildrenWait.Children), whose record stands at done
// with its pull request recorded merged, each with that pull request (owner/name#n), in the order
// the wait recorded them: what a task the return starts names of the children that merged during
// the wait, nil where none did. A child the daemon holds no record of, one that left the workflow
// another way, and one whose pull request did not merge is no child that merged.
func (e *Engine) mergedChildren(ctx context.Context, tx pgx.Tx, parent string, children []string) (*texts.ChildrenMergedRecord, error) {
	if len(children) == 0 {
		return nil, nil
	}
	records, err := e.store.IssuesOf(ctx, tx, e.cfg.Project, children)
	if err != nil {
		return nil, err
	}
	var done []string
	for _, child := range records {
		if child.Phase == phase.Done {
			done = append(done, child.Key)
		}
	}
	if len(done) == 0 {
		return nil, nil
	}
	prs, err := e.store.PullRequestsOf(ctx, tx, done)
	if err != nil {
		return nil, err
	}
	var named []texts.MergedChild
	for _, key := range children {
		if pr, ok := prs[key]; ok && pr.State == record.PullRequestMerged {
			named = append(named, texts.MergedChild{Child: key, PullRequest: pullRequestRef(pr)})
		}
	}
	if len(named) == 0 {
		return nil, nil
	}
	return &texts.ChildrenMergedRecord{TaskHead: texts.TaskHead{Kind: texts.ChildrenMerged, Issue: parent}, Merged: named}, nil
}

// KeepWaitChildren adds to the children issue's wait was on (record.ChildrenWait.Children) each of
// open, the children the admission pass finds open under it while it waits in awaiting_children
// (admit's childrenWaits), that the list does not hold yet: a child filed or released under the
// parent during the wait holds the wait as one the move named does, and the return names each of
// them that merged (ReturnFromChildren). It answers whether it wrote. It moves nothing and marks
// no movement, since the parent stays where it stands.
func (e *Engine) KeepWaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, open []record.OpenChild) (bool, error) {
	if issue.Phase != phase.AwaitingChildren || issue.ChildrenWait == nil {
		return false, nil
	}
	wait := *issue.ChildrenWait
	wait.Children = slices.Clip(wait.Children)
	for _, child := range open {
		if !slices.Contains(wait.Children, child.Key) {
			wait.Children = append(wait.Children, child.Key)
		}
	}
	if len(wait.Children) == len(issue.ChildrenWait.Children) {
		return false, nil
	}
	issue.ChildrenWait = &wait
	return true, e.WriteIssue(ctx, tx, issue)
}

// waitingRefusal refuses act — request_backward_move, sign_off or stop_task (actBackwardMove,
// actSignOff, actStopTask) — of requester on issue, which stands in awaiting_children
// (WAITING_ON_CHILDREN, dispatch://INFRA-3320 R11): each acts on a phase or on the task standing
// in one, and the parent stands in none, so none writes anything. The reason names the open
// children as the daemon reads them now, the start the parent holds and where the return takes it
// on w, the walk of its run, which the caller has read (goesBack). To the architect, whose
// sign-off, move back and stop these are, it ends with the architect's levers, which are the
// children, the sentence on a status not taken yet and the rules for ending a child
// (record.StatusNotTakenYet, record.EndChildRule), as every refusal over children still in the
// workflow does. A phase worker's move back is refused here before the guard reads its role
// (backward), and a worker acts on no child, so its refusal ends by naming the architect that does
// instead. A parent whose last open child has gone since the last admission pass is told that the
// next pass brings it back.
func (e *Engine) waitingRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, act architectAct, requester claim.Role) (intake.Result, error) {
	open, err := e.childrenOpen(ctx, tx, issue, nil)
	if err != nil {
		return intake.Result{}, err
	}
	held := phase.Phase("")
	if issue.ChildrenWait != nil {
		held = issue.ChildrenWait.Start
	}
	back := goesBack(held, record.ReturnStep(w.steps(), held))
	if len(open) == 0 {
		return refused(waitingOnChildren, fmt.Sprintf("%s waits in awaiting_children, holding the start of %s, and no Dispatch child of it is open now: at the next admission pass it %s. It stands in no phase that %s acts on, so this %s changed nothing",
			issue.Key, held, back, act, act)), nil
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

// goesBack is where the return takes a parent holding the start of held, as the refusals of an
// act on it say (waitingRefusal), back being the step the walk of its run returns that start to
// (record.ReturnStep): a held testing, reviewing or accepting to the first step of the walk after
// the implementer's, where that step stands at or before the held start, testing on today's line,
// unless its pull request merged during the wait (ReturnFromChildren); and to the held start
// itself where the walk holds no such step, where the start is a held planning or implementing,
// or where the pull request merged during the wait.
func goesBack(held, back phase.Phase) string {
	if back != held {
		return fmt.Sprintf("goes back to %s by itself, or to %s, the start it holds, if its pull request merged during the wait", back, held)
	}
	return fmt.Sprintf("goes back to %s, the start it holds, by itself", held)
}
