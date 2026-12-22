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
// stops its tree with it (stopTree) and closes it once nothing of the tree runs that the close
// would stop (closeTreeIfDue).
// A stacked merge does not delay the close. Only its production check waits for the merge
// that carries the change to the default branch.
// The root's production checks (openChecksIfMerged) open behind the stop's rows: the root's own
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
// a park took out of the workflow leaves no second time, but its later done is the close that owes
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
// the backstop. Any new retro or check must be on record before the ancestor's close can judge
// whether it is safe to clean up the tree.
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
		if leftBefore(issue, status) {
			// A tree reopened for the root's members runs until the root's next done or
			// park, which stops and closes it as the root's first leave did.
			if reopened, err := record.TreeRunning(ctx, e.store, tx, issue, e.cfg.Steps); err != nil || reopened {
				if err != nil {
					return err
				}
				return e.closeReopenedTree(ctx, tx, issue, status, by)
			}
			// A park already stopped the tree. A later done can still owe the parked run's retro.
			// Its start resumes the agent without stopping the other claims again.
			plan, err := e.retroAtClose(ctx, tx, issue, status)
			if err != nil {
				return err
			}
			pr, err := e.taskPullRequest(ctx, tx, issue, plan)
			if err != nil {
				return err
			}
			// Nothing is stopped here, and every claim kept is a retro's agent.
			retro, err := e.keptRetroAgents(ctx, tx, issue, plan)
			if err != nil {
				return err
			}
			if err := e.tellKeptTurns(ctx, tx, issue, status, by, retro, plan.runningAgent(), ""); err != nil {
				return err
			}
			return e.openRetroAfterClose(ctx, tx, issue, plan, pr)
		}
		// End pending approval waits so a late approval cannot open a step of this root.
		if err := e.leaveBases(ctx, tx, issue); err != nil {
			return err
		}
		if held, err := record.OperatorHoldsTree(ctx, e.store, tx, issue); err != nil || held {
			if err != nil {
				return err
			}
			return e.leaveUnderOperator(ctx, tx, issue, status)
		}
		// The root's retro is decided as it stands, before the stop of its tree writes it done.
		plan, err := e.retroAtClose(ctx, tx, issue, status)
		if err != nil {
			return err
		}
		if err := e.stopTree(ctx, tx, issue, status, plan, by, true, nil); err != nil {
			return err
		}
		if err := e.releaseParkedClaim(ctx, tx, issue, status); err != nil {
			return err
		}
		if status != "done" {
			return e.closeTreeIfDue(ctx, tx, issue)
		}
		pr, err := e.taskPullRequest(ctx, tx, issue, plan)
		if err != nil {
			return err
		}
		if err := e.openRetroAfterClose(ctx, tx, issue, plan, pr); err != nil {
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
		if err := e.openChecksIfMerged(ctx, tx, issue, merges, paths); err != nil {
			return err
		}
		return e.closeTreeIfDue(ctx, tx, issue)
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
	pr, err := e.store.MergeRunPullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	// A done of a child with a merge of its run (merges) is its close. Only the close reads the
	// path each merge's check takes (checkPathsAtClose), since only the close opens the checks or
	// records their wait.
	paths, err := e.checkPathsAtClose(ctx, tx, merges)
	if err != nil {
		return err
	}
	op := record.SuperviseOp("suspend")
	if status == "done" {
		op = "issue_close"
	}
	// The close spares the claims that still work the issue after it: the retro agents it keeps
	// (keptRetroAgents), which are the agent of the retro the close starts or keeps and the agent of
	// a retro after an earlier close that is still open, and the claim the looks of a merged child's
	// production check run on, where its close opens that check or records a wait for one
	// (checkWorker of the check openCheck opens now: the claim of the run of the checking role on the
	// task that merges, else that role's own claim, which the check's start runs under; none for a
	// key that names no claim). A spared retro agent holds the pod.
	// The checking role's claim holds it while the child's check of this generation of any of its
	// merges is still to open or open, or while a check waits for its base to merge; checks that
	// closed already, as ones that closed while the child waited in verifying, closed the checking
	// role's claim and deleted nothing of the pod, so the close writes the one IssueSuspend (podFree).
	retro, err := e.keptRetroAgents(ctx, tx, issue, plan)
	if err != nil {
		return err
	}
	podFree := len(retro) == 0
	var checking claim.Token
	checked := slices.ContainsFunc(paths, func(path stackedCheckPath) bool { return path.carrier != nil || path.waitFor != "" })
	if checked && e.checkRole() != "" {
		checks, err := e.store.ProductionChecksOfIssue(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		task, err := e.mergingTask(ctx, tx, issue)
		if err != nil {
			return err
		}
		next := record.ProductionCheck{Role: e.checkRole(), Generation: issue.Generation, Task: task}
		if checking, err = checkWorker(ctx, e.store, tx, issue, next); err != nil {
			return err
		}
		if checking != "" {
			podFree = podFree && !slices.ContainsFunc(checks, record.ProductionCheck.Open)
			for _, path := range paths {
				if path.carrier == nil {
					podFree = podFree && path.waitFor == ""
					continue
				}
				merge := e.carriedMerge(issue, *path.carrier)
				podFree = podFree && slices.ContainsFunc(checks, func(check record.ProductionCheck) bool {
					return e.checkStands(issue, check, merge)
				})
			}
		}
	}
	// A park of a merged child keeps a check that still runs: it spares the checking role's claim
	// and the pod only while a check of the issue is open, whatever the recorded merges say, and
	// that claim is the checking one the kept turns are told of (tellKeptTurns). A child is merged
	// where a pull request of its set merged, its task's own (pr) or one it links (pullRequestSet),
	// since each merge of the set opens a check of its own. It reads no path the check takes
	// (checkPathsAtClose), so it follows no stacked merge. As at a close, only a checking claim
	// holds the pod: an issue whose key names no claim has no checking worker (checkWorker), so
	// nothing of it is spared.
	if status != "done" && e.checkRole() != "" {
		merged := pr != nil && pr.State == record.PullRequestMerged
		if !merged {
			set, err := e.pullRequestSet(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			merged = slices.ContainsFunc(set, func(row record.PullRequest) bool { return row.State == record.PullRequestMerged })
		}
		if merged {
			open, err := e.store.NewestOpenProductionCheck(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			if open != nil {
				if checking, err = checkWorker(ctx, e.store, tx, issue, *open); err != nil {
					return err
				}
				if checking != "" {
					podFree = false
				}
			}
		}
	}
	spared := spareClaim(slices.Clone(retro), checking)
	if err := e.everyClaim(ctx, tx, issue, op, fmt.Sprintf("%s is %s", issue.Key, status), spared...); err != nil {
		return err
	}
	if err := e.tellKeptTurns(ctx, tx, issue, status, by, retro, plan.runningAgent(), checking); err != nil {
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
	// For a checked close after the root left, the tree stop or the last check or retro already
	// owns the pod suspension. Closing the child still stops its remaining claims.
	checkedAfterRootLeft := status == record.DoneStatus && issue.Phase == phase.Done &&
		issue.ClosedOnChecksAt != nil && root.Phase == phase.Done
	if podFree && !checkedAfterRootLeft {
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
	// An ancestor may close in this transaction. The tree stop must see the retro and checks
	// that this child still needs so it does not retire their claims or remove their workspace.
	if err := e.openRetroAfterClose(ctx, tx, issue, plan, pr); err != nil {
		return err
	}
	if err := e.openChecksIfMerged(ctx, tx, issue, merges, paths); err != nil {
		return err
	}
	if err := e.closeReopenedTreeIfEmpty(ctx, tx, *root, members, issue.Key); err != nil {
		return err
	}
	// This departure may be the last one any merged ancestor of the issue waited for, and not
	// only the tree root's: the wait reads the issues beneath an issue (record.OpenBeneath), so a
	// child that merged before the grandchild under it stands in verifying too. Each ancestor in
	// verifying has its checks read again, which reads its children from Dispatch after this leave
	// (D15), and is judged on what it holds now. Each ancestor's record is read again rather than
	// taken from the snapshot above, because closing the nearest one leaves (closeOnChecks's own
	// leave) and may close the ones above it on the way. The same departure may be the last one a
	// parent's wait on its children before its retro or its merge waited for (record.ChildrenWait,
	// at a terminal start): admission's pass starts that retro or merge once no child holds it
	// (ReconcileChildrenWait), as it does for every other change of what stands beneath it. An
	// ancestor whose merge a pull request of its set holds in merging waits for that pull request,
	// which no departure moves (closeMerged).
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
	return nil
}

// Workflow closes write done before calling leave. A Dispatch close of a parked root still
// presents the parked status, and a duplicate Dispatch done is handled by the status fence.
func leftBefore(root record.Issue, status string) bool {
	return root.Phase == phase.Done && (status != record.DoneStatus || root.Status != record.DoneStatus)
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
// tasks. Every leave ends its tasks here: a child's (leave), a root's that stops its tree
// (stopTree) and a waiting root's while the operator runs a tree under its key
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
// still open, names (leave's read, toldPullRequests): the leave closes no pull request, and a
// merge of one later closes only the open pull requests of the issue's other tasks (merged,
// closeOtherTaskPullRequests). The second is each recorded issue under the child that is not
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
// IssueSuspend or tree close is queued for the workflow's record, and the workflow never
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
// out (leave, at the status the root stands at): its phase is done and its tree closes, so nothing
// starts for it, and a todo with the label re-admits it as a closed root's does. That status is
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

// mergesOfRun is each merge of issue's set that the record admits as a merge of its run, the
// issue's own first and then the set's in its order (pullRequestSet), and the row the issue's merge
// snapshot names (snapshotRow), nil for none. A merge counts where GitHub made it in the run
// (madeInRun); the issue's own row counts also where it merged as its task's own
// (record.PullRequest.MergedAsOwn) whatever its date, since the at-merge rule records the own merge
// of a task standing at its merge as the run's whenever GitHub made it (earlierRunChange), and a
// merged own row the clear leaves is this generation's. A merge of another pull request of the set
// counts only where it went into no other issue's branch (record.PullRequest.MergedIntoIssueBase)
// and is no other task's. Where none counts, the merge the snapshot names, while the record holds
// its row merged, is the run's one merge (heldSnapshotMerge), whose reader names the caller in its
// log line. Each merge it answers opens a production check of its own (the leave,
// openChecksInVerifying), and the newest of them is the merge snapshot (newestMergeOfRun).
func (e *Engine) mergesOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, reader string) ([]*record.PullRequest, *record.PullRequest, error) {
	own, err := e.store.MergePullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, nil, err
	}
	snapshot := e.snapshotRow(issue.Merge.Repo, issue.Merge.Number, own, set)
	var merges []*record.PullRequest
	if own != nil && own.State == record.PullRequestMerged && ownMergeOfRun(own, issue.Phase, run) {
		merges = append(merges, own)
	}
	for at := range set {
		pr := &set[at]
		otherTask := pr.Task != "" && (own == nil || pr.Task != own.Task)
		if pr.State != record.PullRequestMerged || pr.MergedIntoIssueBase || otherTask || own != nil && e.samePullRequest(*own, *pr) ||
			!madeInRun(pr, false, issue, run) {
			continue
		}
		merges = append(merges, pr)
	}
	if len(merges) == 0 {
		if held := e.heldSnapshotMerge(ctx, issue.Key, issue.Tree, snapshot, reader); held != nil {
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
	if applied == nil {
		applied = snapshot
	}
	var newest *record.PullRequest
	for _, pr := range merges {
		if newest == nil || e.mergedAfter(pr, newest, applied) {
			newest = pr
		}
	}
	return newest, nil
}

// heldSnapshotMerge is the merged row issue's merge snapshot names, for a run where no merge counts.
func (e *Engine) heldSnapshotMerge(ctx context.Context, key, tree string, snapshot *record.PullRequest, reader string) *record.PullRequest {
	if snapshot == nil || snapshot.State != record.PullRequestMerged {
		return nil
	}
	e.logOnCommit(ctx, "workflow: no merge of the issue's run counts, so the merge its snapshot names, which the record holds merged, is its merge as on main (D10)",
		"issue", key, "tree", tree, "reader", reader, "pullRequest", prName(snapshot.Repo, snapshot.Number), "mergeCommit", snapshot.MergeSHA,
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
func (e *Engine) snapshotRow(repo string, number int, own *record.PullRequest, set []record.PullRequest) *record.PullRequest {
	if number <= 0 {
		return nil
	}
	names := func(pr record.PullRequest) bool {
		return pr.Number == number && e.sameRepository(pr.Repo, repo)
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

// ownMergeOfRun counts an issue's own row in both the leave (mergesOfRun) and the close guard.
// It counts a merge GitHub made in the run, or an own-task merge regardless of its timestamp.
func ownMergeOfRun(pr *record.PullRequest, at phase.Phase, run *record.RunRetro) bool {
	return pr.MergedAsOwn || changedInRunAt(pr.MergedAt, true, at, run)
}

// changedInRun says whether a change GitHub made at made to a pull request of issue's set is of its run.
func changedInRun(made time.Time, own bool, issue record.Issue, run *record.RunRetro) bool {
	return changedInRunAt(made, own, issue.Phase, run)
}

func changedInRunAt(made time.Time, own bool, at phase.Phase, run *record.RunRetro) bool {
	if made.IsZero() {
		return true
	}
	if run == nil {
		return own || !closableAtPhase(at)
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
// branch. If the task that merges already merged into the default branch before the wait stood,
// carryIfAlreadyMerged queues a read. A merge stranded on a join branch has no production check.
// If no merge event applied a carried change, this path also closes the other tasks' open pull
// requests once their carrier is known.
func (e *Engine) openChecksIfMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, merges []*record.PullRequest, paths []stackedCheckPath) error {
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
			if pr.MergedIntoIssueBase {
				if err := e.closeOtherTasksOnceCarried(ctx, tx, issue, pr.Branch, path); err != nil {
					return err
				}
			}
			if err := e.openCheck(ctx, tx, issue, e.carriedMerge(issue, *path.carrier)); err != nil {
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

// judgedMerge is what a judge of the wait of an issue's merge found (judgeMergeWait): whether the
// merge in hand moved the issue on, out of merging (closeMerged), or out of verifying for an issue
// that waited there (judgeVerifyingSet), and the links of its set that hold it (setHolds). Both
// are empty where no merge in hand was judged: an issue that awaits no merge, or whose task's
// merge is not met. waits marks a merge in hand held only by this process's boot, in merging or
// verifying, until the boot has taken the links of the running issues (AwaitBoot). The boot's
// sweep moves it on as this judge would have.
type judgedMerge struct {
	moved bool
	holds []heldLink
	waits bool
}

// judgeMergeWait judges again the wait of the issue keyed key on the pull requests of its set.
func (e *Engine) judgeMergeWait(ctx context.Context, tx pgx.Tx, key string, applied *record.PullRequest, why string) (judgedMerge, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return judgedMerge{}, err
	}
	if issue.Phase == phase.Verifying {
		return e.judgeVerifyingSet(ctx, tx, *issue, applied, why)
	}
	if !mayTakeItsMerge(*issue) {
		return judgedMerge{}, nil
	}
	return e.closeAwaitingMerge(ctx, tx, *issue, applied, why)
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

// closeAwaitingMerge takes the merge of merged, which waited on a pull request of its set.
func (e *Engine) closeAwaitingMerge(ctx context.Context, tx pgx.Tx, merged record.Issue, applied *record.PullRequest, why string) (judgedMerge, error) {
	pr, err := e.store.MergeRunPullRequestRow(ctx, tx, merged.Key)
	if err != nil || pr == nil || pr.State != record.PullRequestMerged || pr.MergedIntoIssueBase {
		return judgedMerge{}, err
	}
	s, err := pullRequestScope(ctx, e.store, tx, merged, *pr)
	if err != nil {
		return judgedMerge{}, err
	}
	holds, eligible, err := e.closeMerged(ctx, tx, s, pr, applied)
	if err != nil || !eligible || len(holds) > 0 {
		return judgedMerge{holds: holds}, err
	}
	now, err := e.store.Issue(ctx, tx, merged.Key)
	if err != nil {
		return judgedMerge{}, err
	}
	if now == nil || !awaitsMerge(*now) && (awaitsMerge(merged) || now.Phase != merged.Phase) {
		e.logOnCommit(ctx, "workflow: a merge in hand moves its issue on where the wait of its merge is judged again",
			"issue", merged.Key, "pullRequest", prName(pr.Repo, pr.Number), "why", why)
		return judgedMerge{moved: true}, nil
	}
	waits, err := e.awaitsBoot(ctx, tx)
	return judgedMerge{waits: waits}, err
}

// awaitsMerge says whether issue awaits its merge: it stands in merging (record.StandsIn), held
// from it included. It stays a question of its own rather than folding into record.Accepted: a
// root in retro has been accepted and does not await its merge.
func awaitsMerge(issue record.Issue) bool {
	return record.StandsIn(issue, phase.Merging)
}

func mayTakeItsMerge(issue record.Issue) bool {
	return awaitsMerge(issue) || stoppedChildMergeCandidate(issue)
}

// awaitsMerge reads the same merge wait for one task, rather than the aggregate issue.
func (s TaskScope) awaitsMerge() bool {
	return s.standsAt() == phase.Merging
}

// InWorkflow says whether an issue is in the workflow: its status is one the workflow runs in and
// its phase short of done. One still admitted counts, since it will run — a root re-admitted after
// its close (admit's readmit) stands in `admitted` with no role's phase until its gate opens its
// task's first step, and is running again from the re-admission. It is the production check's
// "runs again" predicate (check.go) and the outbox's (checkLookHolds): a look of an issue that runs
// again would resume the implementer and relaunch its Sandbox under the run, so none starts.
//
// The rule itself is pods.Standing.InWorkflow, which the pod gate reads of the issue and its root
// (pods.StillTheWorkflows): one statement, so a terminal phase added to it moves admission, the
// tree's close, the production check and the release gate together.
func InWorkflow(issue record.Issue) bool {
	return issue.Standing().InWorkflow(record.OutOfWorkflow)
}

// stopTree stops the root's whole tree at the root's leave, ending the root's hold if it has one,
// as a child's leave does, and its task with the state its leave at status gives it (leaveState).
// Its one caller (leave) calls it once per close: a root already out of the workflow leaves no
// second time. The stop spares the agent of every retro of no phase open in the tree: a retro after
// a close, or a retro beside the merge of a member in merging. It spares too the agent of the retro
// the root's own close starts or keeps (plan.agent, where plan is of a retro), and the worker of
// each open production check of a member whose work does not run again. Each keeps its turn, its
// session and its issue's pod, so no IssueSuspend is written for an issue with a spared claim. The
// retro's end writes it (finishRetroAfterClose), and so does the close of the issue's last open
// check (checkClosed). Of the claims it spares, the root's own are told that the phase work of a
// turn they are in stops (tellKeptTurns, with by, who moved the root): each retro's agent as a
// retro's agent, and each checking worker as the checking worker; a member's issue did not close,
// so its claims are told nothing. What it spares is what keeps the tree's close for later
// (closeTreeIfDue).
func (e *Engine) stopTree(ctx context.Context, tx pgx.Tx, root record.Issue, status string, plan retroClosePlan, by string, rootLeaving bool, members []record.Issue) error {
	if root.TreeReopenedEpoch != 0 {
		if err := e.store.MarkTreeReopened(ctx, tx, root.Key, 0); err != nil {
			return err
		}
		root.TreeReopenedEpoch = 0
	}
	if members == nil {
		var err error
		members, err = e.treeMembers(ctx, tx, root)
		if err != nil {
			return err
		}
	}
	open, err := e.store.OpenRetrosOfTree(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	spared := map[string][]claim.Token{}
	for _, retro := range open {
		spared[retro.Issue] = spareClaim(spared[retro.Issue], retro.Agent)
	}
	if plan.kind != retroCloseNone {
		spared[root.Key] = spareClaim(spared[root.Key], plan.agent)
	}
	rootRetros := slices.Clone(spared[root.Key])
	if rootLeaving {
		if err := e.endTaskWithLeave(ctx, tx, &root, status); err != nil {
			return err
		}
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
		if err := e.everyClaim(ctx, tx, member, "suspend", fmt.Sprintf("the root %s left the workflow", root.Key), spared[member.Key]...); err != nil {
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
	if !rootLeaving {
		return nil
	}
	if err := e.tellKeptTurns(ctx, tx, root, status, by, rootRetros, plan.runningAgent(), ""); err != nil {
		return err
	}
	for _, worker := range spared[root.Key] {
		if slices.Contains(rootRetros, worker) {
			continue
		}
		if err := e.tellKeptTurns(ctx, tx, root, status, by, nil, plan.runningAgent(), worker); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, "workflow: the root left the workflow; its tree is stopped", "tree", root.Key, "generation", root.Generation, "status", status)
	return nil
}

// closeTreeIfDue closes root's tree in the fact of its leave (closeTree), where the core says the
// close comes now (coreworkflow.TreeCloseOf over treeCloseOf's reads). Otherwise the end of the
// tree's last open retro queues the close for the hour after it (closeTreeAfterRetros), and the
// close of its last check the close waits on queues it at once (checkClosed). root is the root as
// its leave read it, at the generation the close belongs to.
func (e *Engine) closeTreeIfDue(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	when, _, err := e.treeCloseOf(ctx, tx, root)
	if err != nil || when != coreworkflow.TreeCloseNow {
		return err
	}
	return e.closeTree(ctx, tx, root)
}

// The last member's leave stops the reopened tree but must not close the root's own work again.
func (e *Engine) closeReopenedTreeIfEmpty(ctx context.Context, tx pgx.Tx, root record.Issue, members []record.Issue, leaving string) error {
	if root.TreeReopenedEpoch == 0 || !record.Stopped(root) {
		return nil
	}
	for _, member := range members {
		if member.Key != root.Key && member.Key != leaving && record.InWorkflow(member) {
			return nil
		}
	}
	running, err := record.TreeRunning(ctx, e.store, tx, root, e.cfg.Steps)
	if err != nil || !running {
		return err
	}
	if err := e.stopTree(ctx, tx, root, root.Status, retroClosePlan{}, "", false, members); err != nil {
		return err
	}
	return e.closeTreeIfDue(ctx, tx, root)
}

// closeReopenedTree stops and closes the tree reopened for the members of root, which
// closed, at root's next done or park (status, moved by by): root stands at phase done and leaves
// no second time, so this is that tree's one stop. Its mark goes in the same fact
// (record.Issue.TreeReopenedEpoch), so the tree reads as closed at once rather than when the close's
// rows reserve its cleanup. The run's retro is owed as at any close (retroAtClose).
func (e *Engine) closeReopenedTree(ctx context.Context, tx pgx.Tx, root record.Issue, status, by string) error {
	plan, err := e.retroAtClose(ctx, tx, root, status)
	if err != nil {
		return err
	}
	if err := e.stopTree(ctx, tx, root, status, plan, by, true, nil); err != nil {
		return err
	}
	if err := e.releaseParkedClaim(ctx, tx, root, status); err != nil {
		return err
	}
	pr, err := e.taskPullRequest(ctx, tx, root, plan)
	if err != nil {
		return err
	}
	if err := e.openRetroAfterClose(ctx, tx, root, plan, pr); err != nil {
		return err
	}
	return e.closeTreeIfDue(ctx, tx, root)
}

// treeCloseOf is the core's decision of when root's tree closes (coreworkflow.TreeCloseOf), read
// from whether a retro after a close of the tree is open and from the open production checks the
// close waits on (checksTheCloseWaitsOn), which it answers too.
func (e *Engine) treeCloseOf(ctx context.Context, tx pgx.Tx, root record.Issue) (coreworkflow.TreeClose, []record.ProductionCheck, error) {
	retros, err := e.store.OpenRetrosOfTree(ctx, tx, root.Tree)
	if err != nil {
		return "", nil, err
	}
	checks, err := e.checksTheCloseWaitsOn(ctx, tx, root.Tree)
	if err != nil {
		return "", nil, err
	}
	return coreworkflow.TreeCloseOf(len(retros) > 0, len(checks) > 0), checks, nil
}

// closeTree closes root's tree, whose root left the workflow: a tree_close of every claim of every
// member and the removal of every member's workspace (closeTreeRows), and the warning of each
// decision the close leaves behind (warnKeptDecisionsOfAClosedTree).
func (e *Engine) closeTree(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	members, err := e.treeMembers(ctx, tx, root)
	if err != nil {
		return err
	}
	if err := e.closeTreeRows(ctx, tx, root, members); err != nil {
		return err
	}
	// Queue cleanup while each member still names the old tree, before applying any deferred move.
	if _, err := e.FollowOwedMoves(ctx, tx, members, nil); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the tree closed", "tree", root.Key, "generation", root.Generation, "issues", len(members))
	return e.warnKeptDecisionsOfAClosedTree(ctx, tx, root)
}

// treeCloseDue is a TreeClose row of root at the generation it names coming due (intake.TreeCloseDue).
// A root no longer closed at that generation (record.Issue.TreeClosedAt: re-admitted, or moved on
// by a next change), or whose closed tree reopened for its members since the row was
// queued (record.TreeRunning), changes nothing: the root's next done or park closes that tree. A
// fact that names RetrosEnded is the hour after the end of the tree's last retro after a close
// (closeAfterRetros). Any other closes the tree at once, unless a retro after a close of the tree
// is open again, whose end closes it, or a production check the close waits on is open: the
// check's looks run in the tree's Sandbox, on its volume, which the close deletes, so the fact
// returns a wait naming the moment the earliest open check is bound to have ended its last look
// (its bound plus the look bound), rolls back unapplied, and its row runs again then, or sooner,
// since the close of the tree's last such check queues another (checkClosed).
func (e *Engine) treeCloseDue(ctx context.Context, tx pgx.Tx, fact intake.TreeCloseDue) (intake.Result, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil || !root.TreeClosedAt(fact.Generation) {
		return intake.Result{}, err
	}
	if reopened, err := record.TreeRunning(ctx, e.store, tx, *root, e.cfg.Steps); err != nil || reopened {
		return intake.Result{}, err
	}
	if fact.RetrosEnded != nil {
		return e.closeAfterRetros(ctx, tx, *root, *fact.RetrosEnded)
	}
	when, open, err := e.treeCloseOf(ctx, tx, *root)
	switch {
	case err != nil || when == coreworkflow.TreeCloseAfterRetros:
		return intake.Result{}, err
	case when == coreworkflow.TreeCloseAfterChecks:
		earliest := slices.MinFunc(open, func(a, b record.ProductionCheck) int { return a.BoundAt.Compare(b.BoundAt) })
		return intake.Result{}, wait.Until(earliest.BoundAt.Add(CheckLookBound),
			fmt.Sprintf("the close of tree %s waits for member %s's open production check", root.Key, earliest.Issue))
	}
	return intake.Result{}, e.closeTree(ctx, tx, *root)
}

// checksTheCloseWaitsOn is every open production check of tree that the tree's close waits on
// (closeTreeIfDue, treeCloseDue, checkClosed's queue of the close, and closeTreeAfterRetros): each
// open check but one whose issue ran again since the check opened (ranAgain). Such a check stays
// open while the run holds the issue, starts no look there (endLookPending, checkWakeDue), and ends
// at the run's merge (closeEarlierCheck), at the run's leave with no merge (leave) or at its own
// bound (checkBound). A wait on its check would hold the tree's Sandbox up to that check's bound
// (decision 10 of dispatch://INFRA-3518/spec), and no look of that check runs in the Sandbox the
// close deletes. A root's own check never counts here: a root that ran again closes only through
// its leave, which closes such a check. Each check's issue is read as recorded.
func (e *Engine) checksTheCloseWaitsOn(ctx context.Context, tx pgx.Tx, tree string) ([]record.ProductionCheck, error) {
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
// (record.SuperviseRequest.ClaimOf). Each row names the root generation whose close it belongs to:
// a member keeps its own generation across re-admission, so only that tells this close's rows from
// a later one's (record.Issue.TreeClosedAt).
func (e *Engine) closeTreeRows(ctx context.Context, tx pgx.Tx, root record.Issue, members []record.Issue) error {
	for _, member := range members {
		targets, err := e.claimTargets(ctx, tx, member)
		if err != nil {
			return err
		}
		for _, target := range targets {
			closeRow := record.SuperviseRequest{Op: "tree_close", Tree: member.Tree, Role: target.role, Claim: target.token,
				Generation: member.Generation, RootGeneration: root.Generation}
			if err := e.enqueue(ctx, tx, member.Key, closeRow); err != nil {
				return err
			}
		}
		if err := e.enqueue(ctx, tx, member.Key, record.WorkspaceRemove{RootGeneration: root.Generation, Tree: member.Tree}); err != nil {
			return err
		}
	}
	return nil
}

// warnKeptDecisionsOfAClosedTree names every decision a person made while nobody in this tree
// could hear it that the tree's close leaves behind: every row whose issue stands in this tree
// now, in whatever state — kept for a start or a catch-up to name, claimed by one, or held by the
// unconfirmed task queued on an architect's claim (Store.ParkedDecisions, whose reading is by the
// issue each row was decided on). The tree closes here, so no start task and no catch-up of it
// names them to an architect again, and each is one Warn line of its own, written once the close
// has committed (warnOnCommit), so a row run again after a failed commit writes nothing twice. The
// controller was told each when it was kept — that is what a person's decision on a tree nobody
// in it hears reaches (record.RelayParkedDecision's notice) — so the line says where the decision
// stands rather than that it is lost.
func (e *Engine) warnKeptDecisionsOfAClosedTree(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	kept, err := e.store.ParkedDecisions(ctx, tx, root.Key)
	if err != nil {
		return err
	}
	for _, decision := range kept {
		e.warnOnCommit(ctx, "workflow: the tree closed while it still owed a person's decision to an architect; the controller already has its parked-decision notice",
			"ref", decision.Ref, "root", root.Key, "issue", decision.Issue, "where", keptDecisionStands(decision))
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
