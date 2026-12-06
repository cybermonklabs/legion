package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// leave is an issue leaving Legion's work for status (done, backlog, icebox or triage): the one
// path every issue the daemon records takes when Dispatch shows it out of work, whatever stands
// above or below it (R20 of dispatch://INFRA-3320: the daemon acts on each issue's own status).
// Every way an issue stops runs it — a status out of work (dispatchIssue), a phase reaching done
// (transition), the architect's close_root and LeaveUnresumable — and the boot's sweep is the
// backstop.
//
// Its slot is freed by the release of the same fact (admit's releaseSlots), which reads the
// issue's own status (record.KeepsSlot), and its claims stop. A stop (backlog, icebox, triage)
// suspends each claim with its session and queues the row that releases the issue's Dispatch claim
// (record.ClaimRelease), since Dispatch releases a claim at a close alone. A close (done) retires
// each claim (issue_close), keeping its session, after the production check the issue owes: an
// issue closed at its merge, where the project opens one (Engine.checkRole), keeps the checking
// role's claim and its pod for the check, which opens in that role's live session, and the check's
// own close writes the suspension (closeCheck). A project whose `production_check` is off checks
// nothing in production, so its merged close is like any other done. A stacked merge does not
// delay the close: only its production check waits for the merge that carries the change to the
// default branch (checkPathAtClose, openCheckIfMerged), and the close spares that step's worker
// for the wait as for the check. The pod goes with the disk it ran on, by the issue's own identity
// (record.IssueSuspend), unless the check or retro keeps it.
//
// A done is also where the retro of the issue's run is owed (retroAtClose): a run that started
// and had no retro row gets its retro after the close, as a merged issue gets its check. The close
// spares the retro's agent beside any checking role, so no suspension of the pod is written while
// either is spared, and opens the retro once its stops are queued (openRetroAfterClose); the
// retro's end stops that agent and writes the suspension (finishRetroAfterClose). A retro running
// at the close keeps its turn, and the agent of a retro after an earlier close that is still open
// is spared by any later move of the issue too. The claims and the pod a retro keeps are its own
// issue's (R17): no other issue waits for it.
//
// What stays is the issue's run: its phase, its hold, its wait on a person, the start it holds in
// awaiting_children (record.Issue.ChildrenWait, R13), its generation, its sessions, its branch and
// its pull request. Its task stays standing at the step it ran, stopped as stop_task stops it
// (stopTaskAtLeave): a person's done that is not the merge's close is such a stop too. A return to
// work resumes that phase and that task at a new entry (ReturnToWork), and only decision 8's three
// cases open a new run (NewRun). No other issue's status is written, a child's and a parent's
// included, and nothing above or below it stops: an issue under it in Legion's work goes on, and
// so does the issue above it.
//
// The architect above it is told (child-status, or child-closed at a close): the owner walk starts
// at the parent (record.NoticeStartsAtParent). The notice names what the departure leaves for that
// architect to act on (leftNotice), and tellAbove queues it, or skips it on a root. A root whose
// step rests on an ancestor's approval ends here the wait that ancestor's sign-off and close hold
// for it (dispatch://INFRA-3320, R8), whichever way it leaves, so that ancestor's architect is
// told, and a step of it that waits on an ancestor's approval request ends that wait with nobody
// told, so no approval opens it later (leaveBases).
//
// The departure may change what the close of a merged issue above it waits for: an issue whose
// pull request merged waits in verifying while an issue beneath it is in Legion's work or a
// Dispatch child of it is open (closeMerged, record.CloseFacts), so a leave reads the checks of
// every issue above it on the Dispatch chain that waits in verifying again and judges its close
// (judgeClose). A close the judge queues is a counted status write, which moves no record
// (closeLanded waits for Dispatch's done).
//
// An issue whose own lifecycle the operator holds (record.OperatorHolds) has claims, a pod and a
// cleanup that are the operator's, which share the issue's tokens and names, so nothing of them is
// queued for the workflow's record. The one row such a leave queues is the move's Dispatch claim
// release (releaseParkedClaim), as every move short of a close does: it releases nothing while the
// operator holds the issue and writes why into the issue's record (operator-tree), and if the
// operator's hold has ended by the time it runs, it judges the claim as any move's row does.
//
// Whatever the departure, the issue carries no mark of a slot released for a wait afterwards.
// The mark is the daemon's answer to "this issue was started and its row is gone because it
// waits on another issue" (record.Issue.ReleasedForWaitAt), and this write is the third of the
// three that clear it: the other two are the grant of a slot and admission's release, which reads
// the issues that still need a slot. Left standing, the mark would stand the issue's later return
// among the issues whose work came back at a moment from before the leave. The write is made
// whatever the record in hand says, because that copy may have been read before the release wrote
// the mark, and a departure is rare enough that one statement costs nothing.
//
// Nor does it keep the slot binding of its approval (endSlotBinding): the issue holds no slot out
// of Legion's work, and a binding left live would mark the start of a later return in accepting,
// retro or merging for a slot no approval of that return gave.
//
// Nor does its pull request keep a merge forward (clearMergeForward): the ask and its landing
// are of the work that is leaving, and work that comes back asks about a
// conflict afresh. Nor does a leave short of done keep the wait a stacked merge's check holds
// (record.Store.SetStackedCheckWait). The leave closes an earlier run's open production check as
// not run before closing any claim, unless closeCheckOfARunThatLeft leaves it open for openCheck
// to replace: a check that outlived a new run (NewRun) waited on that run, and the run ends here,
// whichever of the callers above left the issue. An issue whose lifecycle the operator holds
// leaves before openCheckIfMerged, so a check kept for replacement stays open there. Closing the
// check does not write Dispatch status, close the issue, or suspend the pod: the leave decides
// those as it does for an issue with no check. This is the one place an issue leaves Legion's
// work, so it is the one clear of a departure.
func (e *Engine) leave(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	// The issue's retro is decided as it stands, before the leave stops its task and its claims.
	plan, err := e.retroAtClose(ctx, tx, issue, status)
	if err != nil {
		return err
	}
	return e.leaveWith(ctx, tx, issue, status, plan)
}

// leaveWith is leave with plan, what the close owes the retro of the issue's run (retroAtClose),
// decided by its caller on the issue as it stood before anything of the departure was written: a
// person's move leaves the issue's phase as it was (leave), and a close the daemon queued writes
// the phase done before it leaves (closeLanded), so that close decides the plan first, and a retro
// running when it lands keeps its turn as at a person's done.
func (e *Engine) leaveWith(ctx context.Context, tx pgx.Tx, issue record.Issue, status string, plan retroClosePlan) error {
	e.logOnCommit(ctx, "workflow: issue left Legion's work", "issue", issue.Key, "status", status, "phase", issue.Phase)
	if err := e.endSlotBinding(ctx, tx, &issue); err != nil {
		return err
	}
	if err := e.store.ClearReleasedForWait(ctx, tx, issue.Key); err != nil {
		return fmt.Errorf("clear the slot release of %s for what it waits on: %w", issue.Key, err)
	}
	if status != record.DoneStatus {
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
	pr, err := e.store.MergePullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	merged := status == "done" && pr != nil && pr.State == record.PullRequestMerged
	var path stackedCheckPath
	if merged {
		path, err = e.checkPathAtClose(ctx, tx, pr)
		if err != nil {
			return err
		}
	}
	if err := e.closeCheckOfARunThatLeft(ctx, tx, issue, status, pr, merged, path); err != nil {
		return err
	}
	if err := e.leaveBases(ctx, tx, issue, status); err != nil {
		return err
	}
	if err := e.stopTaskAtLeave(ctx, tx, issue, status); err != nil {
		return err
	}
	held, err := record.OperatorHolds(ctx, e.store, tx, issue)
	if err != nil {
		return err
	}
	if held {
		e.logOnCommit(ctx, "workflow: an issue left Legion's work while the operator holds its lifecycle; its claims and pod are the operator's",
			"issue", issue.Key, "status", status)
		// The move's claim release is queued all the same: its executor leaves the claim while
		// the operator holds the issue and writes that reason (operator-tree) into the issue's
		// record, so a role that reads the record learns why the claim stays without the
		// daemon's log.
		return e.releaseParkedClaim(ctx, tx, issue, status)
	}
	op := record.SuperviseOp("suspend")
	if status == "done" {
		op = "issue_close"
	}
	// Spare the claims whose production check or retro will keep working after the close. A spared
	// retro agent holds the pod. The checking role's claim holds it while the issue's check of this
	// generation and merge is still to open or open, or while the check waits for its base to merge;
	// a check that closed already, as one that closed while the issue waited in verifying, closed
	// the checking role's claim and deleted nothing of the pod, so the close writes the one
	// IssueSuspend (podFree).
	var spared []claim.Token
	if plan.kind != retroCloseNone {
		spared = spareClaim(spared, plan.agent)
	}
	if spared, err = e.spareRetroAgent(ctx, tx, issue, spared); err != nil {
		return err
	}
	podFree := len(spared) == 0
	var workers *stepWorkers
	if (path.carrier != nil || path.waitFor != "") && e.checkRole() != "" {
		check, err := e.store.ProductionCheck(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if path.carrier == nil || check == nil || check.Open() || !e.checkOfMerge(check, issue.Generation, carriedMerge(issue, *path.carrier)) {
			podFree = false
		}
		read, err := e.workersOf(ctx, tx, issue)
		if err != nil {
			return err
		}
		workers = &read
		checking, err := workers.of(e.checkRole())
		if err != nil {
			return err
		}
		spared = spareClaim(spared, checking)
	}
	if err := e.everyClaimWithWorkers(ctx, tx, issue, op, fmt.Sprintf("%s is %s", issue.Key, status), workers, spared...); err != nil {
		return err
	}
	if err := e.releaseParkedClaim(ctx, tx, issue, status); err != nil {
		return err
	}
	// A spared claim holds the pod, so the Sandbox stays while one works on: the close of the
	// check, or the end of the retro, writes the suspension (closeCheck, finishRetroAfterClose).
	if podFree {
		if err := e.suspendPod(ctx, tx, issue); err != nil {
			return err
		}
	}
	// The issues above this one on its Dispatch chain are its own chain's: the read walks it alone
	// (ReadChainsOf).
	chains, err := record.ReadChainsOf(ctx, tx, e.store, issue.Project, []string{issue.Key})
	if err != nil {
		return err
	}
	if err := e.tellAbove(ctx, tx, chains, issue.Key, status == "done", leftNotice(issue, status, pr, childrenNotDone(chains, issue.Key))); err != nil {
		return err
	}
	// A merged issue above this one waits in verifying for the issues beneath it, among the terms
	// of its close: its checks are read again, which reads its children from Dispatch after this
	// leave, and its close is judged (judgeClose).
	for _, key := range chains.Above(issue.Key) {
		current, err := e.store.Issue(ctx, tx, key)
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
	// The retro opens after the close, as the check does, so its start follows the stops above.
	if err := e.openRetroAfterClose(ctx, tx, issue, plan, pr, chains); err != nil {
		return err
	}
	if !merged {
		return nil
	}
	return e.openCheckIfMerged(ctx, tx, issue, pr, path, true)
}

// checkPathAtClose finds what the check will use or wait for before the close retires claims.
func (e *Engine) checkPathAtClose(ctx context.Context, tx pgx.Tx, pr *record.PullRequest) (stackedCheckPath, error) {
	if pr == nil || pr.State != record.PullRequestMerged {
		return stackedCheckPath{}, nil
	}
	if pr.MergedIntoIssueBase {
		return e.stackedMergePath(ctx, tx, pr, nil)
	}
	return stackedCheckPath{carrier: pr}, nil
}

// openCheckIfMerged opens the production check on the carrying merge when the project checks
// production. If that merge is still owed, it records a wait on pr only when a checking role
// is configured. With neither a carrier nor a wait, it records nothing and logs the missing
// path if pr is merged and the project checks production.
func (e *Engine) openCheckIfMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest, path stackedCheckPath, wake bool) error {
	if path.waitFor != "" && e.checkRole() != "" {
		e.logOnCommit(ctx, "workflow: production check waits for a later merge to carry the change past other issues' branches",
			"issue", issue.Key, "pullRequest", pr.Number, "base", path.waitFor, "defaultBranch", issue.DefaultBranch)
		return e.store.SetStackedCheckWait(ctx, tx, issue.Key, pr.Branch, path.waitFor, path.after)
	}
	if path.carrier == nil {
		if pr != nil && pr.State == record.PullRequestMerged && e.checkRole() != "" {
			e.logOnCommit(ctx, "workflow: the recorded merges could not be followed, so no production check opened",
				"issue", issue.Key, "pullRequest", pr.Number, "base", pr.Base, "defaultBranch", issue.DefaultBranch, "mergedAt", pr.MergedAt)
		}
		return nil
	}
	return e.openCheck(ctx, tx, issue, carriedMerge(issue, *path.carrier), wake)
}

// closeCheckOfARunThatLeft closes an earlier run's open production check as not run, when issue
// ran again since the check opened (ranAgain), through dispatchIssue, transition or
// LeaveUnresumable alike. pr is issue's pull request row as the leave read it, merged whether the
// leave is a done of a merged pull request, and path what that close's check will use or wait for
// (checkPathAtClose). On done, it keeps the check open for replacement if the pull request is
// merged and both its merge and the check path's merge differ from the earlier check's merge
// (checksMerge). For a stacked merge the check uses a later merge that carries the change out
// of other issues' branches. A wait for a base or a missing path cannot replace the check.
//
// markCheckClosed ends the check and its look's task (retireLook), but does not write Dispatch
// status, close the issue, or suspend the pod. The leave decides those. An issue whose generation
// did not increase, such as a done issue that a person parks and sets done again, keeps its check.
func (e *Engine) closeCheckOfARunThatLeft(ctx context.Context, tx pgx.Tx, issue record.Issue, status string, pr *record.PullRequest, merged bool, path stackedCheckPath) error {
	check, err := e.earlierRunsOpenCheck(ctx, tx, issue)
	if err != nil || check == nil {
		return err
	}
	message := "workflow: production check of a run that left with no merge closes as not run"
	if merged && (pr.MergedIntoIssueBase || !e.checksMerge(*check, mergeOf(issue, *pr))) {
		if path.carrier != nil && !e.checksMerge(*check, carriedMerge(issue, *path.carrier)) {
			return nil
		}
		message = "workflow: production check closes as not run because the new run's merge opens no check now"
	}
	e.logOnCommit(ctx, message, "issue", issue.Key,
		"mergeCommit", check.MergeSHA, "status", status, "generation", issue.Generation, "openedGeneration", check.OpenedGeneration)
	return e.markCheckClosed(ctx, tx, check, record.CheckNotRun, "")
}

// leftNotice is the reason of the child-closed or child-status notice that tells the architect
// above child that it left Legion's work at status (leave). It starts with "<KEY> is <status>",
// and it names after that what the departure leaves for that architect to act on
// (dispatch://INFRA-3178/spec R4). The first is the child's pull request while it is open: the
// daemon closes no pull request, and a merge of it later closes nothing (merged). The second is
// open, each Dispatch child of child that is not done, with the status Dispatch shows it at, in key
// order (childrenNotDone): the departure ends the child alone (R20 of dispatch://INFRA-3320), so an
// issue under it in Legion's work goes on, and one out of it stays out, and Dispatch closes child
// only once each of them is done (R24). A child with nothing to name gets the first sentence alone,
// so every reader of that bare reason stays valid. The record holds no state that says a pull
// request is in the merge queue (the daemon hears only GitHub's removal from it,
// intake.PullRequestDequeued), so the notice cannot say so.
func leftNotice(child record.Issue, status string, pr *record.PullRequest, open []string) string {
	reason := fmt.Sprintf("%s is %s", child.Key, status)
	if pr != nil && pr.State == record.PullRequestOpen {
		reason += fmt.Sprintf(". Its pull request #%d is open", pr.Number)
	}
	if len(open) > 0 {
		reason += ". Under it, not done: " + strings.Join(open, ", ")
	}
	return reason
}

// suspendPod queues the deletion of issue's pod with the disk it ran on (record.IssueSuspend),
// fenced by the issue's own generation. The row goes on carrying the tree the issue's record
// stores and that tree root's run, its tree_generation (record.Issue.TreeRun), which the release
// before requires of it and reads as the tree's run (record.IssueSuspend) and which no decision of
// this release reads: a root's next change raises its generation and leaves that run. An issue
// whose stored tree root is not recorded carries its own generation there.
func (e *Engine) suspendPod(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	treeGeneration := issue.Generation
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	if root != nil {
		treeGeneration = root.TreeRun()
	}
	return e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: treeGeneration})
}

// releaseParkedClaim queues the row that clears the issue's Dispatch claim when the issue is
// parked rather than closed: Dispatch releases a claim at a close alone. The row carries
// nothing of the holder, which it reads with the issue's record when it runs, and no run or
// phase-entry fence (record.FenceOf): it is judged on the issue's record then, so a row that runs
// after a return to work leaves the claim to the run that returned and writes why
// (record.ClaimLeftIssueRuns).
func (e *Engine) releaseParkedClaim(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	if status == "done" {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.ClaimRelease{})
}

// LeaveUnresumable ends the run of a root waiting on a person that may not resume (Unresumable,
// admit's releaseUnresumable): its phase is done, so it is out of Legion's work and nothing starts
// for it, its claims stop as a stop at the status the root stands at stops them (leave), and a
// person's todo on it opens a new run (NewRun), as for any issue at phase done. That status is the
// move, so no status write the daemon queued before it lands over it, as for any move out of
// Legion's work (dispatchIssue), and each count a dropped row's option put on the issues it moves
// goes back with the row once the root has left (dropStatusWrites).
func (e *Engine) LeaveUnresumable(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	return e.dropStatusWrites(ctx, tx, root.Key, func() error {
		if err := e.endTaskWithLeave(ctx, tx, &root, false); err != nil {
			return err
		}
		return e.leave(ctx, tx, root, root.Status)
	})
}

// stopTaskAtLeave ends the running step of issue's task as stop_task ends it, as the issue leaves
// Legion's work at status (leave), whoever wrote the status: a backlog, icebox, triage, or a done
// that is not the merge's close (dispatch://INFRA-4730, the architect's decision of 2026-11-23).
// The end of the step the issue stands in is named stopped (nameEnd), which the fact's settle
// writes, and the task stays at that step, stopped, with the leave as its reason
// (record.Store.StopTask): neither done nor left, since its run goes on. Its claims stop with the
// leave itself (everyClaim), so no step_stop is queued, and no hold is written, since the issue is
// out of work. A todo resumes the task at a new entry (ReturnToWork, resumeStoppedTask), and a
// later version of the plan may change it as it may change any stopped task (versionRefusal). A
// task that is not running keeps where and how it stands: one waiting for its first step, one its
// owner stopped already, and one that is done or left. So does a run with no plan rows.
func (e *Engine) stopTaskAtLeave(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, s := range scopes {
		if !s.walk.Stored || s.walk.State != record.TaskRunning {
			continue
		}
		if step, ok := standingStep(s.walk, s.issue); ok {
			if err := e.nameEnd(ctx, s.issue, step, stepStopped); err != nil {
				return err
			}
		}
		if err := e.store.StopTask(ctx, tx, issue.Key, issue.Generation, s.walk.Task, taskLeaveReason(issue.Key, status)); err != nil {
			return err
		}
	}
	return nil
}

// taskLeaveReason is the persisted reason for a task stopped when its issue
// left the workflow. resumeStoppedTask uses it to recognize those stops.
func taskLeaveReason(key, status string) string { return key + " is " + status }

// endedState is the state the task of w ends its run in: done where its last step passed, which
// is the merge's close (merged), and left at every other end of its run: a close_root, a root
// waiting on a person that may not resume, and each new run (NewRun), whose old task did not pass
// and whose run takes a task of its own. Either way the task keeps its place. A task that already
// ended, done or left, keeps the state that end wrote, since nothing moves it again.
func endedState(w Walk, merged bool) record.TaskState {
	switch {
	case w.State == record.TaskDone || w.State == record.TaskLeft:
		return w.State
	case merged:
		return record.TaskDone
	}
	return record.TaskLeft
}

// endTaskWithLeave ends each task at its own place (endTasks) and writes the issue done. Only the
// merging task ends done at a merge close or a close on the checks; tasks that already ended keep
// their state. A leave that keeps the run stops its running tasks instead (stopTaskAtLeave).
func (e *Engine) endTaskWithLeave(ctx context.Context, tx pgx.Tx, issue *record.Issue, merged bool) error {
	if err := e.endTasks(ctx, tx, issue, phase.Done, merged); err != nil {
		return err
	}
	issue.Phase, issue.Hold, issue.Awaiting, issue.ChildrenWait = phase.Done, nil, nil, nil
	return e.WriteIssue(ctx, tx, *issue)
}

// endTasks ends each task of issue's run where it stands, moved to the phase to, in the state its
// end gives it (endedState), and writes no issue: the close writes it done after (endTaskWithLeave),
// and the end of a next change with no pull request stands it in verifying with its task done
// (endChange).
func (e *Engine) endTasks(ctx context.Context, tx pgx.Tx, issue *record.Issue, to phase.Phase, merged bool) error {
	scopes, err := e.scopes(ctx, tx, *issue)
	if err != nil {
		return err
	}
	for i := range scopes {
		s := &scopes[i]
		if err := e.moveTask(ctx, tx, s, to, s.walk.Place, endedState(s.walk, merged && s.walk.Merges)); err != nil {
			return err
		}
		// The issue stands where the last move left its running steps, read fresh after it.
		issue.Running = s.issue.Running
	}
	return nil
}

// takeAwaitedMerge moves merged into verifying where it awaits its merge on a pull request already
// merged (closeMergedOn): an issue that returns to Legion's work in merging, or held from it,
// after its pull request merged while it was out of work (return's backInWork). A merge recorded as
// one into another issue's branch moves nothing. It tells nobody: the wait's own notice comes with
// the entry into verifying (waitEntered).
func (e *Engine) takeAwaitedMerge(ctx context.Context, tx pgx.Tx, merged record.Issue) error {
	if !awaitsMerge(merged) {
		return nil
	}
	pr, err := e.store.MergePullRequestRow(ctx, tx, merged.Key)
	if err != nil || pr == nil || pr.State != record.PullRequestMerged {
		return err
	}
	return e.closeMergedOn(ctx, tx, merged, pr)
}

// awaitsMerge says whether issue awaits its merge: it stands in merging (record.StandsIn), held
// from it included, as by a failed merger's claim, an escalation, a stopped task's hold or the hold
// the upgrade's data move left an issue that was held in production_check. The merge is what ends
// merging, so a merged pull request there is a move into verifying still owed rather than a merger
// still at work. A parent held for its children from merging stands at its retro (record.StandsAt)
// and awaits no merge: its release leads it there (waitsToCloseOnMerge). It stays a question of its
// own rather than folding into record.Accepted: an issue in retro has been accepted and does not
// await its merge, and this is what takes an issue's merge (merged, closeMerged), what takes a
// merge already recorded (takeAwaitedMerge, WriteDueCloses) and what keeps that merge against a
// later pull request (pullRequestOpened, through waitsToCloseOnMerge).
func awaitsMerge(issue record.Issue) bool {
	return record.StandsIn(issue, phase.Merging)
}

// waitsToCloseOnMerge says whether issue waits to close on a merge the record holds for it, so a
// pull request opened from its branch later is not recorded over that merge (pullRequestOpened):
// GitHub never sends the merge again. It awaits its merge (awaitsMerge), or it is a parent held for
// its children (record.HeldForChildren), whose release leads it into merging, where the merge
// already made is taken (closeMerged: into verifying): the release itself moves it there where the
// hold is from merging (StartHeldRetro), and the completion of the retro the release starts does
// where the hold is from retro, on a run whose row of run_retros holds retro_beside_merge false
// (transition). An issue that waits in verifying on its merge keeps that merge too, which
// pullRequestOpened reads beside this.
func waitsToCloseOnMerge(issue record.Issue) bool {
	return awaitsMerge(issue) || record.HeldForChildren(issue)
}
