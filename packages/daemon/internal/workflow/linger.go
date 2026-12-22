package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// leave is an issue leaving the workflow for status (done, backlog, icebox, or triage). A root
// takes its tree with it into linger.
// A stacked merge does not delay the close. Only its production check waits for the merge
// that carries the change to the default branch.
// The root's production checks (openChecksIfMerged) open behind the linger's rows: the root's own
// IssueSuspend finishes without acting on the check's start (store.IssueSuspension's restarted
// fence), and the start resumes the checking role in the still-live pod. A child ends only itself:
// it leaves the table, its phase parked in done, so no transition or status write follows the
// human's move; the architect above it is told, and decides what the rest of its tree does, as the
// shipped daemon routes a child's close to the architect. A later todo re-enters the child. What
// becomes of the child's claims is the status's: a child parked in backlog, icebox or triage has
// every claim suspended with its session, for a later todo to resume; a child closed as done with
// no merge of its set in hand (close_root, a human's done) is finished, so each of its claims is
// closed (issue_close: retired, its session kept for a later todo). Its pod goes either way, and
// the disk it ran on with it, so its Sandbox is deleted either way (record.IssueSuspend), while
// its parent keeps running in a pod of its own. The one exception is a merged child parked while
// its check runs, in verifying or at done: it keeps its checking role and its pod, so the look
// finishes there and the check's close then retires that claim and frees the pod, and every other
// claim is suspended. A merged child closes on its checks once its production check closed in
// verifying; a person's done after a merge of its set can close it with that check still to open
// or open, which the close spares the checking role for (podFree, below). A project whose
// `production_check` is off checks nothing in production, so its merged child close is like any
// other done: every claim is closed and the Sandbox deleted with the pod and the disk it ran on.
// A done child set back to todo opens a new run, and each of its claims comes back on the session
// it kept when a start of its role reaches it: the architect's and the planner's at its next first
// phase start. Every claim above is one of Legion's own; the issue's Dispatch claim is the
// board's, and Dispatch releases one at a close alone, so every departure short of a close queues
// the row that releases it (record.ClaimRelease).
//
// A done opens the production check of each merge of the issue's run that the record admits
// (mergesOfRun), a linked pull request's included, each with its own merge: the merges GitHub made
// after the run began, the issue's own included (madeInRun), whatever order the daemon heard them
// in, and, where none counts, the merge the issue's snapshot names while the record holds it
// merged (heldSnapshotMerge). A check that stands for a merge already
// (checkStands), as one the issue's wait in verifying opened, is passed over, and no check replaces
// another of the run. closeCheckOfARunThatLeft reads the same merges. No merge opens a check while
// the issue is in the workflow, so a merge of a linked pull request that held the close, or that
// merged while the issue ran, gets its check here or in verifying. The retro reads the pull request
// of the issue's task that merges (taskPullRequest: the one a queued retro's run names, else the
// one record.Store.MergePullRequestRow ranks).
//
// A done is also where the retro of the issue's run is owed (retroAtClose): a run that started and
// had no retro row gets its retro after the close. The close spares the retro's agent, which holds
// the pod, so no IssueSuspend is written while it is spared, and it spares the checking role of a
// merged child, which holds the pod while that child's check of its generation and merge is still
// to open or open; a check that closed already, as one that closed while the child waited in
// verifying, leaves the pod to the close, which writes the one IssueSuspend where nothing else is
// spared (podFree); only a done opens the check. It opens the retro once its stops are queued
// (openRetroAfterClose); the retro's end stops that agent and writes the suspension
// (finishRetroAfterClose). A retro running at the close keeps its turn, and the agent of a retro
// after an earlier close that is still open is spared by any later move of the issue too. A root
// whose park lingered its tree leaves no second time, but its later done is the close that owes
// its retro.
//
// A claim the close spares that is in a turn of the issue's phase work is told that the phase
// work of that turn stops (tellKeptTurns): one role message to its own topic that names the
// status, who moved the issue (by) and when, and says that the retro follows where the claim is
// kept for one. The message ends with the sentence that it stops no task of the issue's retro or
// of a look, since it can reach a later turn. A claim whose turn is a retro or a production check's
// look is told nothing, nor is a claim the close stops, nor any claim of a root the operator's
// tree holds (leaveUnderOperator).
//
// A member's leave may be the last one a merged issue above it waited for: an issue whose pull
// request merged stands in verifying while any issue beneath it is in the workflow (its close's
// Beneath term, record.CloseFacts), and closes once nothing beneath it or open under it in Dispatch
// holds it and its checks pass. That is the tree root for a member of its tree, and any parent
// between them for a member below it, so the leave queues a read of the checks of every ancestor in
// verifying the departing issue stood beneath, which reads the children from Dispatch after the
// leave, and judges each of them (judgeClose). Every way a member stops holding one runs this
// function — a status moving to backlog, icebox, triage or done (dispatchIssue), a phase reaching
// done (transition), the architect's close_root, and LeaveUnslotted — and the controller's tick is
// the backstop. The child's check opens after that close, so its start row follows the linger's
// suspends and resumes the checking role as a root's own check does, rather than being stopped by
// them.
//
// Whatever the departure, the held start goes with the phase it was held in: an issue that leaves
// from awaiting_children stands at done holding nothing (record.Issue.ChildrenWait, the children
// of the wait among it, which the record's shape ties to that phase), as a held issue's hold goes
// with its leave, while the fact of its run that outlives the phase, the moment it last waited,
// stays on the record. A root a person moves to the backlog while it waits on its children leaves
// like any root moved to the backlog, and a person's todo re-admits it as a new generation
// (admit's readmit).
//
// Whatever the departure, the issue carries no mark of a slot released for a wait afterwards.
// The mark is the daemon's answer to "this issue was started and its row is gone because it
// waits on another issue" (record.Issue.ReleasedForWaitAt, which lists every write that clears
// it). Admission's release reads the project's live issues alone (admit's releaseSlots), and a
// child this function parks at phase.Done is in neither half of that read
// (record.Postgres.LiveIssues) and may never see its tree re-admitted, so without this write
// nothing would ever clear it. Left standing, a person's later todo would re-enter the issue
// carrying it, and the line would stand it among the issues whose work came back, at a moment
// from before the leave, rather than among the issues whose first phase can start, which are
// ordered by Dispatch rank (record.Waiting). The write is made whatever the record in hand says,
// because that copy may have been read before the release wrote the mark, and a departure is
// rare enough that one statement costs nothing.
//
// Nor does the pull request of any of its tasks keep a merge forward (clearMergeForward): the ask
// and its landing are of the run that is leaving, which ends the work of every task, and a run that
// comes back asks about a conflict afresh. This is the one place an issue leaves the workflow, so
// it is the one clear of a departure.
//
// The leave closes each open production check of an earlier run as not run before closing any
// claim, unless closeCheckOfARunThatLeft leaves it open for openCheck to replace.
// A root whose tree an operator holds leaves through leaveUnderOperator, which skips
// openChecksIfMerged. A check kept for replacement stays open in that branch.
// Closing the check does not write Dispatch status, close the issue, or suspend the pod.
// The leave decides those as it does for an issue with no check.
//
// A queued read with no reader can still fail and retry. A lane that already holds such a read
// checks again before it calls out whether anything still reads it (ChecksReadUsed; for the
// stacked carry read, whether the issue is still closed as done, StackedWaitsCanOpen).
func (e *Engine) leave(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string) error {
	if err := e.leaveSteps(ctx, tx, issue, status, by); err != nil {
		return err
	}
	return e.dropUnreadRows(ctx, tx, issue.Key, status)
}

// leaveSteps is every write of the leave but its drop of the reads nothing will use (leave).
func (e *Engine) leaveSteps(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string) error {
	e.logOnCommit(ctx, "workflow: issue left the workflow", "issue", issue.Key, "tree", issue.Tree, "status", status)
	if err := e.endSlotBinding(ctx, tx, &issue); err != nil {
		return err
	}
	if err := e.store.ClearReleasedForWait(ctx, tx, issue.Key); err != nil {
		return fmt.Errorf("clear the slot release of %s for what it waits on: %w", issue.Key, err)
	}
	if leaveSpendsStackedWaits(status) {
		if err := e.store.ClearStackedCheckWaits(ctx, tx, issue.Key); err != nil {
			return err
		}
	}
	if err := e.untellUnresumedChanges(ctx, tx, issue); err != nil {
		return err
	}
	if _, err := e.clearMergeForward(ctx, tx, issue.Key); err != nil {
		return err
	}
	if err := e.closeCheckOfARunThatLeft(ctx, tx, issue, status); err != nil {
		return err
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		if issue.Lingers() {
			// A root a park lingered leaves no second time, but a later done is its close, and
			// owes its run's retro as any close does (retroAtClose): its claims stand as the park
			// left them, and the retro's start resumes its agent.
			plan, err := e.retroAtClose(ctx, tx, issue, status)
			if err != nil {
				return err
			}
			// Nothing is stopped here, and every claim kept is a retro's agent.
			retro, err := e.keptRetroAgents(ctx, tx, issue, plan)
			if err != nil {
				return err
			}
			if err := e.tellKeptTurns(ctx, tx, issue, status, by, retro, runningRetroAgents(plan), ""); err != nil {
				return err
			}
			return e.openRetrosAfterClose(ctx, tx, issue, plan)
		}
		// A root whose step rests on an ancestor's approval ends here the wait that ancestor's
		// sign-off and close hold for it (dispatch://INFRA-3320, R8), whichever way it leaves, so
		// that ancestor's architect is told, and a step of it that waits on an ancestor's approval
		// request ends that wait with nobody told, so no approval opens it later (leaveBases).
		if err := e.leaveBases(ctx, tx, issue, status); err != nil {
			return err
		}
		if held, err := record.OperatorHoldsTree(ctx, e.store, tx, issue); err != nil || held {
			if err != nil {
				return err
			}
			return e.leaveUnderOperator(ctx, tx, issue, status)
		}
		// The root's retro is decided as it stands, before its linger writes it done.
		plan, err := e.retroAtClose(ctx, tx, issue, status)
		if err != nil {
			return err
		}
		if err := e.beginLinger(ctx, tx, issue, status, plan, by); err != nil {
			return err
		}
		if err := e.releaseParkedClaim(ctx, tx, issue, status); err != nil {
			return err
		}
		if status != "done" {
			return nil
		}
		if err := e.openRetrosAfterClose(ctx, tx, issue, plan); err != nil {
			return err
		}
		merges, _, err := e.mergesOfRun(ctx, tx, issue, "the leave")
		if err != nil {
			return err
		}
		paths, err := e.checkPathsAtClose(ctx, tx, merges)
		if err != nil {
			return err
		}
		return e.openChecksIfMerged(ctx, tx, issue, merges, paths, false)
	}
	// The child's retro is decided as it stands, before the leave writes it done, and so are the
	// merges whose checks the leave opens, as closeCheckOfARunThatLeft read them above: where the
	// child stands says whether its run began (mergesOfRun, madeInRun).
	plan, err := e.retroAtClose(ctx, tx, issue, status)
	if err != nil {
		return err
	}
	var merges []*record.PullRequest
	if status == "done" {
		if merges, _, err = e.mergesOfRun(ctx, tx, issue, "the leave"); err != nil {
			return err
		}
	}
	// The leave ends the child's task with its run, where it stands (endTaskWithLeave).
	if issue.Phase != phase.Done {
		if err := e.endTaskWithLeave(ctx, tx, &issue, status); err != nil {
			return err
		}
	}
	// A done of a child with a merge of its run (merges) is its close. Only the close reads the
	// path each merge's check takes (checkPathsAtClose), since only the close opens the checks or
	// records their wait.
	paths, err := e.checkPathsAtClose(ctx, tx, merges)
	if err != nil {
		return err
	}
	// Bind a newly opened check before deciding which existing claims the child can release.
	if len(merges) != 0 {
		lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
		if err != nil {
			return err
		}
		if err := e.openChecksIfMerged(ctx, tx, issue, merges, paths, lingers); err != nil {
			return err
		}
	}
	op := record.SuperviseOp("suspend")
	if status == "done" {
		op = "issue_close"
	}
	// A park can keep several checkers just as a close can. An unopened stacked
	// check also keeps its task's worker until the carrier merge arrives.
	retro, err := e.keptRetroAgents(ctx, tx, issue, plan)
	if err != nil {
		return err
	}
	checks, err := e.store.ProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var checking []claim.Token
	var finished []record.RoleRunKey
	for _, check := range checks {
		if !check.Open() && (status != "done" || ofRunBefore(check, issue.Generation)) {
			continue
		}
		worker, err := checkWorker(ctx, e.store, tx, issue, check)
		if err != nil {
			return err
		}
		if check.Open() {
			checking = spareClaim(checking, worker)
		} else if worker != "" {
			finished = append(finished, record.RunKey(worker, issue, check.Role))
		}
	}
	if role := e.checkRole(); role != "" {
		for i, path := range paths {
			if path.waitFor == "" || path.carrier != nil {
				continue
			}
			task := merges[i].Task
			if task == "" {
				task, err = e.mergingTask(ctx, tx, issue)
				if err != nil {
					return err
				}
			}
			if task == "" {
				// No task owns the future production work; keep the configured
				// slot until that merge binds its checker.
				worker, err := claimOf(issue, role, "")
				if err != nil {
					return err
				}
				checking = spareClaim(checking, worker)
				continue
			}
			worker, err := checkWorker(ctx, e.store, tx, issue, record.ProductionCheck{
				Role: role, Generation: issue.Generation, Task: task,
			})
			if err != nil {
				return err
			}
			checking = spareClaim(checking, worker)
		}
	}
	spared := slices.Clone(retro)
	for _, worker := range checking {
		spared = spareClaim(spared, worker)
	}
	// A finished check may already have retired its worker. Do not queue the same
	// close again, but do not count that worker as keeping the child's pod alive.
	except := spared
	if len(finished) != 0 {
		runs, err := e.store.RoleRuns(ctx, tx, finished)
		if err != nil {
			return err
		}
		for token, run := range runs {
			if checkerRetirementStands(run) {
				except = spareClaim(except, token)
			}
		}
	}
	if err := e.everyClaim(ctx, tx, issue, op, fmt.Sprintf("%s is %s", issue.Key, status), except...); err != nil {
		return err
	}
	if err := e.tellKeptTurns(ctx, tx, issue, status, by, retro, runningRetroAgents(plan), checking...); err != nil {
		return err
	}
	if err := e.releaseParkedClaim(ctx, tx, issue, status); err != nil {
		return err
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return err
	}
	above := record.Above(issue, members)
	var root *record.Issue
	for i := range members {
		if members[i].Key == issue.Tree {
			root = &members[i]
			break
		}
	}
	if root == nil {
		return fmt.Errorf("suspend issue %s: tree root %s is not recorded", issue.Key, issue.Tree)
	}
	// The last open check or retro suspends the pod when it ends.
	if len(spared) == 0 {
		if err := e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{
			Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun(),
		}); err != nil {
			return err
		}
	}
	kind := record.NoticeKind("child-status")
	if status == "done" {
		kind = "child-closed"
	}
	openNames, err := e.toldPullRequests(ctx, tx, issue)
	if err != nil {
		return err
	}
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: kind, Role: claim.RoleArchitect, Reason: leftNotice(issue, status, openNames, members)}); err != nil {
		return err
	}
	// This departure may be the last one any merged ancestor of the issue waited for, and not
	// only the tree root's: the wait reads the issues beneath an issue (record.OpenBeneath), so a
	// child that merged before the grandchild under it stands in verifying too. Each ancestor in
	// verifying has its checks read again, which reads its children from Dispatch after this leave
	// (D15), and is judged on what it holds now. Each ancestor's record is read again rather than
	// taken from the snapshot above, because closing the nearest one leaves (closeOnChecks's own
	// leave) and may close the ones above it on the way. The same departure may be the last one an
	// ancestor held before its retro waited for, a parent whose last step is not the owner's
	// acceptance (record.HoldForChildren): the fact's settle starts its retro (settleBeside's
	// StartHeldRetro, or the workflow core's releaseHeldRetro where the fact wrote the ancestor),
	// as it does for every other change of what stands beneath it. An ancestor whose last take a pull
	// request of its set holds in merging waits for that pull request, which no departure moves: the
	// workflow core takes the merge once that pull request stops holding it (recheckMerges).
	for _, ancestor := range above {
		current, err := e.store.Issue(ctx, tx, ancestor.Key)
		if err != nil {
			return err
		}
		if current == nil || current.Phase != phase.Verifying {
			continue
		}
		if err := e.askCloseRead(ctx, tx, *current); err != nil {
			return err
		}
		if err := e.judgeClose(ctx, tx, *current); err != nil {
			return err
		}
	}
	return e.openRetrosAfterClose(ctx, tx, issue, plan)
}

// The production check of a close at done still needs the merge that carries its change.
func leaveSpendsStackedWaits(status string) bool { return status != record.DoneStatus }

// Admission records the observed status after the workflow. A close at done still holds its
// earlier status here, but its production check already needs the carry read it queued.
// Deleting a leased row would not stop a call already on the wire; its lane would log it as
// a row another lane finished.
func (e *Engine) dropUnreadRows(ctx context.Context, tx pgx.Tx, key, status string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	used, err := ChecksReadUsed(ctx, e.store, tx, *issue)
	if err != nil {
		return err
	}
	if !used {
		if err := e.dropWaitingRows(ctx, tx, *issue, status, record.OutboxKindCloseRead,
			"workflow: an issue that left the workflow drops the read of its checks that waits to run; nothing reads it"); err != nil {
			return err
		}
	}
	if leaveSpendsStackedWaits(status) {
		if err := e.dropWaitingRows(ctx, tx, *issue, status, record.OutboxKindStackedCarryRead,
			"workflow: an issue that left the workflow drops the stacked carry read that waits to run; the leave spent its waits"); err != nil {
			return err
		}
	}
	return e.dropUnwaitedBasisSeeds(ctx, tx, key)
}

// After a refused delete, the next read would return the same row. The record's and the
// leave's statuses can differ because admission records the observation after the workflow.
func (e *Engine) dropWaitingRows(ctx context.Context, tx pgx.Tx, issue record.Issue, status string, kind record.OutboxKind, line string) error {
	for {
		row, found, err := e.store.OutboxWaiting(ctx, tx, issue.Key, kind)
		if err != nil || !found {
			return err
		}
		dropped, err := e.store.DropOutboxRow(ctx, tx, row)
		if err != nil || !dropped {
			return err
		}
		e.logOnCommit(ctx, line, "issue", issue.Key, "row", row.ID, "attempts", row.Attempts, "phase", issue.Phase, "status", issue.Status,
			"leave", status)
	}
}

// dropUnwaitedBasisSeeds deletes each read of an ancestor's approval request of key that waits to
// run where no step of key waits on that request at the seed's registration and generation in a
// step the deployment gates, the one fence the read's fact applies under (pendingBasisRead). It
// stops at the first seed a step still waits on, at a row it cannot decode, and where the store
// refuses a delete: the seed's executor asks the same question of any row behind it.
func (e *Engine) dropUnwaitedBasisSeeds(ctx context.Context, tx pgx.Tx, key string) error {
	for {
		row, found, err := e.store.OutboxWaiting(ctx, tx, key, record.OutboxKindPendingBasisSeed)
		if err != nil || !found {
			return err
		}
		payload, err := record.DecodeOutboxPayload(row)
		seed, ok := payload.(record.PendingBasisSeed)
		if err != nil || !ok {
			return nil
		}
		waits, err := PendingBasisSeedWaits(ctx, e.store, tx, key, seed)
		if err != nil {
			return err
		}
		if waits && e.gatesStep(seed.Step.OrSpec()) {
			return nil
		}
		dropped, err := e.store.DropOutboxRow(ctx, tx, row)
		if err != nil || !dropped {
			return err
		}
		e.logOnCommit(ctx, "workflow: an issue that left the workflow drops the pending-basis seed no step waits on",
			"issue", key, "row", row.ID, "step", seed.Step, "ask", seed.Ask)
	}
}

// leaveState is the state the task of w is in once its issue leaves the workflow at status: done
// where the status is done, which is a merged pull request's close and a person's close alike, and
// left at any other status (backlog, icebox, triage), where the issue goes out before its task is
// done. Either way the task keeps its place. A task that already left at an earlier leave of its
// run, done or left, keeps the state that leave wrote, since nothing moves it again.
func leaveState(w Walk, status string) record.TaskState {
	switch {
	case w.State == record.TaskDone || w.State == record.TaskLeft:
		return w.State
	case status == "done":
		return record.TaskDone
	}
	return record.TaskLeft
}

// endTaskWithLeave writes issue out of the workflow at status: each task of its run ends where it
// stands, in the state its leave gives it (endTasks), which writes the issue's own state done
// from its tasks, and its wait on a person and the start it held while it waited on its children
// (record.Issue.ChildrenWait) are cleared, in the caller's transaction (WriteIssue, where the
// issue stands where its tasks and its own state put it: done), whatever the plan's count of
// tasks. Every leave ends its tasks here: a child's (leave), a root's that begins its linger
// (beginLinger) and a waiting root's while the operator runs a tree under its key
// (leaveUnderOperator). issue is the caller's record, which it writes with any field it set, and
// which stands as written after: the issue itself, read for none of its tasks.
func (e *Engine) endTaskWithLeave(ctx context.Context, tx pgx.Tx, issue *record.Issue, status string) error {
	if err := e.endTasks(ctx, tx, issue, phase.Done, status); err != nil {
		return err
	}
	issue.SetChildrenWait(nil)
	issue.Awaiting = nil
	return e.WriteIssue(ctx, tx, *issue)
}

// endTasks ends each task of issue's run where it stands, in the state a leave at status gives it,
// with the phase to (moveTask on each task's scope, leaveState), at the place the task stands
// (Walk.Place), whether to is done or verifying, on the scopes read on issue as the caller passes
// it. A bulk end replaces any earlier verifying with the state the caller requested, regardless
// of which task moves last. The last move reads that state from every task as the moves leave
// them (moveTask): to's own once each task is done or left.
func (e *Engine) endTasks(ctx context.Context, tx pgx.Tx, issue *record.Issue, to phase.Phase, status string) error {
	scopes, err := e.scopes(ctx, tx, *issue)
	if err != nil {
		return err
	}
	for i := range scopes {
		s := &scopes[i]
		s.issue.OwnState = record.IssueStateNone
		if err := e.moveTask(ctx, tx, s, to, s.walk.Place, leaveState(s.walk, status)); err != nil {
			return err
		}
		// The issue stands where the last move left its running steps and its own state, read
		// fresh after it.
		issue.Running, issue.OwnState = s.issue.Running, s.issue.OwnState
	}
	return nil
}

// releaseParkedClaim queues the row that clears the issue's Dispatch claim when the issue is
// parked rather than closed: Dispatch releases a claim at a close alone. The row carries
// nothing of the holder, which it reads with the issue's record when it runs.
func (e *Engine) releaseParkedClaim(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	if status == "done" {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.ClaimRelease{})
}

// toldPullRequests is each pull request of issue's set (pullRequestSet: each of its tasks' and each
// it links, in any repository) that is open, as owner/name#number, in the set's order of
// repositories and numbers: what the notice of a child's leave names (leftNotice,
// dispatch://INFRA-5910 decision 21).
func (e *Engine) toldPullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]string, error) {
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var open []string
	for _, pr := range set {
		if pr.State == record.PullRequestOpen {
			open = append(open, prName(pr.Repo, pr.Number))
		}
	}
	return open, nil
}

// leftNotice is the reason of the child-closed or child-status notice that tells the architect
// above child that it left the workflow at status (leave). It starts with "<KEY> is <status>",
// and it names after that what the move leaves for that architect to act on
// (dispatch://INFRA-3178/spec R4). The first is each pull request of the child's set that is
// still open, named by toldPullRequests. Leaving the workflow does not close those requests.
// The second is each recorded issue under the child that is not
// done, with its status, in key order: the move ends the child alone, so an issue under it in the
// workflow runs on, and one out of the workflow stays out (record.Beneath, over members, the
// tree's records). A child with nothing to name gets the first sentence alone, so every reader of
// that bare reason stays valid. The record holds no state that says a pull request is in the merge
// queue (the daemon hears only GitHub's removal from it, intake.PullRequestDequeued), so the
// notice cannot say so.
func leftNotice(child record.Issue, status string, names []string, members []record.Issue) string {
	reason := fmt.Sprintf("%s is %s", child.Key, status)
	switch {
	case len(names) == 1:
		reason += fmt.Sprintf(". Its pull request %s is open", names[0])
	case len(names) > 1:
		reason += fmt.Sprintf(". Its pull requests %s and %s are open", strings.Join(names[:len(names)-1], ", "), names[len(names)-1])
	}
	under := record.Beneath(child, members)
	slices.SortFunc(under, func(a, b record.Issue) int { return strings.Compare(a.Key, b.Key) })
	var open []string
	for _, member := range under {
		if member.Status != record.DoneStatus {
			open = append(open, fmt.Sprintf("%s (%s)", member.Key, member.Status))
		}
	}
	if len(open) > 0 {
		reason += ". Under it, not done: " + strings.Join(open, ", ")
	}
	return reason
}

// leaveUnderOperator takes a waiting root out of the workflow while the operator runs a tree under
// its key: its record's phase is done, so todo with the label re-admits it as a closed root's does,
// and its task, where it has one, ends as a leave's does. Its claims, its pod and its tree's
// cleanup are the operator's, which share the root's tokens and names, so no suspend,
// IssueSuspend, linger close or disarm is queued for the workflow's record, and the workflow never
// ran a phase of it to check in production. The one row it queues is the move's Dispatch claim
// release (releaseParkedClaim), as every move short of a close does: it releases nothing while the
// operator holds the tree, and writes why into the root's record (operator-tree), so a role that
// reads the record learns why the claim stays; and if the operator's hold has ended by the time it
// runs, it judges the claim as any move's row does.
func (e *Engine) leaveUnderOperator(ctx context.Context, tx pgx.Tx, root record.Issue, status string) error {
	e.logOnCommit(ctx, "workflow: a waiting root left the workflow while the operator runs a tree under its key; the operator's tree is left alone",
		"issue", root.Key, "tree", root.Tree, "status", status)
	// The record's phase is done, and its task ends with its run where it stands, as every leave's
	// does (endTaskWithLeave), though the workflow never started it: the operator's tree runs the
	// work under this key. A todo re-admits it as a closed root's does.
	if err := e.endTaskWithLeave(ctx, tx, &root, status); err != nil {
		return err
	}
	return e.releaseParkedClaim(ctx, tx, root, status)
}

// LeaveUnslotted takes out of the workflow a root admission found in it with neither a slot nor a
// place in the waiting line (admit's releaseUnslotted), as a status leaving todo takes a waiting root
// out (leave, at the status the root stands at): its phase is done and its tree lingers, so nothing
// starts for it, and a todo with the label re-admits it as a lingering root's does. That status is
// the move, so no status write the daemon queued before it lands over it, as for any move out of
// the workflow (dispatchIssue).
func (e *Engine) LeaveUnslotted(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	if err := e.store.DropStatusWrites(ctx, tx, root.Key); err != nil {
		return err
	}
	return e.leave(ctx, tx, root, root.Status, "Legion's admission")
}

// checkPathsAtClose finds, for each merge of merges, merged pull requests of the issue's run
// (mergesOfRun), what its check will use or wait for before the close retires claims: a merge into
// a base that is not another issue's branch carries itself, and a merge into another issue's
// branch follows the later merges of that branch (stackedMergePath).
func (e *Engine) checkPathsAtClose(ctx context.Context, tx pgx.Tx, merges []*record.PullRequest) ([]stackedCheckPath, error) {
	paths := make([]stackedCheckPath, len(merges))
	for at, pr := range merges {
		if !pr.MergedIntoIssueBase {
			paths[at].carrier = pr
			continue
		}
		path, err := e.stackedMergePath(ctx, tx, pr)
		if err != nil {
			return nil, err
		}
		paths[at] = path
	}
	return paths, nil
}

// mergesOfRun is each merge of issue's set that the record admits as a merge of its run, each own
// pull request of a task that merges first (record.Store.MergePullRequestRows: each task of its plan
// that merges by itself, in task id order, and the one task of a run with no plan rows) and then the
// set's in its order (pullRequestSet), and the row the issue's merge snapshot names (snapshotRow),
// nil for none. A merge counts where GitHub made it in the run (madeInRun); an own row counts also
// where it merged as its task's own (record.PullRequest.MergedAsOwn) whatever its date, since the
// at-merge rule records the own merge of a task standing at its merge as the run's whenever GitHub
// made it (earlierRunChange), and a merged own row the clear leaves is this generation's. A merge of
// another pull request of the set counts only where it went into no other issue's branch
// (record.PullRequest.MergedIntoIssueBase) and is no task's but one that merges. Where none counts,
// the merge the snapshot names, while the record holds its row merged, is the run's one merge
// (heldSnapshotMerge), whose reader names the caller in its log line. Each merge it answers opens a
// production check of its own (the leave, openChecksInVerifying), and the newest of them is the
// merge snapshot (newestMergeOfRun).
func (e *Engine) mergesOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, reader string) ([]*record.PullRequest, *record.PullRequest, error) {
	owns, err := e.store.MergePullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	return e.mergesOfRunWithOwn(ctx, tx, issue, owns, reader, false)
}

// mergesOfRunWithOwn is mergesOfRun over owns, the own pull requests of the tasks that merge as the
// caller read them, nil where the caller knows none counts. An owner's plan counts only links
// named by a run. A sole merge task with no implementation or own pull request can instead take
// a linked merge without a run naming it (allowUnnamedLinks). Other rows of a task count only
// where its own row counts and a run named the row.
func (e *Engine) mergesOfRunWithOwn(ctx context.Context, tx pgx.Tx, issue record.Issue, owns []record.PullRequest, reader string, allowUnnamedLinks bool) ([]*record.PullRequest, *record.PullRequest, error) {
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, nil, err
	}
	var snapshot *record.PullRequest
	for at := range owns {
		if snapshot = e.snapshotRow(issue, &owns[at], nil); snapshot != nil {
			break
		}
	}
	if snapshot == nil {
		snapshot = e.snapshotRow(issue, nil, set)
	}
	var merges []*record.PullRequest
	for at := range owns {
		if own := &owns[at]; own.State == record.PullRequestMerged && ownMergeOfRun(own, issue, run) {
			merges = append(merges, own)
		}
	}
	ownTask := func(task string) bool {
		return slices.ContainsFunc(owns, func(own record.PullRequest) bool { return own.Task == task })
	}
	isOwn := func(pr record.PullRequest) bool {
		return slices.ContainsFunc(owns, func(own record.PullRequest) bool { return e.samePullRequest(own, pr) })
	}
	var named []record.RunPullRequest
	var readPlan, planned, unnamedSnapshot bool
	namedByRun := func(pr *record.PullRequest) (bool, error) {
		if !readPlan {
			var err error
			if named, planned, err = e.store.PlanRunPullRequests(ctx, tx, issue.Key); err != nil {
				return false, err
			}
			readPlan = true
		}
		return runNamesPullRequest(named, e.cfg.RepositoryRenames.Same, pr.Repo, pr.Number), nil
	}
	for at := range set {
		pr := &set[at]
		if pr.State != record.PullRequestMerged || isOwn(*pr) {
			continue
		}
		switch {
		case pr.Linked && !allowUnnamedLinks:
			ok, err := namedByRun(pr)
			if err != nil {
				return nil, nil, err
			}
			if planned && !ok {
				unnamedSnapshot = unnamedSnapshot || pr == snapshot
				continue
			}
		case !pr.Linked && pr.Task != "" && ownTask(pr.Task):
			ok, err := namedByRun(pr)
			if err != nil {
				return nil, nil, err
			}
			if !ok {
				continue
			}
		}
		otherTask := pr.Task != "" && !ownTask(pr.Task)
		if pr.MergedIntoIssueBase || otherTask || !madeInRun(pr, false, issue, run) {
			continue
		}
		merges = append(merges, pr)
	}
	if len(merges) == 0 && !unnamedSnapshot {
		if held := e.heldSnapshotMerge(ctx, issue, snapshot, reader); held != nil {
			merges = append(merges, held)
		}
	}
	return merges, snapshot, nil
}

// newestMergeOfRun is the merge of issue's run (mergesOfRun) that GitHub made last (mergedAfter),
// nil for none: the merge a move into verifying, and a merge of the set while the issue waits
// there, write as its merge snapshot (keepMergeOfRun), at which the close reads its checks.
// applied, the merge the move happens at, breaks a tie of merge times, and the merge the snapshot
// names does where applied is nil.
func (e *Engine) newestMergeOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, applied *record.PullRequest) (*record.PullRequest, error) {
	merges, snapshot, err := e.mergesOfRun(ctx, tx, issue, "the merge snapshot")
	if err != nil {
		return nil, err
	}
	return e.newestMerge(merges, applied, snapshot), nil
}

func (e *Engine) newestMerge(merges []*record.PullRequest, applied, snapshot *record.PullRequest) *record.PullRequest {
	if applied == nil {
		applied = snapshot
	}
	var newest *record.PullRequest
	for _, pr := range merges {
		if newest == nil || e.mergedAfter(pr, newest, applied) {
			newest = pr
		}
	}
	return newest
}

// heldSnapshotMerge is the merged row issue's merge snapshot names, for a run where no merge counts.
func (e *Engine) heldSnapshotMerge(ctx context.Context, issue record.Issue, snapshot *record.PullRequest, reader string) *record.PullRequest {
	if snapshot == nil || snapshot.State != record.PullRequestMerged {
		return nil
	}
	e.logOnCommit(ctx, "workflow: no merge of the issue's run counts, so the merge its snapshot names, which the record holds merged, is its merge as on main (D10)",
		"issue", issue.Key, "tree", issue.Tree, "reader", reader, "pullRequest", prName(snapshot.Repo, snapshot.Number), "mergeCommit", snapshot.MergeSHA,
		"mergedAt", snapshot.MergedAt)
	return snapshot
}

// runStart is the start of issue's run at started, moved back to the earliest merge of its set.
func (e *Engine) runStart(ctx context.Context, tx pgx.Tx, issue record.Issue, started time.Time) (time.Time, error) {
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return time.Time{}, err
	}
	for at := range set {
		if set[at].State != record.PullRequestMerged {
			continue
		}
		if made := set[at].MergedAt; madeBeforeStart(made, started) {
			started = made
		}
	}
	return started, nil
}

// snapshotRow is the row of own, the issue's own pull request, or of set that issue's merge
// snapshot names (record.Issue.Merge: the same repository and number), nil for none.
func (e *Engine) snapshotRow(issue record.Issue, own *record.PullRequest, set []record.PullRequest) *record.PullRequest {
	if !issue.Merge.Merged() {
		return nil
	}
	names := func(pr record.PullRequest) bool {
		return pr.Number == issue.Merge.Number && e.sameRepository(pr.Repo, issue.Merge.Repo)
	}
	if own != nil && names(*own) {
		return own
	}
	for at := range set {
		if names(set[at]) {
			return &set[at]
		}
	}
	return nil
}

// keepMergeOfRun writes merge as issue's merge snapshot and answers whether that changed the snapshot.
func (e *Engine) keepMergeOfRun(ctx context.Context, tx pgx.Tx, issue *record.Issue, merge record.PullRequest) (bool, error) {
	before := issue.Merge
	if _, err := e.store.PutMergeSnapshot(ctx, tx, issue.Key, e.mergeOf(*issue, merge)); err != nil {
		return false, err
	}
	fresh, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil || fresh == nil {
		return false, err
	}
	issue.Merge = fresh.Merge
	return issue.Merge.Number != before.Number || issue.Merge.SHA != before.SHA || !e.sameRepository(issue.Merge.Repo, before.Repo), nil
}

// madeInRun says whether GitHub made the merge of pr in issue's run.
func madeInRun(pr *record.PullRequest, own bool, issue record.Issue, run *record.RunRetro) bool {
	return changedInRun(pr.MergedAt, own, issue, run)
}

// ownMergeOfRun says whether pr, the issue's own merged row, is a merge of issue's run: GitHub made
// it in the run (madeInRun), or it merged as its task's own whatever its date
// (record.PullRequest.MergedAsOwn). The leave (mergesOfRun) and the door of a done
// (mergedThisGeneration) both count the own row by it.
func ownMergeOfRun(pr *record.PullRequest, issue record.Issue, run *record.RunRetro) bool {
	return madeInRun(pr, true, issue, run) || pr.MergedAsOwn
}

// changedInRun says whether a change GitHub made at made to a pull request of issue's set is of its run.
func changedInRun(made time.Time, own bool, issue record.Issue, run *record.RunRetro) bool {
	if made.IsZero() {
		return true
	}
	if run == nil {
		return own || !closableAtPhase(issue.Phase)
	}
	return !madeBeforeStart(made, run.StartedAt)
}

// madeBeforeStart says whether made is before start, compared to the second, the precision of GitHub's times.
func madeBeforeStart(made, start time.Time) bool {
	return !made.IsZero() && made.Before(start.Truncate(time.Second))
}

// mergedAfter says whether GitHub merged pr after other, whatever order the daemon heard them in.
func (e *Engine) mergedAfter(pr, other, applied *record.PullRequest) bool {
	if order := record.CompareMergeTimes(pr, other); order != 0 {
		return order > 0
	}
	if applied != nil && (e.samePullRequest(*applied, *pr) || e.samePullRequest(*applied, *other)) {
		return e.samePullRequest(*applied, *pr)
	}
	return pr.ChangedAfter(other)
}

// openChecksIfMerged opens, for each merge of merges, the merged pull requests of issue's run
// (mergesOfRun), a production check of its own on the merge that carries it (paths,
// checkPathsAtClose) when the project checks production. A merge whose carrier is still owed
// records a wait on its pull request, only when a checking role is configured: a wait comes only
// of the issue's own merge, since mergesOfRun passes over any other merge into another issue's
// branch. A wait on a branch of another task of an issue whose merging task already merged
// into its default branch after the wait's time is read at once (carryIfAlreadyMerged), since that
// merge's event came before the wait stood. A merge with neither a carrier nor a wait records
// nothing, and its missing path is logged where the project checks production. A path a merge into
// a join branch strands (stackedCheckPath.stranded) records nothing either: the merge notice of
// pr's own merge into a join branch told the architect so (otherIssueBaseReason), and a later merge
// into a join branch of a base that pr's change went on through is told now (strandedNotice).
func (e *Engine) openChecksIfMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, merges []*record.PullRequest, paths []stackedCheckPath, wake bool) error {
	for at, pr := range merges {
		path := paths[at]
		switch {
		case path.stranded != nil:
			if path.stranded.Repo == pr.Repo && path.stranded.Number == pr.Number {
				continue
			}
			if err := e.strandedNotice(ctx, tx, issue, pr.Branch, path.stranded); err != nil {
				return err
			}
		case path.waitFor != "" && e.checkRole() != "":
			e.logOnCommit(ctx, "workflow: production check waits for a later merge to carry the change past other issues' branches",
				"issue", issue.Key, "pullRequest", pr.Number, "base", path.waitFor, "defaultBranch", issue.DefaultBranch)
			wait := record.StackedCheckWait{Issue: issue.Key, Branch: pr.Branch, Base: path.waitFor, After: path.after}
			if err := e.store.SetStackedCheckWait(ctx, tx, wait.Issue, wait.Branch, wait.Base, wait.After); err != nil {
				return err
			}
			if err := e.carryIfAlreadyMerged(ctx, tx, issue, wait); err != nil {
				return err
			}
		case path.carrier != nil:
			if err := e.openTaskCheck(ctx, tx, issue, pr.Task, e.carriedMerge(issue, *path.carrier), wake); err != nil {
				return err
			}
		case e.checkRole() != "":
			e.logOnCommit(ctx, "workflow: the recorded merges could not be followed, so no production check opened",
				"issue", issue.Key, "pullRequest", pr.Number, "base", pr.Base, "defaultBranch", issue.DefaultBranch, "mergedAt", pr.MergedAt)
		}
	}
	return nil
}

// closeCheckOfARunThatLeft closes each open production check of an earlier run as not run.
// On done, it keeps such a check open for replacement where the same leave opens the check of a
// merge of its run (mergesOfRun: a merge GitHub made in the new run, or the issue's own in a run
// with no recorded start) on a merge that is not the earlier check's: that opening closes it and
// names the merge that replaced it (openCheck, closeEarlierChecks). Each merge's check path can use
// that merge or, for a stacked merge of the issue's own, a later merge of the base that carries the
// change out of other issues' branches (checkPathsAtClose). A wait or a missing path opens no
// check, so it replaces none. A stacked merge (record.PullRequest.MergedIntoIssueBase) is no merge
// of the issue, so it is never read as the issue's merge (mergeOf): only its check path is read.
// A root whose tree an operator holds leaves through leaveUnderOperator, which skips
// openChecksIfMerged. A check kept for replacement stays open in that branch.
//
// markCheckClosed ends the check and its look's task, but does not write Dispatch status, close
// the issue, or suspend the pod. The leave decides those. An issue whose generation did not
// increase, such as a done child that a person parks and sets done again, keeps its check.
func (e *Engine) closeCheckOfARunThatLeft(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	checks, err := e.earlierRunsOpenChecks(ctx, tx, issue)
	if err != nil || len(checks) == 0 {
		return err
	}
	var merges []*record.PullRequest
	var opened []record.Merge
	if status == record.DoneStatus {
		if merges, _, err = e.mergesOfRun(ctx, tx, issue, "the leave"); err != nil {
			return err
		}
		paths, err := e.checkPathsAtClose(ctx, tx, merges)
		if err != nil {
			return err
		}
		for _, path := range paths {
			if path.carrier != nil {
				opened = append(opened, e.carriedMerge(issue, *path.carrier))
			}
		}
	}
	for _, check := range checks {
		if slices.ContainsFunc(opened, func(merge record.Merge) bool { return !e.checksMerge(check, merge) }) {
			continue
		}
		message := "workflow: production check of a run that left with no merge closes as not run"
		if slices.ContainsFunc(merges, func(pr *record.PullRequest) bool {
			return pr.MergedIntoIssueBase || !e.checksMerge(check, e.mergeOf(issue, *pr))
		}) {
			message = "workflow: production check closes as not run because the new run's merge opens no check now"
		}
		e.logOnCommit(ctx, message, "issue", issue.Key, "mergeCommit", check.MergeSHA, "status", status,
			"generation", issue.Generation, "openedGeneration", check.OpenedGeneration)
		if err := e.markCheckClosed(ctx, tx, &check, record.CheckNotRun, ""); err != nil {
			return err
		}
	}
	return nil
}

// judgedMerge is what a judge of the wait of an issue's merge found (judgeMergeWait): whether a
// merge in hand moved the issue on, a task's take the workflow core made (recheckMerges), or out
// of verifying for an issue that waited there (judgeVerifyingSet), and the links of its set that
// hold it (setHolds). Both are empty where no merge in hand was judged: an issue none of whose tasks
// awaits its merge, or whose tasks' merges are not met. waits marks a merge in hand held only by this
// process's boot, in merging or verifying, until the boot has taken the links of the running issues
// (AwaitBoot). The boot's sweep moves it on as this judge would have.
type judgedMerge struct {
	moved bool
	holds []heldLink
	waits bool
}

// judgeMergeWait judges again the wait of the issue keyed key on the pull requests of its set: an
// issue in verifying on its set (judgeVerifyingSet), else the merge of each of its tasks that awaits
// it, or the issue-final decision where it can decide (recheckMerges), so the link change of an issue
// whose tasks still work loads no workflow core.
func (e *Engine) judgeMergeWait(ctx context.Context, tx pgx.Tx, key string, applied *record.PullRequest, why string) (judgedMerge, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return judgedMerge{}, err
	}
	if issue.Phase == phase.Verifying {
		return e.judgeVerifyingSet(ctx, tx, *issue, applied, why)
	}
	return e.recheckMerges(ctx, tx, *issue, applied, why)
}

// judgeVerifyingSet judges again the set of issue, which waits in verifying, at a fact of that set.
func (e *Engine) judgeVerifyingSet(ctx context.Context, tx pgx.Tx, issue record.Issue, applied *record.PullRequest, why string) (judgedMerge, error) {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return judgedMerge{}, err
	}
	held, err := storedWaitOf(issue)
	if err != nil {
		return judgedMerge{}, err
	}
	if len(holds) == 0 {
		merge, err := e.newestMergeOfRun(ctx, tx, issue, applied)
		if err != nil {
			return judgedMerge{}, err
		}
		if merge != nil {
			changed, err := e.keepMergeOfRun(ctx, tx, &issue, *merge)
			if err != nil {
				return judgedMerge{}, err
			}
			if changed {
				e.logOnCommit(ctx, "workflow: a merge of the set that GitHub made later is the merge an issue in verifying waits on", "issue", issue.Key,
					"pullRequest", prName(merge.Repo, merge.Number), "mergeCommit", issue.Merge.SHA, "why", why)
				return judgedMerge{}, e.reenterVerifying(ctx, tx, issue)
			}
		}
	}
	if err := e.judgeClose(ctx, tx, issue); err != nil {
		return judgedMerge{}, err
	}
	now, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil {
		return judgedMerge{}, err
	}
	if now == nil || now.Phase != phase.Verifying {
		return judgedMerge{moved: true, holds: holds}, nil
	}
	if len(holds) == 0 && len(held.PullRequests) > 0 {
		e.logOnCommit(ctx, "workflow: the last pull request that held the close of an issue in verifying holds it no more; its checks are read again at once",
			"issue", issue.Key, "held", len(held.PullRequests), "why", why)
		if err := e.askCloseRead(ctx, tx, *now); err != nil {
			return judgedMerge{}, err
		}
	}
	if len(holds) == 0 {
		waits, err := e.awaitsBoot(ctx, tx)
		if err != nil {
			return judgedMerge{}, err
		}
		if waits {
			view, err := e.closeWait(ctx, tx, *now)
			if err != nil {
				return judgedMerge{}, err
			}
			return judgedMerge{waits: view.wait.Done()}, nil
		}
	}
	return judgedMerge{holds: holds}, nil
}

// reenterVerifying enters issue, which waits in verifying, into it again at its changed merge snapshot.
func (e *Engine) reenterVerifying(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if err := e.closeEarlierCheck(ctx, tx, issue); err != nil {
		return err
	}
	now := e.now()
	entering, err := enteredAt(issue, now)
	if err != nil {
		return err
	}
	view, err := e.closeWaitFrom(ctx, tx, issue, entering)
	if err != nil {
		return err
	}
	if err := e.enterWait(&issue, view, nil, now); err != nil {
		return err
	}
	if err := e.WriteIssue(ctx, tx, issue); err != nil {
		return err
	}
	return e.waitEntered(ctx, tx, issue, view, nil)
}

// recheckMerges has the workflow core recheck the merge of each task of issue that awaits it at its
// merge place (TaskScope.awaitsMerge, a hold from merging among them), in the plan's task order, each
// in its own merge_recheck (S5, INFRA-3570: Events.Merge) that names that task, task "" of a run with
// no plan rows among them, on the record the recheck before it left: the core reads that task's own
// selected pull request and the holds of the issue's close, takes the merge or holds the issue's last
// take, and the engine judges neither. Where the task is the plan's one task that merges, with no own
// pull request and none its merge run names, the recheck hands the core the newest linked merge of
// the run as that task's selection instead (linkedSelection), in a merge_entry that carries no entry
// of the engine's own (handedEntryOf), so the core takes or holds it as it does a selected merge.
// applied, the pull request
// whose fact asks (nil for none), breaks the tie of the merge the close reads at a take
// (appliedMergeOf). A merge the core held still completes an incomplete merge snapshot from the row
// of the pull request the core held (mergeRow of record.MergeDecision.Merge, read as the take reads
// it; completeSnapshotFromRow), as its take would, so every reading of the close at that merge reads
// the merge the close will read. Where no task of an issue still in the workflow awaits its merge,
// the core makes its issue-final decision instead, in one merge_final, which names no task
// (s5-plan.md:74): the issue enters verifying with no take where every selected task is finished
// and no hold stands, or is held where a hold stands. The engine asks it only where it can decide
// anything (finalMayDecide); an issue whose tasks still work asks the core nothing and loads no
// core, at a link change as anywhere. It answers moved where the core took a merge
// or moved the issue into verifying, the links of the set that hold the close where it held one,
// and waits where only this process's boot held it. An issue whose status moved it out of the
// workflow short of its close (movedOutOfWorkflow) is rechecked not at all: the core takes no merge
// of it and makes no issue-final decision, so no link change, version or boot enters it into
// verifying and writes testing over that move.
func (e *Engine) recheckMerges(ctx context.Context, tx pgx.Tx, issue record.Issue, applied *record.PullRequest, why string) (judgedMerge, error) {
	if movedOutOfWorkflow(issue) {
		return judgedMerge{}, nil
	}
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return judgedMerge{}, err
	}
	var judged judgedMerge
	held, candidates := false, false
	for _, s := range scopes {
		if !s.awaitsMerge() {
			continue
		}
		candidates = true
		key := fmt.Sprintf("merge_recheck:%s:%d:%s", issue.Key, issue.Generation, s.walk.Task)
		decided, err := e.coreEvents.Merge(withAppliedMerge(ctx, issue.Key, applied), tx, issue.Key, key, s.taskID.String(), nil,
			coreworkflow.CauseMergeRecheck, e.now())
		if err = pastTheSinksHold(err); err != nil {
			return judgedMerge{}, err
		}
		if decided.Taken {
			judged.moved = true
			e.logOnCommit(ctx, "workflow: the recheck of a task's merge in hand took it", "issue", issue.Key, "task", s.walk.Task, "why", why)
		}
		if decided.Held {
			held = true
			pr, err := e.mergeRow(ctx, tx, decided.Merge)
			if err != nil {
				return judgedMerge{}, err
			}
			if err := e.completeSnapshotFromRow(ctx, tx, &issue, pr); err != nil {
				return judgedMerge{}, err
			}
		}
	}
	if !candidates && finalMayDecide(issue, scopes) {
		key := fmt.Sprintf("merge_final:%s:%d", issue.Key, issue.Generation)
		decided, err := e.coreEvents.Merge(withAppliedMerge(ctx, issue.Key, applied), tx, issue.Key, key, "", nil, coreworkflow.CauseMergeFinal, e.now())
		if err = pastTheSinksHold(err); err != nil {
			return judgedMerge{}, err
		}
		if decided.Verified {
			judged.moved = true
			e.logOnCommit(ctx, "workflow: the issue-final decision moved an issue with no task at its merge into verifying", "issue", issue.Key, "why", why)
		}
		held = decided.Held
	}
	if !held {
		return judged, nil
	}
	if judged.holds, err = setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key); err != nil || len(judged.holds) > 0 {
		return judged, err
	}
	judged.waits, err = e.awaitsBoot(ctx, tx)
	return judged, err
}

// finalMayDecide says whether the core's issue-final decision can decide anything for issue, no task
// of which awaits its merge (recheckMerges): the issue holds no state of its own, and each task of its
// plan rows has finished its steps, passed, done or left (Walk.placePhase at done), as the core reads
// it (core/workflow's issueFinal). Anywhere else that decision decides nothing, so the
// engine does not load the core to ask it. A run with no plan rows and no state of its own is one task
// the core reads running or held, which is never finished.
func finalMayDecide(issue record.Issue, scopes []TaskScope) bool {
	return issue.OwnState == record.IssueStateNone && !slices.ContainsFunc(scopes, func(s TaskScope) bool {
		return !s.walk.Stored || s.walk.placePhase() != phase.Done
	})
}

// movedOutOfWorkflow says whether issue's status takes it out of the workflow short of its close: a
// status of record.OutOfWorkflow other than record.DoneStatus (backlog, icebox or triage), which a
// person's move or the owning architect's writes. done is left out: the workflow writes it itself
// as the status of a derived done (putScopeAt), as of an issue whose last unfinished task a version
// cancelled after an early take, which the core's issue-final decision still moves into verifying
// (recheckMerges); a person's done closes the issue (leave), its own state done.
func movedOutOfWorkflow(issue record.Issue) bool {
	return issue.Status != record.DoneStatus && record.OutOfWorkflow(issue.Status)
}

// appliedMergeKey is the context key of the pull request whose fact raised a merge event of the
// workflow core (raiseMerge, recheckMerges), which the take that event carries reads as the merge
// applied (takeCarried: the tie of newestMergeOfRun).
type appliedMergeKey struct{}

type appliedMerge struct {
	issue string
	pr    *record.PullRequest
}

// withAppliedMerge is ctx with pr, the pull request whose fact raises a merge event of issue's.
func withAppliedMerge(ctx context.Context, issue string, pr *record.PullRequest) context.Context {
	return context.WithValue(ctx, appliedMergeKey{}, appliedMerge{issue: issue, pr: pr})
}

// appliedMergeOf is the pull request whose fact raised the merge event of issue that ctx carries,
// nil for none.
func appliedMergeOf(ctx context.Context, issue string) *record.PullRequest {
	applied, ok := ctx.Value(appliedMergeKey{}).(appliedMerge)
	if !ok || applied.issue != issue {
		return nil
	}
	return applied.pr
}

// handedEntryKey is the context key of the engine's own entry of a task into its merge that it
// hands the workflow core (handMergeEntry), which the core's take of it reads (TakeMerge).
type handedEntryKey struct{}

type handedEntry struct {
	issue string
	task  string
}

// handedEntryOf says whether ctx carries the engine's own entry of task of issue into its merge,
// handed to the workflow core.
func handedEntryOf(ctx context.Context, issue, task string) bool {
	handed, ok := ctx.Value(handedEntryKey{}).(handedEntry)
	return ok && handed.issue == issue && handed.task == task
}

// linkedMergeOfTask is the merged linked pull request s's task takes as its merge where the task
// has none of its own: a task with no implementation step can reach its merge with no own pull
// request where its branch has no commits ahead of its base. It answers nil unless the task merges,
// stands at its merge, implements nothing, its merge run names no pull request, it has no own pull
// request (unless ownAbsenceKnown, the caller's own read of that), and the newest merge of the run
// (newestMerge, applied breaking a tie) is a merged linked pull request of no task. The engine hands
// it to the workflow core at an engine-written merge entry. Core-originated entry and recheck
// load the candidate through LinkedOnlyMerge.
func (e *Engine) linkedMergeOfTask(ctx context.Context, tx pgx.Tx, s TaskScope, ownAbsenceKnown bool) (*record.PullRequest, error) {
	if s.plan == nil || !s.walk.Merges || !s.awaitsMerge() || s.plan.Implements(s.Task()) {
		return nil, nil
	}
	if merging := s.plan.MergingTasks(); len(merging) != 1 || merging[0] != s.walk.Task {
		return nil, nil
	}
	// A missing row is not proof that the merge run started without a pull request.
	named, _, err := e.store.LatestRunPullRequest(ctx, tx, s.taskID, s.walk.Place)
	if err != nil || named != nil {
		return nil, err
	}
	if !ownAbsenceKnown {
		own, err := e.store.MergePullRequestRow(ctx, tx, s.issue.Key, s.Task())
		if err != nil || own != nil {
			return nil, err
		}
	}
	return e.LinkedOnlyMerge(ctx, tx, s.issue)
}

// LinkedOnlyMerge reads the latest eligible linked merge for the sole merge task after the caller
// excludes any implementation step or own pull request. That task can take a link no run named.
func (e *Engine) LinkedOnlyMerge(ctx context.Context, tx pgx.Tx, issue record.Issue) (*record.PullRequest, error) {
	eligible, snapshot, err := e.mergesOfRunWithOwn(ctx, tx, issue, nil, "the merge snapshot", true)
	if err != nil {
		return nil, err
	}
	pr := e.newestMerge(eligible, appliedMergeOf(ctx, issue.Key), snapshot)
	if !record.IssueMerged(pr) || !pr.Linked || pr.Task != "" {
		return nil, nil
	}
	return pr, nil
}

// awaitsMerge says whether issue awaits its merge: it stands in merging (record.StandsIn), held
// from it included, as by a failed merger's claim, an escalation, a stopped task's hold or the hold
// the upgrade's data move left an issue that was held in production_check. The merge is what ends
// merging, so a merged pull request there is a merge still to be taken rather than a merger still
// at work. It stays a question of its own rather than folding into record.Accepted: a root in
// retro has been accepted and does not await its merge. The set-back of an architect's done on a
// child held with its task stopped reads it (setBackAndJudge). The readers of a task's merge
// wait at GitHub's merge (merged), at the judge again of a merge in hand on its set (judgeMergeWait,
// recheckMerges) and at the boot (sweepMerged) read that task's own standing in its place instead
// (TaskScope.awaitsMerge).
func awaitsMerge(issue record.Issue) bool {
	return record.StandsIn(issue, phase.Merging)
}

// awaitsMerge reads the same merge wait for one task, rather than the aggregate issue. A run with
// no plan rows has no task row, so its one task, "", stands at its merge where the issue's own
// phase puts it there, a hold from merging included (record.PlacedAt): the place the workflow
// core's loader reads for that task (corerun/workflowcore's line.at), so the engine waits on the
// merge the core decides. Its derived standing (TaskScope.standing) is admitted, which no merge
// ends: read there, the merge of such a run is never taken and the run stays in merging.
func (s TaskScope) awaitsMerge() bool {
	if !s.walk.Stored {
		return record.PlacedAt(s.issue) == phase.Merging
	}
	return s.standsAt() == phase.Merging
}

// InWorkflow says whether an issue is in the workflow: its status is one the workflow runs in and
// its phase short of done. One still admitted counts, since it will run — a root reopened inside
// its linger (admit's readmit) stands in `admitted` with no role's phase until its gate opens its
// task's first step, and is running again from the reopen. It is the production check's "runs
// again" predicate (check.go) and the outbox's (checkLookHolds): a look of an issue that runs
// again would resume the implementer and relaunch its Sandbox under the run, so none starts.
//
// The rule itself is pods.Standing.InWorkflow, which the pod gate reads with the issue's linger
// (pods.InWorkflowNotLingering) and this reads without it: one statement, so a terminal phase
// added to it moves admission, the linger, the production check and the release gate together.
func InWorkflow(issue record.Issue) bool {
	return issue.Standing().InWorkflow(record.OutOfWorkflow)
}

// beginLinger suspends the root's whole tree and arms its linger deadline, ending the root's hold
// if it has one, as a child's leave does, and its task with the state its leave at status gives it
// (leaveState). Its one caller (leave) calls it once per close: a root that already lingers leaves
// no second time. The suspension spares the agent of every retro of no phase open in the tree: a
// retro after a close, or a retro beside the merge of a member in merging. It spares too the agent
// of the retro the root's own close starts or keeps (plan.agent, where plan is of a retro), and the
// worker of each open production check of a member whose work does not run again. Each keeps its
// turn, its session and its issue's pod, so no IssueSuspend is written for an issue with a spared
// claim. The retro's report or bound stops its agent and writes it (finishRetroAfterClose), and the
// close of the issue's last open check stops its worker and writes it (checkClosed). Of the claims
// it spares, the root's own are told that the phase work of a turn they are in stops
// (tellKeptTurns, with by, who moved the root): each retro's agent as a retro's agent, and each
// checking worker as the checking worker; a member's issue did not close, so its claims are told
// nothing.
func (e *Engine) beginLinger(ctx context.Context, tx pgx.Tx, root record.Issue, status string, plans []retroClosePlan, by string) error {
	until := e.lingerAt()
	members, err := e.treeMembers(ctx, tx, root)
	if err != nil {
		return err
	}
	open, err := e.store.OpenRetrosOfTree(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	spared := map[string][]claim.Token{}
	for _, retro := range open {
		spared[retro.Issue] = spareClaim(spared[retro.Issue], retro.Agent)
	}
	for _, plan := range plans {
		spared[root.Key] = spareClaim(spared[root.Key], plan.agent)
	}
	rootRetros := slices.Clone(spared[root.Key])
	root.LingerUntil = &until
	// The root's leave writes it done, and ends its task where it stands (endTaskWithLeave).
	if err := e.endTaskWithLeave(ctx, tx, &root, status); err != nil {
		return err
	}
	for _, member := range members {
		// A check that already outlives this close keeps its worker reachable too. Its idle
		// release frees the otherwise-unused pod.
		if !record.RunsAgain(member) {
			checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, member.Key)
			if err != nil {
				return err
			}
			for _, check := range checks {
				if ranAgain(member, check) {
					continue
				}
				worker, err := checkWorker(ctx, e.store, tx, member, check)
				if err != nil {
					return err
				}
				spared[member.Key] = spareClaim(spared[member.Key], worker)
			}
		}
		if err := e.everyClaim(ctx, tx, member, "suspend", fmt.Sprintf("the tree of %s lingers", root.Key), spared[member.Key]...); err != nil {
			return err
		}
		if len(spared[member.Key]) > 0 {
			continue
		}
		if err := e.enqueue(ctx, tx, member.Key, record.IssueSuspend{
			Tree: member.Tree, Generation: member.Generation, TreeGeneration: root.TreeRun(),
		}); err != nil {
			return err
		}
	}
	running := runningRetroAgents(plans)
	if err := e.tellKeptTurns(ctx, tx, root, status, by, rootRetros, running, ""); err != nil {
		return err
	}
	for _, worker := range spared[root.Key] {
		if slices.Contains(rootRetros, worker) {
			continue
		}
		if err := e.tellKeptTurns(ctx, tx, root, status, by, nil, running, worker); err != nil {
			return err
		}
	}
	if err := e.enqueueAt(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation}, until); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: tree lingers", "tree", root.Key, "generation", root.Generation, "until", until)
	return nil
}

// unfinishedHandOvers is every member the close of a root's linger hands to Legion as a root of
// its own (handOver). A root that stayed done hands over every member it leaves in the workflow,
// whatever phase that member stands in. A root that did not stay done hands over only a member
// standing at phase.Merging that is left with a merge the close would end (mergeToLand), and
// nothing else. It is read
// before the close's own writes, because what the close hands over is also what it does not warn
// about: a decision a person made on one of these members, or on an issue below one, is owed to
// that member's architect once it is re-admitted, not left behind by this tree
// (warnKeptDecisionsOfAClosedTree).
//
// A reopen inside the linger resumes those members in the old tree instead: lingerExpired is
// fenced on the root generation, and the durable hand-over record makes a late daemon PATCH a
// no-op when the root came back before its event arrives. Each hand-over keeps the member's
// phase, gate, phase rows and pull request across a new root generation; promotion starts the
// phase's role again in that phase. A member that never started a phase carries no run
// (record.Issue.CarriesRun is false at phase.Admitted), so the new root carries none either, and
// its re-admission is another tree's work arriving rather than its own coming back: it is
// checked against its blockers as any other arrival is (blockers.Exempt).
//
// It is the record's status (record.Issue.Status) that says a member is in the workflow, under
// either rule, and under a done root the phase is not read at all: a member a person took out of
// the workflow is left with the tree (record.OutOfWorkflow), an unreleased child among them,
// while a member whose phase is done that a person set back to todo during the linger is handed
// over, and is admitted fresh because its phase carries no run.
//
// The clause for a root that did not stay done — one a person or a controller parked — is narrow
// on purpose. Such a root can be re-admitted, and a re-admission resumes a member of any other
// phase where it stood (admit's startMidPhaseMembers), so nothing of it is stranded by waiting.
// The one thing a re-admission cannot do is make the merge the park stopped: the merge is the
// merger's own call, made in its own turn, and that turn ended with the park. So the member this
// guard would otherwise strand is exactly the one holding an open pull request of its merge with no
// live tree left to merge it — green and approved, with nothing in the workflow that would ever
// merge it. Whether any of those pull requests is open is the one fact here that record.Issue does
// not carry, so it is read from the pull_requests rows of the member's tasks that merge, the ones
// those tasks' runs name, else the ones the record ranks (mergeToLand): an open pull request of
// another task of its plan is no merge the park stopped, and their states are all this reads, so the
// read loads none of what the pull requests remember of their settled heads. It is read only for a
// member of a non-done root's tree that this clause could take — one at phase.Merging that is in
// the workflow — so a tree of many members costs a handful of reads at most.
//
// What the close does around the hand-over, for a member handed over under either rule: the same
// expiry still queues a tree_close for every role of every member and a workspace removal for
// every member, handed over or not (lingerExpired), so a handed member's claims are retired, their
// sessions kept, and its workspace removed here with the rest of the tree. Its workspace comes
// back when the first start of its new generation reaches one of those retired claims (the
// promotion's start of its architect, or the start of its phase role): the outbox's start row
// provisions the workspace in its supervise.StateRetired branch and then relaunches the claim
// (internal/daemon/outbox.go). The phase it comes back in is the phase its record carries, and a
// member carried in merging is merged by its own merger under its new tree, since the park
// stopped the merge that tree's merger had not made. A member added to the handed set also takes
// the decisions parked on it with it: warnKeptDecisionsOfAClosedTree logs those as carried to the
// child's own architect rather than warning that this close left them behind.
//
// The non-done clause reads the member's phase itself rather than a predicate written over a
// hold, because the phase is the spec's own rule and a hold from the merge phase is a state no
// live daemon writes: a hold is written only on the task of the role whose claim died
// (claimFailed), and the merger holds that phase, so its own death leaves the issue held from
// merging with its claim failed rather than held from a phase nobody works.
func (e *Engine) unfinishedHandOvers(ctx context.Context, tx pgx.Tx, root record.Issue, members []record.Issue) ([]record.Issue, error) {
	done := root.Status == "done"
	var handed []record.Issue
	for _, member := range members {
		if member.Key == root.Key || record.OutOfWorkflow(member.Status) {
			continue
		}
		if !done {
			// The phase gate is this clause's own: a member held from merging keeps its merge open
			// in the tree while that merge can land (mergeCanLand), and this clause does not hand it
			// over.
			if member.Phase != phase.Merging {
				continue
			}
			toLand, err := e.mergeToLand(ctx, tx, member)
			if err != nil {
				return nil, err
			}
			if !toLand {
				continue
			}
		}
		handed = append(handed, member)
	}
	return handed, nil
}

// mergeToLand says whether member, which awaits its merge, is left with a merge the close of its
// tree would end: any pull request of its merging tasks, the ones those tasks' runs name, ended
// or not, and before any run the ones the record ranks (record.Store.MergePullRequestRows), is
// open, or merged while a link of its set holds the close.
func (e *Engine) mergeToLand(ctx context.Context, tx pgx.Tx, member record.Issue) (bool, error) {
	prs, err := e.store.MergePullRequestRows(ctx, tx, member.Key)
	if err != nil {
		return false, err
	}
	merged := false
	for i := range prs {
		switch prs[i].State {
		case record.PullRequestOpen:
			return true, nil
		case record.PullRequestMerged:
			merged = true
		}
	}
	if !merged {
		return false, nil
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, member.Key)
	return len(holds) > 0, err
}

// handOver writes the durable fence before queuing the one Dispatch PATCH that sets the child todo
// and adds the legion label. intake consumes its daemon-authored event only while the fence names a
// root that still lingers at this generation; the direct child re-admission then carries state into
// the child's independent tree.
func (e *Engine) handOver(ctx context.Context, tx pgx.Tx, root, child record.Issue) error {
	if err := e.store.PutHandover(ctx, tx, record.Handover{Issue: child.Key, Tree: root.Tree, Generation: root.Generation}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a finished root hands its unfinished child to Legion", "issue", child.Key, "tree", root.Key,
		"phase", child.Phase, "status", child.Status)
	return e.enqueue(ctx, tx, child.Key, record.HandOverStatusWrite("todo", child.Status, root.Tree, root.Generation))
}

// lingerExpired closes the tree whose root's linger elapsed at the generation the fact names, at
// its deadline: a tree_close of every member's claims, the removal of every member's workspace
// (closeTreeRows), and the hand-over of each member unfinishedHandOvers names — every member a
// root that stayed done left in the workflow, or, under a root that did not, one left awaiting its
// merge with its pull request open. The close waits while a member's production check is open:
// the check's looks run in the tree's Sandbox, on its volume, which the close deletes, so the fact
// returns a wait naming the moment the earliest open check is bound to have ended its last look
// (its bound plus the look bound), rolls back unapplied, and its row runs again then — or sooner,
// since the close of the tree's last open check the close waits on re-arms the row (closeCheck).
// It waits only on the checks a tree waited on before a check outlived a child's re-entry
// (checksTheLingerWaitsOn).
//
// An open retro after a close holds no other issue (P8 of dispatch://INFRA-5602, as its architect
// ruled in dispatch://INFRA-5602/comment/cb340baf-4cb2-4c11-8ae2-801e623daa5e): the retro moves
// nothing, so it delays no hand-over, admission or start. The close applies at its deadline with
// such a retro open, hands each member over as it does with none, and writes every close row but
// the tree_close rows and the workspace removal of each member whose retro after its close is open:
// that retro keeps its agent and its pod. Nor is the tree's cleanup reserved while it is open
// (store's ReserveWorkflowTreeCleanup), so the tree's lifecycle stays open for the retro's agent,
// which an idle release takes and a message to its role topic wakes, and for the root architect a
// finding of it wakes (retroWake), which the close retired. The end of the tree's last open retro
// writes the close of what is left once the hour Envoy keeps a finding's message has passed
// (closeTreeAfterRetros): a fact naming RetrosEnded is that close coming due (closeAfterRetros). A
// fact naming RetrosEnded while the linger still runs is the stop of the root architect that the
// end of the tree's last retro after a close inside the linger left to that hour
// (suspendArchitectAfterRetros, suspendAfterRetros): it deletes no Sandbox but the root's, and that
// one only while no production check of the root is open (suspendRootPod), so no open production
// check of another member holds it. A tree whose root was reopened, or that lingers at a later
// generation, changes nothing.
func (e *Engine) lingerExpired(ctx context.Context, tx pgx.Tx, fact intake.LingerExpired) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation || !issue.Lingers() {
		return intake.Result{}, err
	}
	if fact.RetrosEnded != nil && record.Lingering(*issue, e.now()) {
		return e.suspendAfterRetros(ctx, tx, *issue, *fact.RetrosEnded)
	}
	open, err := e.checksTheLingerWaitsOn(ctx, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if len(open) > 0 {
		earliest := slices.MinFunc(open, func(a, b record.ProductionCheck) int { return a.BoundAt.Compare(b.BoundAt) })
		return intake.Result{}, wait.Until(earliest.BoundAt.Add(CheckLookBound),
			fmt.Sprintf("tree %s lingers past its deadline; member %s's production check is open", issue.Key, earliest.Issue))
	}
	if fact.RetrosEnded != nil {
		return e.closeAfterRetros(ctx, tx, *issue, *fact.RetrosEnded)
	}
	retros, err := e.store.OpenRetrosOfTree(ctx, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	members, err := e.treeMembers(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	var closing []record.Issue
	var kept []string
	for _, member := range members {
		if slices.ContainsFunc(retros, func(retro record.RunRetro) bool { return retro.Issue == member.Key }) {
			kept = append(kept, member.Key)
			continue
		}
		closing = append(closing, member)
	}
	if err := e.closeTreeRows(ctx, tx, *issue, closing); err != nil {
		return intake.Result{}, err
	}
	// The line names the members whose close an open retro after a close defers, and only when
	// there are some, so a tree with none logs its close as it always did.
	closed := []any{"tree", issue.Key, "generation", issue.Generation, "issues", len(members)}
	if len(kept) > 0 {
		closed = append(closed, "retrosOpen", kept)
	}
	e.logOnCommit(ctx, "workflow: linger closed the tree", closed...)
	handed, err := e.unfinishedHandOvers(ctx, tx, *issue, members)
	if err != nil {
		return intake.Result{}, err
	}
	// The close ends the merge of each member it neither hands over nor leaves an open pull request:
	// that merge can no longer land, and the record keeps no mark of the close for the fact's settle
	// to read (closeLinger, mergeCanLand).
	if err := e.closeLinger(ctx, issue.Tree); err != nil {
		return intake.Result{}, err
	}
	if err := e.warnKeptDecisionsOfAClosedTree(ctx, tx, *issue, handed); err != nil {
		return intake.Result{}, err
	}
	for _, child := range handed {
		if err := e.handOver(ctx, tx, *issue, child); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, nil
}

// checksTheLingerWaitsOn is every open production check of tree that the close of its linger
// waits on (lingerExpired, closeCheck's re-arm, and the close the end of the tree's last retro
// after a close queues, closeTreeAfterRetros): each open check but one whose issue ran again
// since the check opened (ranAgain). Such a check is one a release before dispatch://INFRA-3518
// closed at the child's re-entry. It now stays open while the run holds the issue, starts no look
// there (endLookPending, checkWakeDue), and ends at the run's merge (closeEarlierCheck), at the
// run's leave with no merge (leave) or at its own bound (checkBound). A child re-enters only under a
// live tree (ReenterChild), but its root can leave while the child runs, which lingers the tree
// with the child still in the workflow, and the close of that tree hands the child over or leaves
// it in its phase. A wait on its check would hold the tree's Sandbox up to that check's bound, past
// the moment the tree closed before (decision 10 of dispatch://INFRA-3518/spec), and no look of
// that check runs in the Sandbox the close deletes. A root's own check never counts here: a root
// that ran again lingers only through its leave, which closes such a check. Each check's issue is
// read as recorded, since an issue handed over as a root of its own keeps its check's tree.
func (e *Engine) checksTheLingerWaitsOn(ctx context.Context, tx pgx.Tx, tree string) ([]record.ProductionCheck, error) {
	open, err := e.store.OpenProductionChecksOfTree(ctx, tx, tree)
	if err != nil {
		return nil, err
	}
	waits := open[:0]
	for _, check := range open {
		issue, err := e.store.Issue(ctx, tx, check.Issue)
		if err != nil {
			return nil, err
		}
		if issue != nil && ranAgain(*issue, check) {
			continue
		}
		waits = append(waits, check)
	}
	return waits, nil
}

// closeTreeRows queues the close of root's tree over members, its issues: a tree_close of every
// claim of every member, and the removal of every member's workspace. The rows are the ones every
// request of every claim of a member writes (claimTargets): one for each stored claim, which names
// it only where it is not its role's own token, and one by the role alone for each role the member
// can hold whose step's claim is none of those, so a claim that comes up after this read gets its
// close when the row runs. The executor closes the claim each row stands for
// (record.SuperviseRequest.ClaimOf). Each row names the root generation whose linger it closes: a
// member keeps its own generation across re-admission, so only that tells this linger's rows from
// a later one's. The linger's expiry writes them for every member but one whose retro after its
// close is open (lingerExpired). The close the end of the tree's last open retro queued writes
// them for each member whose retro after a close ended at the linger's deadline or later, and for
// the root where a retro's wake brought its architect back or where the tree's cleanup is not
// reserved yet, so that a tree_close of the tree reserves that cleanup even once each such member
// has left the tree (closeAfterRetros, rootCloseOwed).
func (e *Engine) closeTreeRows(ctx context.Context, tx pgx.Tx, root record.Issue, members []record.Issue) error {
	for _, member := range members {
		targets, err := e.claimTargets(ctx, tx, member)
		if err != nil {
			return err
		}
		for _, target := range targets {
			closeRow := record.SuperviseRequest{Op: "tree_close", Tree: member.Tree, Role: target.role, Claim: target.token,
				Generation: member.Generation, Linger: root.Generation}
			if err := e.enqueue(ctx, tx, member.Key, closeRow); err != nil {
				return err
			}
		}
		if err := e.enqueue(ctx, tx, member.Key, record.WorkspaceRemove{Linger: root.Generation, Tree: member.Tree}); err != nil {
			return err
		}
	}
	return nil
}

// warnKeptDecisionsOfAClosedTree names every decision a person made while nobody in this tree
// could hear it that the tree's close leaves behind: every row whose issue stands in this tree
// now, in whatever state — kept for a start or a catch-up to name, claimed by one, or held by the
// unconfirmed task queued on an architect's claim (Store.ParkedDecisions, whose reading is by the
// issue each row was decided on). The tree closes for good here, so no start task and no catch-up
// of it names them to an architect again, and each is one Warn line of its own, written once the
// close has committed (warnOnCommit), so a row run again after a failed commit writes nothing
// twice. The controller was told each when it was kept — that is what a person's decision on a
// tree nobody in it hears reaches (record.RelayParkedDecision's notice) — so the line says where
// the decision stands rather than that it is lost.
//
// A decision this same close hands to a child is no such decision: one made on a member the close
// hands to Legion (handed) goes with that member into the tree of its own, where it stands under
// its own issue with nothing to move, and that member's architect is told it at its start. Those
// are logged as handed over rather than warned about, so the Warn lines name what this close
// really leaves standing. A member the close leaves behind — one already out of the workflow,
// below a handed child or not — keeps what was decided on it in this closing tree, and that is a
// Warn line.
func (e *Engine) warnKeptDecisionsOfAClosedTree(ctx context.Context, tx pgx.Tx, root record.Issue, handed []record.Issue) error {
	goesWithAChild := make(map[string]bool, len(handed))
	for _, child := range handed {
		goesWithAChild[child.Key] = true
	}
	kept, err := e.store.ParkedDecisions(ctx, tx, root.Key)
	if err != nil {
		return err
	}
	for _, decision := range kept {
		e.keptDecisionOfAClosedTree(ctx, root.Key, decision.Ref, decision.Issue, keptDecisionStands(decision), goesWithAChild)
	}
	return nil
}

// keptDecisionStands names, for the close's line, where a decision the closing tree still owes
// stands now: held by the unconfirmed task queued on an architect's claim, claimed by a start or
// a catch-up that has not settled it, or kept for the next one to name.
func keptDecisionStands(decision record.ParkedDecision) string {
	switch {
	case decision.HeldBy.Claim != "":
		return "held by its architect's unconfirmed task"
	case decision.ClaimedBy != 0:
		return "claimed by a start or a catch-up"
	default:
		return "kept for its issue's tree"
	}
}

// keptDecisionOfAClosedTree writes the one line this decision gets: the Warn for a decision the
// close leaves standing, and an Info for one that goes with a child the same close hands over,
// which names the child's own architect's start as what tells it.
func (e *Engine) keptDecisionOfAClosedTree(ctx context.Context, root, ref, issue, where string, goesWithAChild map[string]bool) {
	if goesWithAChild[issue] {
		e.logOnCommit(ctx, "workflow: the tree closed owing a person's decision; it goes to the architect of the child this close handed to Legion",
			"ref", ref, "root", root, "issue", issue, "where", where)
		return
	}
	e.warnOnCommit(ctx, "workflow: the tree closed while it still owed a person's decision to an architect; the controller already has its parked-decision notice",
		"ref", ref, "root", root, "issue", issue, "where", where)
}
