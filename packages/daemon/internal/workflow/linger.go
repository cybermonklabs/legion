package workflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) leave(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string, nativeWorkers ...claim.Token) error {
	return e.leaveCutting(ctx, tx, issue, status, by, true, false, nil, nativeWorkers...)
}

// leaveHolding is leave where the caller knows whether this leave's writer is one whose move holds
// what the leave reaches. Dispatch decides who may stop work (R36): only a person or the project's
// controller can remove the label, and Dispatch refuses the rest with 403; a park it accepted from a
// person, the controller or a session stops work, each with the authority Dispatch checked. A leave
// from any other mover (the daemon's own write that no person or controller asked for, or a read
// that names no mover) is an internal park, which keeps the runs beneath the issue for its return,
// as a release for want of a slot does. seq is the Dispatch sequence of the issue's own event that
// made the stop, zero where the caller does not know it (see record.StopInput.BySeq). actor names
// who made the stop (record.StopInput.Actor).
func (e *Engine) leaveHolding(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string, holds bool, seq int64, actor string, nativeWorkers ...claim.Token) error {
	if !holds || !stopsWork(status) {
		return e.leave(ctx, tx, issue, status, by, nativeWorkers...)
	}
	cause := record.StopBacklog
	if status == labelRemovedLeave {
		cause = record.StopLabelRemoved
	}
	in := record.StopInput{Issue: issue.Key, By: issue.Key, Cause: cause, BySeq: seq, Actor: actor}
	if status == labelRemovedLeave {
		reaches, err := e.stopReaches(ctx, tx, issue)
		if err != nil {
			return err
		}
		in.SparesIssue = reaches[issue.Key] != stopReachesIssue
	}
	if !in.SparesIssue {
		if won, err := e.fenceStop(ctx, tx, issue.Key, in); err != nil || !won {
			return err
		}
	}
	return e.stopLeaving(ctx, tx, issue, status, by, in)
}

func (e *Engine) stopLeaving(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string, in record.StopInput) error {
	in.LeaveStatus = status
	fenced, err := e.ApplyStop(ctx, tx, issue, in)
	if err != nil {
		return err
	}
	spare := e.spareProvenRuns
	if in.Alone {
		spare = e.spareTree
	}
	if fenced, err = spare(ctx, tx, issue, fenced); err != nil {
		return err
	}
	return e.leaveCutting(ctx, tx, issue, status, by, true, true, fenced)
}

type taskStopMarksKey struct{}

// WithTaskStopMarks identifies stops marked by task custody earlier in the same fact.
// Their legacy claims still need release rows.
func WithTaskStopMarks(ctx context.Context, marked func(string) bool) context.Context {
	return context.WithValue(ctx, taskStopMarksKey{}, marked)
}

func stopNeedsRelease(ctx context.Context, issue record.Issue) bool {
	if issue.StoppedBy == "" {
		return true
	}
	return taskStopMarked(ctx, issue.Key)
}

type clearedStopKey struct{}

// WithClearedStop identifies the issue whose stop the task custody write clears earlier in the same
// fact, on an authorized move back to todo.
func WithClearedStop(ctx context.Context, cleared func(string) bool) context.Context {
	return context.WithValue(ctx, clearedStopKey{}, cleared)
}

// StopCleared reports whether the task custody write of this fact cleared the stop of key.
func StopCleared(ctx context.Context, key string) bool {
	cleared, ok := ctx.Value(clearedStopKey{}).(func(string) bool)
	return ok && cleared(key)
}

func taskStopMarked(ctx context.Context, key string) bool {
	marked, ok := ctx.Value(taskStopMarksKey{}).(func(string) bool)
	return ok && marked(key)
}

// fenced holds the members of the issue's tree the stop leaves as they stand: those whose claim of it
// already stood, also one that has run again since on its own move, and those that joined after it.
func (e *Engine) leaveCutting(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string, cutsTurn, holding bool, fenced map[string]bool, nativeWorkers ...claim.Token) error {
	if err := e.leaveSteps(ctx, tx, issue, status, by, cutsTurn, holding, fenced, nativeWorkers); err != nil {
		return err
	}
	return e.dropUnreadRows(ctx, tx, issue.Key, status)
}

func (e *Engine) leaveCancelledChild(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	left, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return err
	}
	if err := e.store.DropStatusWrites(ctx, tx, left.Key); err != nil {
		return err
	}
	if err := record.ForgetPodFailures(ctx, tx, left.Key); err != nil {
		return err
	}
	if err := e.store.EndFlowRun(ctx, tx, left, e.now(), "cancelled"); err != nil {
		return err
	}
	if err := e.endSlotBinding(ctx, tx, &left); err != nil {
		return err
	}
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, left.Key)
	if err != nil {
		return err
	}
	for _, check := range checks {
		if err := e.markCheckClosed(ctx, tx, &check, record.CheckNotRun, ""); err != nil {
			return err
		}
	}
	left.Status, left.NextChange = record.DoneStatus, 0
	if err := e.endTaskWithLeave(ctx, tx, &left, "cancelled"); err != nil {
		return err
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return err
	}
	beneath := record.Beneath(issue, members)
	reaches, err := e.stopReaches(ctx, tx, beneath...)
	if err != nil {
		return err
	}
	cut := slices.DeleteFunc(beneath, func(member record.Issue) bool { return !stopEligibleForRelease(ctx, member, reaches) })
	reason := fmt.Sprintf("%s was cancelled", left.Key)
	request := record.SuperviseRequest{Op: "issue_close", CutsTurn: true, FoldedClose: fact.FoldedCloseSeq > 0, Reason: reason}
	for _, member := range append(cut, issue) {
		if err := e.superviseIssueClaims(ctx, tx, member, request, false); err != nil {
			return err
		}
	}
	if fact.FoldedCloseSeq > 0 {
		root, err := e.store.Issue(ctx, tx, issue.Tree)
		if err != nil {
			return err
		}
		if root != nil {
			if err := e.replacePendingSuspension(ctx, tx, issue.Key, record.IssueSuspend{
				Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun(),
			}); err != nil {
				return err
			}
		}
	}
	return e.dropUnreadRows(ctx, tx, left.Key, left.Status)
}

func (e *Engine) leaveSteps(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string, cutsTurn, holding bool, fenced map[string]bool, nativeWorkers []claim.Token) error {
	e.logOnCommit(ctx, "workflow: issue left the workflow", "issue", issue.Key, "tree", issue.Tree, "status", status)
	if err := record.ForgetPodFailures(ctx, tx, issue.Key); err != nil {
		return err
	}
	// A root's leave other than done ends its tree's runs. Every other leave ends the issue's own
	// run: ApplyStop ends the runs of the members beneath a named issue, never the named issue's.
	if claim.IsTreeRoot(issue.Key, issue.Tree) && status != "done" {
		if err := e.endTreeFlowRuns(ctx, tx, issue, status, fenced); err != nil {
			return err
		}
	} else if err := e.store.EndFlowRun(ctx, tx, issue, e.now(), status); err != nil {
		return err
	}
	if err := e.endSlotBinding(ctx, tx, &issue); err != nil {
		return err
	}
	if err := e.store.ClearReleasedForWait(ctx, tx, issue.Key); err != nil {
		return fmt.Errorf("clear the slot release of %s for what it waits on: %w", issue.Key, err)
	}
	if err := e.untellUnresumedChanges(ctx, tx, issue); err != nil {
		return err
	}
	if err := e.closeCheckOfARunThatLeft(ctx, tx, issue, status); err != nil {
		return err
	}
	if !holding && record.VerificationParked(issue) {
		if err := e.resumeChecks(ctx, tx, issue); err != nil {
			return err
		}
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		if issue.Lingers() {
			plan, err := e.retroAtClose(ctx, tx, issue, status)
			if err != nil {
				return err
			}
			pr, err := e.taskPullRequest(ctx, tx, issue, plan)
			if err != nil {
				return err
			}
			retro, err := e.keptRetroAgents(ctx, tx, issue, plan)
			if err != nil {
				return err
			}
			if err := e.tellKeptTurns(ctx, tx, issue, status, by, retro, plan.runningAgent(), ""); err != nil {
				return err
			}
			return e.openRetroAfterClose(ctx, tx, issue, plan, pr)
		}
		if err := e.leaveBases(ctx, tx, issue); err != nil {
			return err
		}
		if held, err := record.OperatorHoldsTree(ctx, e.store, tx, issue); err != nil || held {
			if err != nil {
				return err
			}
			return e.leaveUnderOperator(ctx, tx, issue, status)
		}
		plan, err := e.retroAtClose(ctx, tx, issue, status)
		if err != nil {
			return err
		}
		if err := e.beginLinger(ctx, tx, issue, status, plan, by, cutsTurn, holding, fenced, nativeWorkers...); err != nil {
			return err
		}
		if err := e.releaseParkedClaim(ctx, tx, issue, status); err != nil {
			return err
		}
		if status != "done" {
			return nil
		}
		pr, err := e.taskPullRequest(ctx, tx, issue, plan)
		if err != nil {
			return err
		}
		return e.openRetroAfterClose(ctx, tx, issue, plan, pr)
	}
	plan, err := e.retroAtClose(ctx, tx, issue, status)
	if err != nil {
		return err
	}
	if issue.Phase != phase.Done {
		if err := e.endTaskWithLeave(ctx, tx, &issue, status); err != nil {
			return err
		}
	}
	pr, err := e.newestMergeOfRun(ctx, tx, issue, nil)
	if err != nil {
		return err
	}
	op := record.SuperviseOp("end_session")
	if status == "done" {
		op = "issue_close"
	}
	retro, err := e.keptRetroAgents(ctx, tx, issue, plan)
	if err != nil {
		return err
	}
	podFree := len(retro) == 0 && len(nativeWorkers) == 0
	var checking claim.Token
	if !holding && status != "done" {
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
	spared := spareClaim(slices.Concat(retro, nativeWorkers), checking)
	if !holding || stopNeedsRelease(ctx, issue) {
		request := record.SuperviseRequest{Op: op, CutsTurn: cutsTurn && status != record.DoneStatus,
			Release: stopsWork(status) && op == "end_session", Reason: leftReason(issue.Key, status)}
		if err := e.superviseIssueClaims(ctx, tx, issue, request, holding, spared...); err != nil {
			return err
		}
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
	if podFree {
		suspension := record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun()}
		if status == record.DoneStatus && issue.ClosedOnChecksAt != nil && !record.OutOfWorkflow(issue.DispatchStatus) {
			if err := e.replacePendingSuspension(ctx, tx, issue.Key, suspension); err != nil {
				return err
			}
		} else if err := e.enqueue(ctx, tx, issue.Key, suspension); err != nil {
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
	return e.openRetroAfterClose(ctx, tx, issue, plan, pr)
}

// endTreeFlowRuns ends the runs of the root's tree, each but the run of a member fenced by the stop
// that leaves the root: that stop already reached it, and a run it holds began on its own move since.
func (e *Engine) endTreeFlowRuns(ctx context.Context, tx pgx.Tx, root record.Issue, status string, fenced map[string]bool) error {
	if len(fenced) == 0 {
		return e.store.EndTreeFlowRuns(ctx, tx, root, e.now(), status)
	}
	members, err := e.treeMembers(ctx, tx, root)
	if err != nil {
		return err
	}
	for _, member := range members {
		if fenced[member.Key] {
			continue
		}
		if err := e.store.EndFlowRun(ctx, tx, member, e.now(), status); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) replacePendingSuspension(ctx context.Context, tx pgx.Tx, issue string, suspension record.IssueSuspend) error {
	row, err := record.NewOutboxRow(issue, suspension, e.now())
	if err != nil {
		return err
	}
	// The new suspension must follow this transition's stop rows.
	id, err := e.store.EnqueueID(ctx, tx, row)
	if err != nil {
		return err
	}
	return e.store.DropOlderUnattemptedSuspensions(ctx, tx, row, id)
}

func (e *Engine) dropUnreadRows(ctx context.Context, tx pgx.Tx, key, status string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	return e.dropUnwaitedBasisSeeds(ctx, tx, key)
}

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

func leaveState(w Walk, status string) record.TaskState {
	switch {
	case w.State == record.TaskDone || w.State == record.TaskLeft:
		return w.State
	case status == "done":
		return record.TaskDone
	}
	return record.TaskLeft
}

func (e *Engine) endTaskWithLeave(ctx context.Context, tx pgx.Tx, issue *record.Issue, status string) error {
	if err := e.endTasks(ctx, tx, issue, phase.Done, status); err != nil {
		return err
	}
	issue.SetChildrenWait(nil)
	issue.Awaiting = nil
	return e.WriteIssue(ctx, tx, *issue)
}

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
		issue.Running, issue.OwnState = s.issue.Running, s.issue.OwnState
	}
	return nil
}

func (e *Engine) releaseParkedClaim(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	if status == "done" {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.ClaimRelease{})
}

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

func leftNotice(child record.Issue, status string, names []string, members []record.Issue) string {
	reason := leftReason(child.Key, status)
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

func (e *Engine) leaveUnderOperator(ctx context.Context, tx pgx.Tx, root record.Issue, status string) error {
	e.logOnCommit(ctx, "workflow: a waiting root left the workflow while the operator runs a tree under its key; the operator's tree is left alone",
		"issue", root.Key, "tree", root.Tree, "status", status)
	if err := e.endTaskWithLeave(ctx, tx, &root, status); err != nil {
		return err
	}
	return e.releaseParkedClaim(ctx, tx, root, status)
}

func (e *Engine) LeaveUnslotted(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	if err := e.store.DropStatusWrites(ctx, tx, root.Key); err != nil {
		return err
	}
	return e.leaveCutting(ctx, tx, root, root.Status, "Legion's admission", !root.HandedOver, false, nil)
}

func (e *Engine) mergesOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, reader string) ([]*record.PullRequest, *record.PullRequest, error) {
	selected, err := e.store.MergeRunPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	return e.mergesOfRunWithSelected(ctx, tx, issue, selected, reader)
}

func (e *Engine) mergesOfRunWithOwn(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest, reader string) ([]*record.PullRequest, *record.PullRequest, error) {
	var selected []record.PullRequest
	if own != nil {
		selected = []record.PullRequest{*own}
	}
	return e.mergesOfRunWithSelected(ctx, tx, issue, selected, reader)
}

func (e *Engine) mergesOfRunWithSelected(ctx context.Context, tx pgx.Tx, issue record.Issue, selected []record.PullRequest, reader string) ([]*record.PullRequest, *record.PullRequest, error) {
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, nil, err
	}
	snapshot := e.snapshotRow(issue, nil, set)
	var merges []*record.PullRequest
	for i := range selected {
		pr := &selected[i]
		if snapshot == nil {
			snapshot = e.snapshotRow(issue, pr, nil)
		}
		if record.IssueMerged(pr) && ownMergeOfRun(pr, issue, run) {
			merges = append(merges, pr)
		}
	}
	for at := range set {
		pr := &set[at]
		if !record.IssueMerged(pr) || pr.Task != "" || !madeInRun(pr, false, issue, run) ||
			slices.ContainsFunc(selected, func(own record.PullRequest) bool { return e.samePullRequest(own, *pr) }) {
			continue
		}
		merges = append(merges, pr)
	}
	if len(merges) == 0 {
		if held := e.heldSnapshotMerge(ctx, issue, snapshot, reader); held != nil {
			merges = append(merges, held)
		}
	}
	return merges, snapshot, nil
}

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

func (e *Engine) heldSnapshotMerge(ctx context.Context, issue record.Issue, snapshot *record.PullRequest, reader string) *record.PullRequest {
	if snapshot == nil || snapshot.State != record.PullRequestMerged {
		return nil
	}
	e.logOnCommit(ctx, "workflow: no merge of the issue's run counts, so the merge its snapshot names, which the record holds merged, is its merge as on main (D10)",
		"issue", issue.Key, "tree", issue.Tree, "reader", reader, "pullRequest", prName(snapshot.Repo, snapshot.Number), "mergeCommit", snapshot.MergeSHA,
		"mergedAt", snapshot.MergedAt)
	return snapshot
}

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

func (e *Engine) keepMergeOfRun(ctx context.Context, tx pgx.Tx, issue *record.Issue, merge record.PullRequest, takingLinked bool) (bool, error) {
	before := issue.Merge
	if _, err := e.store.PutMergeSnapshot(ctx, tx, issue.Key, e.mergeOf(*issue, merge)); err != nil {
		return false, err
	}
	fresh, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil || fresh == nil {
		return false, err
	}
	issue.Merge = fresh.Merge
	if e.snapshotNames(*issue, merge.Repo, merge.Number) {
		var takenLinked *record.PullRequest
		if takingLinked && merge.Linked && merge.Task == "" {
			takenLinked = &merge
		}
		if err := e.deliveryOfRun(ctx, tx, *issue, issue.Merge, takenLinked); err != nil {
			return false, err
		}
	}
	return issue.Merge.Number != before.Number || issue.Merge.SHA != before.SHA || !e.sameRepository(issue.Merge.Repo, before.Repo), nil
}

func madeInRun(pr *record.PullRequest, own bool, issue record.Issue, run *record.RunRetro) bool {
	return changedInRun(pr.MergedAt, own, issue, run)
}

func ownMergeOfRun(pr *record.PullRequest, issue record.Issue, run *record.RunRetro) bool {
	return madeInRun(pr, true, issue, run) || pr.MergedAsOwn
}

func changedInRun(made time.Time, own bool, issue record.Issue, run *record.RunRetro) bool {
	if made.IsZero() {
		return true
	}
	if run == nil {
		return own || issue.Phase != phase.Admitted && issue.Phase != phase.AwaitingPerson
	}
	return !madeBeforeStart(made, run.StartedAt)
}

func madeBeforeStart(made, start time.Time) bool {
	return !made.IsZero() && made.Before(start.Truncate(time.Second))
}

func (e *Engine) mergedAfter(pr, other, applied *record.PullRequest) bool {
	if order := record.CompareMergeTimes(pr, other); order != 0 {
		return order > 0
	}
	if applied != nil && (e.samePullRequest(*applied, *pr) || e.samePullRequest(*applied, *other)) {
		return e.samePullRequest(*applied, *pr)
	}
	return pr.ChangedAfter(other)
}

// closeCheckOfARunThatLeft closes as not run each open production check of a done issue, which
// starts no look, and each open check of an earlier run of an issue that left otherwise.
func (e *Engine) closeCheckOfARunThatLeft(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	checks, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, check := range checks {
		if status != record.DoneStatus && !ranAgain(issue, check) {
			continue
		}
		e.logOnCommit(ctx, "workflow: production check of an issue that left closes as not run", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "status", status, "generation", issue.Generation, "openedGeneration", check.OpenedGeneration)
		if err := e.markCheckClosed(ctx, tx, &check, record.CheckNotRun, ""); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) linkedMergeOfTask(ctx context.Context, tx pgx.Tx, s TaskScope, applied *record.PullRequest, ownAbsenceKnown bool) (*record.PullRequest, error) {
	if s.plan == nil || !s.walk.Merges || !s.awaitsMerge() || s.plan.Implements(s.Task()) {
		return nil, nil
	}
	named, _, err := e.store.LatestRunPullRequest(ctx, tx, s.taskID, s.walk.Place)
	if err != nil || named != nil {
		return nil, err
	}
	if !ownAbsenceKnown {
		own, err := e.store.MergePullRequestRow(ctx, tx, s.issue.Key)
		if err != nil || own != nil {
			return nil, err
		}
	}
	eligible, snapshot, err := e.mergesOfRunWithOwn(ctx, tx, s.issue, nil, "the merge snapshot")
	if err != nil {
		return nil, err
	}
	pr := e.newestMerge(eligible, applied, snapshot)
	if !record.IssueMerged(pr) || !pr.Linked || pr.Task != "" {
		return nil, nil
	}
	return pr, nil
}

func awaitsMerge(issue record.Issue) bool {
	return record.StandsIn(issue, phase.Merging)
}

func (s TaskScope) awaitsMerge() bool {
	return s.standsAt() == phase.Merging
}

func InWorkflow(issue record.Issue) bool {
	return issue.Standing().InWorkflow(record.OutOfWorkflow)
}

func taskCloseWorkerClaims(ctx context.Context, tx pgx.Tx, issue record.Issue, workers []intake.TaskCloseWorker) ([]claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	var kept []claim.Token
	for _, worker := range workers {
		if worker.Issue != issue.Key {
			continue
		}
		if worker.Session == "" {
			token, err := queuedCloseRetroClaim(ctx, tx, worker)
			if err != nil {
				return nil, err
			}
			kept = spareClaim(kept, token)
			continue
		}
		var token claim.Token
		err := tx.QueryRow(ctx, `
			select c.token
			from task_agent_launches l
			join task_issue_custody team on team.issue = l.issue and team.team_run = l.team_run
			join issues i on i.key = team.issue
			join claims c on c.token = l.claim_token and c.issue = i.key
			left join pending_task_deliveries d on d.claim_token = c.token
			where l.issue = $1 and c.project = $2
			  and l.task_key = $3 and l.attempt = $4::uuid and l.launch = $5 and l.team_run = $6::uuid
			  and l.session = $7 and c.session = l.session and l.session <> '' and l.ended_at is null
			  and i.stopped_by = '' and not c.over and c.state in ('ready', 'idle', 'working')
			  and c.generation = l.process_generation and c.process_ended_generation is distinct from c.generation
			  and c.locator = l.process_locator
			  and (d.claim_token is null or (d.delivery_id = l.binding_id::text and
			       d.task_launch @> jsonb_build_object('delivery_id', d.delivery_id, 'issue', l.issue, 'task', l.task_key,
			           'attempt', l.attempt, 'launch', l.launch, 'team_run', l.team_run, 'binding_id', l.binding_id)))`,
			issue.Key, project, worker.Task, worker.Attempt, worker.Launch, worker.TeamRun, worker.Session).Scan(&token)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		kept = spareClaim(kept, token)
	}
	return kept, nil
}

func queuedCloseRetroClaim(ctx context.Context, tx pgx.Tx, retro intake.TaskCloseWorker) (claim.Token, error) {
	var token claim.Token
	err := tx.QueryRow(ctx, `
		select coalesce(open.claim_token, $4)
		from task_issue_custody team
		join issues i on i.key = team.issue
		left join lateral (select l.claim_token, l.launch from task_agent_launches l
			where l.issue = team.issue and l.team_run = team.team_run and l.task_key = $2 and l.attempt = $3::uuid and l.ended_at is null
			order by l.launch desc limit 1) open on true
		where team.issue = $1 and team.team_run = $5::uuid and i.stopped_by = '' and (open.launch is null or open.launch >= $6)`,
		retro.Issue, retro.Task, retro.Attempt, retro.Claim, retro.TeamRun, retro.Launch).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return token, err
}

// stopsWork says whether a leave with this status stops the issue's work rather than closing it. It
// is not the test of whether the leave cuts a running turn: that is #10680's rule, that only an
// issue's own stop cuts, which each caller keeps as it has it.
func stopsWork(status string) bool {
	return status == labelRemovedLeave || record.OutOfWorkflow(status) && status != record.DoneStatus
}

const labelRemovedLeave = "unlabelled"

const legionLabelRemoved = "the legion label was removed"

func leftReason(key, status string) string {
	if status == labelRemovedLeave {
		return key + ": " + legionLabelRemoved
	}
	return fmt.Sprintf("%s is %s", key, status)
}

func (e *Engine) beginLinger(ctx context.Context, tx pgx.Tx, root record.Issue, status string, plan retroClosePlan, by string, cutsTurn, holding bool, fenced map[string]bool, nativeWorkers ...claim.Token) error {
	until := e.lingerAt()
	members, err := e.treeMembers(ctx, tx, root)
	if err != nil {
		return err
	}
	open, err := e.store.OpenRetrosOfTree(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	spared := record.LingerRetroAgents(open)
	if plan.kind != retroCloseNone {
		spared[root.Key] = spareClaim(spared[root.Key], plan.agent)
	}
	rootRetros := slices.Clone(spared[root.Key])
	root.LingerUntil = &until
	if err := e.endTaskWithLeave(ctx, tx, &root, status); err != nil {
		return err
	}
	stops := stopsWork(status)
	var shown map[string]string
	if status == record.DoneStatus {
		if shown, err = e.shownStatuses(ctx, tx, members); err != nil {
			return err
		}
	}
	for _, member := range members {
		if member.Key != root.Key && member.Closed() {
			continue
		}
		if holding && (member.Key != root.Key && member.StoppedBy != "" || member.Key == root.Key && !stopNeedsRelease(ctx, root)) || fenced[member.Key] {
			continue
		}
		workers, err := record.LingerCheckWorkers(ctx, e.store, tx, member, holding)
		if err != nil {
			return err
		}
		for _, worker := range workers {
			spared[member.Key] = spareClaim(spared[member.Key], worker)
		}
		keep := spared[member.Key]
		if member.Key == root.Key {
			keep = slices.Concat(keep, nativeWorkers)
		}
		request := record.SuperviseRequest{Op: "end_session", CutsTurn: cutsTurn, Release: stops,
			Reason: fmt.Sprintf("the tree of %s lingers", root.Key)}
		if status == record.DoneStatus && member.Key != root.Key && shown[member.Key] == record.DoneStatus {
			// A member Dispatch shows done by its newest observation, the issue row's or the blockers
			// mirror's (R41), as a done the daemon kept in verifying, has no work left once its root
			// closed done, since Dispatch's verified close counted it done. Its claims are released now,
			// as its own done close and stopMembers release them, not at the linger's expiry.
			request = record.SuperviseRequest{Op: "issue_close", Reason: leftReason(member.Key, record.DoneStatus)}
		}
		if err := e.superviseIssueClaims(ctx, tx, member, request, holding && member.Key == root.Key, keep...); err != nil {
			return err
		}
		if len(keep) > 0 {
			continue
		}
		if err := e.enqueue(ctx, tx, member.Key, record.IssueSuspend{
			Tree: member.Tree, Generation: member.Generation, TreeGeneration: root.TreeRun(),
		}); err != nil {
			return err
		}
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
	var running []string
	for _, member := range members {
		if fenced[member.Key] {
			running = append(running, member.Key)
		}
	}
	if err := record.SpareThroughLinger(ctx, tx, root, running); err != nil {
		return err
	}
	if err := e.enqueueAt(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation}, until); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: tree lingers", "tree", root.Key, "generation", root.Generation, "until", until)
	return nil
}

func (e *Engine) stopMembers(ctx context.Context, tx pgx.Tx, root record.Issue, members []record.Issue, status, by string) error {
	if len(members) == 0 {
		return nil
	}
	open, err := e.store.OpenRetrosOfTree(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	spared := map[string][]claim.Token{}
	for _, retro := range open {
		spared[retro.Issue] = spareClaim(spared[retro.Issue], retro.Agent)
	}
	request := record.SuperviseRequest{Op: "end_session", CutsTurn: true, Release: true, Reason: leftReason(by, status)}
	for _, member := range members {
		if member.Phase != phase.Done {
			if err := e.store.EndFlowRun(ctx, tx, member, e.now(), status); err != nil {
				return err
			}
			if err := e.endTaskWithLeave(ctx, tx, &member, status); err != nil {
				return err
			}
		}
		if err := e.superviseIssueClaims(ctx, tx, member, request, true, spared[member.Key]...); err != nil {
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
	return nil
}

func (e *Engine) openStopMembers(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Issue, []record.Issue, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		if held, err := record.OperatorHoldsTree(ctx, e.store, tx, issue); err != nil || held {
			return issue, nil, err
		}
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return record.Issue{}, nil, err
	}
	root := issue
	if i := slices.IndexFunc(members, func(member record.Issue) bool { return member.Key == issue.Tree }); i >= 0 {
		root = members[i]
	}
	beneath := record.Beneath(issue, members)
	reaches, err := e.walkReaches(ctx, tx, beneath...)
	if err != nil {
		return record.Issue{}, nil, err
	}
	return root, slices.DeleteFunc(beneath, func(member record.Issue) bool { return reaches[member.Key] != stopReachesIssue }), nil
}

func (e *Engine) walkReaches(ctx context.Context, tx pgx.Tx, issues ...record.Issue) (map[string]stopReach, error) {
	reaches, err := e.stopReaches(ctx, tx, issues...)
	if err != nil {
		return nil, err
	}
	for _, issue := range issues {
		if issue.Readmitted() != nil {
			reaches[issue.Key] = stopDoesNotReach
		}
	}
	return reaches, nil
}

func (e *Engine) spareProvenRuns(ctx context.Context, tx pgx.Tx, root record.Issue, fenced map[string]bool) (map[string]bool, error) {
	if !claim.IsTreeRoot(root.Key, root.Tree) {
		return fenced, nil
	}
	members, err := e.treeMembers(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	for _, member := range members {
		if member.Key != root.Key && member.Readmitted() != nil {
			if fenced == nil {
				fenced = map[string]bool{}
			}
			fenced[member.Key] = true
		}
	}
	return fenced, nil
}

func (e *Engine) spareTree(ctx context.Context, tx pgx.Tx, root record.Issue, fenced map[string]bool) (map[string]bool, error) {
	if !claim.IsTreeRoot(root.Key, root.Tree) {
		return fenced, nil
	}
	members, err := e.treeMembers(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	if fenced == nil {
		fenced = map[string]bool{}
	}
	for _, member := range members {
		if member.Key != root.Key {
			fenced[member.Key] = true
		}
	}
	return fenced, nil
}

type stopReach uint8

const (
	stopDoesNotReach stopReach = iota
	stopReachesIssue
	stopShownDone
)

func (e *Engine) stopReaches(ctx context.Context, tx pgx.Tx, issues ...record.Issue) (map[string]stopReach, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	rows, err := e.store.DispatchIssuesOf(ctx, tx, keys)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch mirror of the issues a stop may reach: %w", err)
	}
	mirrored := make(map[string]record.DispatchIssueRow, len(rows))
	for _, row := range rows {
		mirrored[row.Key] = row
	}
	reaches := make(map[string]stopReach, len(issues))
	for _, issue := range issues {
		var row *record.DispatchIssueRow
		if found, ok := mirrored[issue.Key]; ok {
			row = &found
		}
		shown := record.StopShownStatus(issue, row)
		if shown == record.DoneStatus {
			reaches[issue.Key] = stopShownDone
			continue
		}
		observed := issue
		observed.DispatchStatus = shown
		if parkedHere(observed) {
			through, err := e.parkedIntermediate(ctx, tx, issue)
			if err != nil {
				return nil, err
			}
			if through {
				reaches[issue.Key] = stopDoesNotReach
				continue
			}
		}
		reaches[issue.Key] = stopReachesIssue
	}
	return reaches, nil
}

func parkedHere(issue record.Issue) bool {
	if issue.Phase != phase.Done {
		return false
	}
	if issue.Status != record.DoneStatus {
		return record.OutOfWorkflow(issue.Status)
	}
	return issue.DispatchStatus != "" && issue.DispatchStatus != record.DoneStatus && record.OutOfWorkflow(issue.DispatchStatus)
}

func (e *Engine) parkedIntermediate(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	roots, err := e.store.RootsBeneath(ctx, tx, issue.Project, issue.Key)
	if err != nil || len(roots) > 0 {
		return len(roots) > 0, err
	}
	members, err := e.treeMembers(ctx, tx, issue)
	return len(record.Beneath(issue, members)) > 0, err
}

// stopEligibleForRelease says whether a stop marks and releases an issue it reaches: one no other
// stop holds, or one task custody marked earlier in this fact (WithTaskStopMarks).
func stopEligibleForRelease(ctx context.Context, issue record.Issue, reaches map[string]stopReach) bool {
	return reaches[issue.Key] == stopReachesIssue && stopNeedsRelease(ctx, issue)
}

// fenceStop claims a stop that knows By's own sequence on one issue it reaches. The pair (By,
// BySeq) is the one Dispatch's notice of the stop carries to each open descendant of By, so of the
// local walk, that notice and a replay of either, whichever comes after the first finds the claim
// and leaves the issue as it stands, also after the issue's own todo resumed it, unless the notice
// stands after the todo that started a root (noticeEndsReadmission). It answers false where the
// claim already stands. A stop with no sequence claims nothing and reaches each issue:
// ClaimStopSeen refuses a sequence of zero or less.
func (e *Engine) fenceStop(ctx context.Context, tx pgx.Tx, key string, in record.StopInput) (bool, error) {
	if in.BySeq <= 0 {
		return true, nil
	}
	claimed, err := e.store.ClaimStopSeen(ctx, tx, key, in.By, in.BySeq, e.now())
	if err != nil || claimed {
		return claimed, err
	}
	e.logOnCommit(ctx, "workflow: this stop already reached the issue, so it leaves the issue as it stands",
		"issue", key, "named", in.Issue, "by", in.By, "bySeq", in.BySeq, "cause", string(in.Cause))
	return false, nil
}

// fenceStops claims the stop on each reached issue, and answers the ones whose claim it won and that
// it releases (stopNeedsRelease): the open ones it marks and releases. A held issue is claimed too,
// so a replay of this stop after the issue's own todo does not take it again. It also answers the
// issues whose claim already stood, and those that joined the tree after the stop (stopJoinedKeys).
func (e *Engine) fenceStops(ctx context.Context, tx pgx.Tx, in record.StopInput, reached []record.Issue) ([]record.Issue, map[string]bool, error) {
	reached = stopLeavesJoined(ctx, in.Issue, reached)
	open := make([]record.Issue, 0, len(reached))
	fenced := stopJoinedKeys(ctx, in.Issue)
	for _, issue := range reached {
		won, err := e.fenceStop(ctx, tx, issue.Key, in)
		if err != nil {
			return nil, nil, err
		}
		if !won {
			fenced[issue.Key] = true
		} else if stopNeedsRelease(ctx, issue) {
			open = append(open, issue)
		}
	}
	return open, fenced, nil
}

func (e *Engine) unfinishedHandOvers(ctx context.Context, tx pgx.Tx, root record.Issue, members []record.Issue) ([]record.Issue, error) {
	done := root.Status == "done"
	var handed []record.Issue
	for _, member := range members {
		if member.Key == root.Key || record.OutOfWorkflow(member.Status) || member.StoppedBy != "" {
			continue
		}
		if !done {
			if member.Phase == phase.Held {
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

func (e *Engine) mergeToLand(ctx context.Context, tx pgx.Tx, member record.Issue) (bool, error) {
	rows, err := e.store.MergeRunPullRequestRows(ctx, tx, member.Key)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	stored, err := e.store.Plan(ctx, tx, member.Key, member.Generation)
	if err != nil || stored == nil && !awaitsMerge(member) {
		return false, err
	}
	merged := false
	for i := range rows {
		pr := &rows[i]
		if e.LeftBehind(&member, pr) || e.followedMerge(member, pr) {
			continue
		}
		if stored != nil {
			if owner, owned := stored.TaskOfBranch(member, pr.Repo, pr.Branch); owned && owner != pr.Task {
				continue
			}
			s, ok := scopeOn(member, stored, pr.Task)
			if !ok || s.at() != phase.Merging && (member.Phase != phase.Held || !s.awaitsMerge()) {
				continue
			}
		}
		if pr.State == record.PullRequestOpen {
			return true, nil
		}
		merged = merged || record.IssueMerged(pr)
	}
	if merged {
		holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, member.Key)
		return len(holds) > 0, err
	}
	return false, nil
}

func (e *Engine) handOver(ctx context.Context, tx pgx.Tx, root, child record.Issue) error {
	if err := e.store.PutHandover(ctx, tx, record.Handover{Issue: child.Key, Tree: root.Tree, Generation: root.Generation}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a finished root hands its unfinished child to Legion", "issue", child.Key, "tree", root.Key,
		"phase", child.Phase, "status", child.Status)
	return e.enqueue(ctx, tx, child.Key, record.HandOverStatusWrite("todo", child.Status, root.Tree, root.Generation))
}

type treeStop struct {
	root    record.Issue
	reached bool
	members []record.Issue
	fenced  map[string]bool
}

// ApplyStop records the original issue as the source for all reached issues.
// The caller owns the named issue's status and phase, which a verification park keeps. Where the
// stop knows its source's sequence, the caller has claimed it on the named issue, and ApplyStop
// claims it on each issue beneath that it marks or releases, skipping each whose claim stands. It
// answers those skipped members of the issue's own tree, for the caller's leave.
func (e *Engine) ApplyStop(ctx context.Context, tx pgx.Tx, issue record.Issue, in record.StopInput) (map[string]bool, error) {
	marked, fenced, err := e.applyStop(ctx, tx, issue, in)
	if err != nil {
		return nil, err
	}
	e.logOnCommit(ctx, "workflow: a stop reached an issue", "issue", in.Issue, "by", in.By,
		"cause", string(in.Cause), "stopped", len(marked))
	return fenced, nil
}

func (e *Engine) applyStop(ctx context.Context, tx pgx.Tx, issue record.Issue, in record.StopInput) ([]string, map[string]bool, error) {
	status := in.LeaveStatus
	if status == "" {
		status = labelRemovedLeave
		if in.Cause != record.StopLabelRemoved {
			status = issue.Status
			if !stopsWork(status) {
				status = "backlog"
			}
		}
	}
	root, reached := issue, []record.Issue(nil)
	if !in.Alone {
		var err error
		if root, reached, err = e.openStopMembers(ctx, tx, issue); err != nil {
			return nil, nil, err
		}
	}
	members, fenced, err := e.fenceStops(ctx, tx, in, reached)
	if err != nil {
		return nil, nil, err
	}
	var roots []record.Issue
	if !in.Alone {
		if roots, err = e.store.RootsBeneath(ctx, tx, issue.Project, issue.Key); err != nil {
			return nil, nil, err
		}
	}
	roots = slices.DeleteFunc(roots, func(below record.Issue) bool { return below.Tree == issue.Tree })
	trees, below, err := e.treeStops(ctx, tx, roots, in)
	if err != nil {
		return nil, nil, err
	}
	keys := make([]string, 0, 1+len(members)+len(below))
	if !in.SparesIssue {
		keys = append(keys, in.Issue)
	}
	for _, member := range members {
		keys = append(keys, member.Key)
	}
	marked, err := e.store.MarkStoppedBy(ctx, tx, append(keys, below...), in.By, in.Actor)
	if err != nil {
		return nil, nil, err
	}
	if in.By == in.Issue && in.BySeq > 0 {
		if _, err := e.store.HoldStopSeq(ctx, tx, in.Issue, in.By, in.BySeq); err != nil {
			return nil, nil, err
		}
	}
	if in.LeaveStatus == "" && stopNeedsRelease(ctx, issue) {
		request := record.SuperviseRequest{Op: "end_session", CutsTurn: true, Release: true, Reason: leftReason(in.By, status)}
		if err := e.superviseIssueClaims(ctx, tx, issue, request, true); err != nil {
			return nil, nil, err
		}
	}
	if err := e.stopMembers(ctx, tx, root, members, status, in.By); err != nil {
		return nil, nil, err
	}
	return marked, fenced, e.stopTrees(ctx, tx, trees, status, in.By)
}

// treeStops answers the separate trees beneath a stop's issue that it reaches and the keys it marks
// there. A root the stop reaches, held by another stop or not, takes the claim. Where the claim already
// stands, the root can have taken this stop from its own notice, which reaches that root alone
// (stopReached). The stop then leaves the root as it stands and releases only the issues beneath it
// that task custody marked for it in this fact (WithTaskStopMarks): their own notices find them held
// and end nothing. An unmarked one takes the stop from its own notice. A root the stop leaves as it
// stands (stopJoinedKeys) takes no claim and no mark, and the stop still goes into its tree: an issue
// beneath it can have stood there, open, when the stop was made.
func (e *Engine) treeStops(ctx context.Context, tx pgx.Tx, roots []record.Issue, in record.StopInput) ([]treeStop, []string, error) {
	reaches, err := e.walkReaches(ctx, tx, roots...)
	if err != nil {
		return nil, nil, err
	}
	joined := stopJoinedKeys(ctx, in.Issue)
	for _, below := range roots {
		if joined[below.Key] {
			reaches[below.Key] = stopDoesNotReach
		}
	}
	trees := make([]treeStop, 0, len(roots))
	var keys []string
	for _, below := range roots {
		taken := false
		if reaches[below.Key] == stopReachesIssue {
			won, err := e.fenceStop(ctx, tx, below.Key, in)
			if err != nil {
				return nil, nil, err
			}
			if !won {
				taken, reaches[below.Key] = true, stopDoesNotReach
			}
		}
		_, reachedMembers, err := e.openStopMembers(ctx, tx, below)
		if err != nil {
			return nil, nil, err
		}
		if taken {
			reachedMembers = slices.DeleteFunc(reachedMembers, func(member record.Issue) bool { return !taskStopMarked(ctx, member.Key) })
		}
		open, fenced, err := e.fenceStops(ctx, tx, in, reachedMembers)
		if err != nil {
			return nil, nil, err
		}
		reached := stopEligibleForRelease(ctx, below, reaches)
		trees = append(trees, treeStop{root: below, reached: reached, members: open, fenced: fenced})
		if reached {
			keys = append(keys, below.Key)
		}
		for _, member := range open {
			keys = append(keys, member.Key)
		}
	}
	return trees, keys, nil
}

func (e *Engine) stopTrees(ctx context.Context, tx pgx.Tx, trees []treeStop, status, by string) error {
	for _, tree := range trees {
		if err := e.stopMembers(ctx, tx, tree.root, tree.members, status, by); err != nil {
			return err
		}
		if !tree.reached {
			continue
		}
		if !tree.root.Lingers() && tree.root.Phase != phase.Done {
			fenced, err := e.spareProvenRuns(ctx, tx, tree.root, tree.fenced)
			if err != nil {
				return err
			}
			if err := e.leaveCutting(ctx, tx, tree.root, status, by, true, true, fenced); err != nil {
				return err
			}
		} else if err := e.stopMembers(ctx, tx, tree.root, []record.Issue{tree.root}, status, by); err != nil {
			return err
		}
	}
	return nil
}

type stopNoticeHistoryKey struct{}

type stopNoticeHistory struct {
	issue string
	seq   int64
	after int64
}

// WithStopNoticeHistory records that no move that could start the recipient waits before this notice:
// the issue worker found none through the event before it, starting at the record's cursor, or the
// recipient is a root that Dispatch shows without its legion label.
func WithStopNoticeHistory(ctx context.Context, notice intake.StopReached, after int64) context.Context {
	history := stopNoticeHistory{issue: notice.Issue, seq: notice.Seq, after: after}
	return context.WithValue(ctx, stopNoticeHistoryKey{}, history)
}

func (e *Engine) stopReached(ctx context.Context, tx pgx.Tx, fact intake.StopReached) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		e.logOnCommit(ctx, "workflow: a stop names an issue this project does not record",
			"issue", fact.Issue, "by", fact.By, "cause", string(fact.Cause))
		return intake.Result{}, nil
	}
	if fact.OlderThan(issue.ReadmittedSeq) {
		e.logOnCommit(ctx, "workflow: a stop is older than the start of its issue, which committed while the stop waited; it applies nothing",
			"issue", fact.Issue, "by", fact.By, "bySeq", fact.BySeq, "seq", fact.Seq, "started", issue.ReadmittedSeq)
		return intake.Result{}, nil
	}
	if parkedHere(*issue) {
		if through, err := e.parkedIntermediate(ctx, tx, *issue); err != nil || through {
			return intake.Result{}, err
		}
	}
	held := issue.StoppedBy != ""
	reaches, err := e.stopReaches(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	if reach := reaches[issue.Key]; reach != stopReachesIssue {
		history, checked := ctx.Value(stopNoticeHistoryKey{}).(stopNoticeHistory)
		checked = checked && history.issue == fact.Issue && history.seq == fact.Seq && issue.LastDispatchSeq >= history.after
		closed := ClosedHere(*issue) && issue.Behind(fact.Seq)
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			closed = issue.Phase == phase.Done && issue.Status == record.DoneStatus
		}
		return intake.Result{Unspent: reach == stopShownDone && !held && closed && !checked}, nil
	}
	if fact.BySeq <= 0 {
		return intake.Result{}, unsequencedStop(fact)
	}
	claimed, err := e.claimStop(ctx, tx, fact, fact.Issue)
	if err != nil || !claimed && !noticeEndsReadmission(*issue, fact) {
		return intake.Result{}, err
	}
	if held {
		e.logOnCommit(ctx, "workflow: a stop of another project's issue reached one that a stop already holds; it keeps that stop",
			"issue", fact.Issue, "by", fact.By, "bySeq", fact.BySeq, "heldBy", issue.StoppedBy, "cause", string(fact.Cause))
		return intake.Result{}, nil
	}
	in := record.StopInput{Issue: fact.Issue, By: fact.By, Cause: fact.Cause, BySeq: fact.BySeq, Alone: true}
	if issue.Phase == phase.Done {
		_, err := e.ApplyStop(ctx, tx, *issue, in)
		return intake.Result{}, err
	}
	return intake.Result{}, e.stopLeaving(ctx, tx, *issue, receivedLeave(fact.Cause), fact.By, in)
}

// noticeEndsReadmission says a stop that already holds the claim of a root must still end its run. The
// local walk of the stop claims it at the source's own sequence, also where the root stood at an
// earlier stop, and only the notice's own sequence tells that the stop came after the todo that has
// started the root since.
func noticeEndsReadmission(issue record.Issue, fact intake.StopReached) bool {
	return issue.StoppedBy == "" && claim.IsTreeRoot(issue.Key, issue.Tree) && issue.ReadmittedSeq > 0 && fact.Seq > issue.ReadmittedSeq
}

func (e *Engine) claimStop(ctx context.Context, tx pgx.Tx, fact intake.StopReached, key string) (bool, error) {
	claimed, err := e.store.ClaimStopSeen(ctx, tx, key, fact.By, fact.BySeq, e.now())
	if err != nil || claimed {
		return claimed, err
	}
	e.logOnCommit(ctx, "workflow: a stop of another project's issue already reached this one",
		"issue", key, "named", fact.Issue, "by", fact.By, "bySeq", fact.BySeq, "cause", string(fact.Cause))
	return false, nil
}

func unsequencedStop(fact intake.StopReached) error {
	return fmt.Errorf("the stop of %s by %s carries no Dispatch sequence of %s's own event", fact.Issue, fact.By, fact.By)
}

func receivedLeave(cause record.StopCause) string {
	if cause == record.StopLabelRemoved {
		return labelRemovedLeave
	}
	return "backlog"
}

func (e *Engine) lingerExpired(ctx context.Context, tx pgx.Tx, fact intake.LingerExpired) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation || !issue.Lingers() {
		return intake.Result{}, err
	}
	if fact.RetrosEnded != nil && record.Lingering(*issue, e.now()) {
		return e.endArchitectAfterRetros(ctx, tx, *issue, *fact.RetrosEnded)
	}
	open, err := e.store.OpenProductionChecksOfTree(ctx, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	for i := range open {
		e.logOnCommit(ctx, "workflow: the tree's close closes an open production check as not run; the check held nothing", "tree", issue.Key,
			"issue", open[i].Issue, "mergeCommit", open[i].MergeSHA, "look", open[i].Looks)
		if err := e.markCheckClosed(ctx, tx, &open[i], record.CheckNotRun, ""); err != nil {
			return intake.Result{}, err
		}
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
	spared, err := e.store.SparedThroughLinger(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	var closing, stays []record.Issue
	var kept []string
	running := map[string]bool{}
	for _, member := range members {
		if leftRunning(spared, member) {
			running[member.Key] = true
			continue
		}
		stays = append(stays, member)
		if slices.ContainsFunc(retros, func(retro record.RunRetro) bool { return retro.Issue == member.Key }) {
			kept = append(kept, member.Key)
			continue
		}
		closing = append(closing, member)
	}
	if err := e.closeTreeRows(ctx, tx, *issue, closing); err != nil {
		return intake.Result{}, err
	}
	closed := []any{"tree", issue.Key, "generation", issue.Generation, "issues", len(members)}
	if len(kept) > 0 {
		closed = append(closed, "retrosOpen", kept)
	}
	e.logOnCommit(ctx, "workflow: linger closed the tree", closed...)
	handed, err := e.unfinishedHandOvers(ctx, tx, *issue, stays)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.closeLinger(ctx, issue.Tree); err != nil {
		return intake.Result{}, err
	}
	if err := e.endTreeFlowRuns(ctx, tx, *issue, "linger-closed", running); err != nil {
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

func leftRunning(spared map[string]bool, member record.Issue) bool {
	return spared[member.Key] && member.StoppedBy == "" && record.InWorkflow(member)
}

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

func (e *Engine) keptDecisionOfAClosedTree(ctx context.Context, root, ref, issue, where string, goesWithAChild map[string]bool) {
	if goesWithAChild[issue] {
		e.logOnCommit(ctx, "workflow: the tree closed owing a person's decision; it goes to the architect of the child this close handed to Legion",
			"ref", ref, "root", root, "issue", issue, "where", where)
		return
	}
	e.warnOnCommit(ctx, "workflow: the tree closed while it still owed a person's decision to an architect; no architect will be told of it",
		"ref", ref, "root", root, "issue", issue, "where", where)
}

func (e *Engine) snapshotNames(issue record.Issue, repo string, number int) bool {
	if !issue.Merge.Merged() || issue.Merge.Number != number {
		return false
	}
	named := cmp.Or(issue.Merge.Repo, issue.GitHubRepo, issue.Repo)
	return named == "" || e.sameRepository(named, repo)
}

func (e *Engine) followedMerge(issue record.Issue, pr *record.PullRequest) bool {
	return pr.State == record.PullRequestMerged && pr.Number == issue.NextChangeFollows &&
		e.sameRepository(pr.Repo, issue.NextChangeFollowsRepo)
}
