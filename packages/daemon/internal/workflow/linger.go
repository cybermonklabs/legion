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
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// leave takes an issue out of the workflow. It names no authority, so it holds nothing beneath the
// issue: a caller whose mover is a person or the project's controller says so with leaveHolding.
func (e *Engine) leave(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string) error {
	return e.leaveCutting(ctx, tx, issue, status, by, true, "")
}

// leaveHolding is leave where the caller knows whether this leave's writer is one whose move holds
// what the leave reaches. R36 gives those writers: only a person or the project's controller can
// remove the label, and Dispatch refuses the rest with 403. A leave from any other mover is an
// internal park, which keeps the runs beneath the issue for its return, as a release for want of a
// slot does. seq is the Dispatch sequence of the issue's own event that made the stop, zero where
// the caller does not know it (see record.StopInput.BySeq).
func (e *Engine) leaveHolding(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string, holds bool, seq int64) error {
	if !holds || !stopsWork(status) {
		return e.leave(ctx, tx, issue, status, by)
	}
	cause := record.StopBacklog
	if status == labelRemovedLeave {
		cause = record.StopLabelRemoved
	}
	in := record.StopInput{Issue: issue.Key, By: issue.Key, Cause: cause, BySeq: seq}
	if won, err := e.fenceStop(ctx, tx, issue.Key, in); err != nil || !won {
		return err
	}
	return e.stopLeaving(ctx, tx, issue, status, by, in)
}

func (e *Engine) stopLeaving(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string, in record.StopInput) error {
	in.LeaveStatus = status
	if err := e.ApplyStop(ctx, tx, issue, in); err != nil {
		return err
	}
	return e.leaveCutting(ctx, tx, issue, status, by, true, in.By)
}

func (e *Engine) leaveCutting(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string, cutsTurn bool, stopBy string) error {
	if err := e.leaveSteps(ctx, tx, issue, status, by, cutsTurn, stopBy); err != nil {
		return err
	}
	return e.dropUnreadRows(ctx, tx, issue.Key, status)
}

func (e *Engine) leaveSteps(ctx context.Context, tx pgx.Tx, issue record.Issue, status, by string, cutsTurn bool, stopBy string) error {
	e.logOnCommit(ctx, "workflow: issue left the workflow", "issue", issue.Key, "tree", issue.Tree, "status", status)
	if claim.IsTreeRoot(issue.Key, issue.Tree) && status != "done" {
		if err := e.store.EndTreeFlowRuns(ctx, tx, issue, e.now(), status); err != nil {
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
	if err := e.clearForwardReads(ctx, tx, issue.Key, nil); err != nil {
		return err
	}
	if err := e.closeCheckOfARunThatLeft(ctx, tx, issue, status); err != nil {
		return err
	}
	if stopBy == "" && record.VerificationParked(issue) {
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
		if err := e.beginLinger(ctx, tx, issue, status, plan, by, cutsTurn, stopBy); err != nil {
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
		if err := e.openRetroAfterClose(ctx, tx, issue, plan, pr); err != nil {
			return err
		}
		merges, _, err := e.mergesOfRun(ctx, tx, issue, "the leave")
		if err != nil {
			return err
		}
		return e.openChecksIfMerged(ctx, tx, issue, merges, false)
	}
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
	if issue.Phase != phase.Done {
		if err := e.endTaskWithLeave(ctx, tx, &issue, status); err != nil {
			return err
		}
	}
	pr, err := e.store.MergeRunPullRequestRow(ctx, tx, issue.Key)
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
	podFree := len(retro) == 0
	var checking claim.Token
	if len(merges) > 0 && e.checkRole() != "" {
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
			for _, pr := range merges {
				merge := e.mergeOf(issue, *pr)
				podFree = podFree && slices.ContainsFunc(checks, func(check record.ProductionCheck) bool {
					return e.checkStands(issue, check, merge)
				})
			}
		}
	}
	if stopBy == "" && status != "done" && e.checkRole() != "" {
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
	if err := e.endClaims(ctx, tx, issue, op, cutsTurn && status != record.DoneStatus,
		claimEndFor(stopsWork(status) && op == "end_session", stopBy != ""), leftReason(issue.Key, status), spared...); err != nil {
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
	if podFree {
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
	if err := e.openRetroAfterClose(ctx, tx, issue, plan, pr); err != nil {
		return err
	}
	if len(merges) == 0 {
		return nil
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return err
	}
	return e.openChecksIfMerged(ctx, tx, issue, merges, lingers)
}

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
	return e.dropUnwaitedBasisSeeds(ctx, tx, key)
}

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
	return e.leaveCutting(ctx, tx, root, root.Status, "Legion's admission", !root.HandedOver, "")
}

func (e *Engine) mergesOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, reader string) ([]*record.PullRequest, *record.PullRequest, error) {
	own, err := e.store.MergePullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	return e.mergesOfRunWithOwn(ctx, tx, issue, own, reader)
}

func (e *Engine) mergesOfRunWithOwn(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest, reader string) ([]*record.PullRequest, *record.PullRequest, error) {
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, nil, err
	}
	snapshot := e.snapshotRow(issue, own, set)
	var merges []*record.PullRequest
	if own != nil && own.State == record.PullRequestMerged && ownMergeOfRun(own, issue, run) {
		merges = append(merges, own)
	}
	for at := range set {
		pr := &set[at]
		otherTask := pr.Task != "" && (own == nil || pr.Task != own.Task)
		if pr.State != record.PullRequestMerged || otherTask || own != nil && e.samePullRequest(*own, *pr) ||
			!madeInRun(pr, false, issue, run) {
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
		return own || !closableAtPhase(issue.Phase)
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

func (e *Engine) openChecksIfMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, merges []*record.PullRequest, wake bool) error {
	for _, pr := range merges {
		if err := e.openCheck(ctx, tx, issue, e.mergeOf(issue, *pr), wake); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) closeCheckOfARunThatLeft(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) error {
	checks, err := e.earlierRunsOpenChecks(ctx, tx, issue)
	if err != nil || len(checks) == 0 {
		return err
	}
	var opened []record.Merge
	if status == record.DoneStatus {
		merges, _, err := e.mergesOfRun(ctx, tx, issue, "the leave")
		if err != nil {
			return err
		}
		for _, pr := range merges {
			opened = append(opened, e.mergeOf(issue, *pr))
		}
	}
	for _, check := range checks {
		if slices.ContainsFunc(opened, func(merge record.Merge) bool { return !e.checksMerge(check, merge) }) {
			continue
		}
		e.logOnCommit(ctx, "workflow: production check of a run that left with no merge closes as not run", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "status", status, "generation", issue.Generation, "openedGeneration", check.OpenedGeneration)
		if err := e.markCheckClosed(ctx, tx, &check, record.CheckNotRun, ""); err != nil {
			return err
		}
	}
	return nil
}

type judgedMerge struct {
	moved bool
	holds []heldLink
	waits bool
}

func (e *Engine) judgeMergeWait(ctx context.Context, tx pgx.Tx, key string, applied *record.PullRequest, why string) (judgedMerge, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return judgedMerge{}, err
	}
	if issue.Phase == phase.Verifying {
		return e.judgeVerifyingSet(ctx, tx, *issue, applied, why)
	}
	if !awaitsMerge(*issue) {
		return judgedMerge{}, nil
	}
	return e.closeAwaitingMerge(ctx, tx, *issue, applied, why)
}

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
			changed, err := e.keepMergeOfRun(ctx, tx, &issue, *merge, false)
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

func (e *Engine) closeAwaitingMerge(ctx context.Context, tx pgx.Tx, merged record.Issue, applied *record.PullRequest, why string) (judgedMerge, error) {
	pr, err := e.store.MergeRunPullRequestRow(ctx, tx, merged.Key)
	if err != nil {
		return judgedMerge{}, err
	}
	var s TaskScope
	switch {
	case pr == nil:
		s, pr, err = e.linkedMergeWithoutOwn(ctx, tx, merged, applied)
	case record.IssueMerged(pr):
		s, err = pullRequestScope(ctx, e.store, tx, merged, *pr)
	default:
		return judgedMerge{}, nil
	}
	if err != nil || pr == nil {
		return judgedMerge{}, err
	}
	holds, err := e.closeMerged(ctx, tx, s, pr, applied)
	if err != nil || len(holds) > 0 {
		return judgedMerge{holds: holds}, err
	}
	now, err := e.store.Issue(ctx, tx, merged.Key)
	if err != nil {
		return judgedMerge{}, err
	}
	if now == nil || !awaitsMerge(*now) {
		e.logOnCommit(ctx, "workflow: a merge in hand moves its issue on where the wait of its merge is judged again",
			"issue", merged.Key, "pullRequest", prName(pr.Repo, pr.Number), "why", why)
		return judgedMerge{moved: true}, nil
	}
	waits, err := e.awaitsBoot(ctx, tx)
	return judgedMerge{waits: waits}, err
}

func (e *Engine) linkedMergeWithoutOwn(ctx context.Context, tx pgx.Tx, issue record.Issue, applied *record.PullRequest) (TaskScope, *record.PullRequest, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return TaskScope{}, nil, err
	}
	task, merges := stored.MergingTask()
	if !merges {
		return TaskScope{}, nil, nil
	}
	row, _ := stored.TaskOf(task)
	s := scopeOfTask(issue, stored, row, task)
	pr, err := e.linkedMergeOfTask(ctx, tx, s, applied, false)
	if err != nil || pr == nil {
		return TaskScope{}, nil, err
	}
	s, err = scopeWithRun(ctx, e.store, tx, s)
	return s, pr, err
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

func (e *Engine) beginLinger(ctx context.Context, tx pgx.Tx, root record.Issue, status string, plan retroClosePlan, by string, cutsTurn bool, stopBy string) error {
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
	if plan.kind != retroCloseNone {
		spared[root.Key] = spareClaim(spared[root.Key], plan.agent)
	}
	rootRetros := slices.Clone(spared[root.Key])
	root.LingerUntil = &until
	if err := e.endTaskWithLeave(ctx, tx, &root, status); err != nil {
		return err
	}
	stops := stopsWork(status)
	for _, member := range members {
		if stopBy != "" && member.Key != root.Key && member.StoppedBy != "" {
			continue
		}
		if !record.RunsAgain(member) && (stopBy == "" || member.Phase == phase.Done) {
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
		// ApplyStop has already released the reached members. Linger can still release
		// claims outside that set, but only the root's own release here records the stop.
		mode := claimEndFor(stops, stopBy != "" && member.Key == root.Key)
		if err := e.endClaims(ctx, tx, member, "end_session", cutsTurn, mode,
			fmt.Sprintf("the tree of %s lingers", root.Key), spared[member.Key]...); err != nil {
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
	if err := e.enqueueAt(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation}, until); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: tree lingers", "tree", root.Key, "generation", root.Generation, "until", until)
	return nil
}

// leaveStoppedMember ends the run and the task of a member its root's stop reaches. The release of
// the member's agents is the caller's, which walks every member; this leaves only the ones a stop
// holds, so a member the tree merely parks keeps its phase for the root's return.
func (e *Engine) leaveStoppedMember(ctx context.Context, tx pgx.Tx, member record.Issue, status string) error {
	if err := e.store.EndFlowRun(ctx, tx, member, e.now(), status); err != nil {
		return err
	}
	return e.endTaskWithLeave(ctx, tx, &member, status)
}

// stopReaches answers which of the issues a stop may mark it reaches: each Dispatch shows at a status
// but done, by the newest Dispatch observation of it, the blockers mirror's row or the issue's own,
// read in the stop's transaction. The local walk and a received stop both decide by it.
func (e *Engine) stopReaches(ctx context.Context, tx pgx.Tx, issues ...record.Issue) (map[string]bool, error) {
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
	reaches := make(map[string]bool, len(issues))
	for _, issue := range issues {
		var row *record.DispatchIssueRow
		if found, ok := mirrored[issue.Key]; ok {
			row = &found
		}
		reaches[issue.Key] = record.StopShownStatus(issue, row) != record.DoneStatus
	}
	return reaches, nil
}

func (e *Engine) stopMembers(ctx context.Context, tx pgx.Tx, root record.Issue, members []record.Issue, status, stopBy string) error {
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
	for _, member := range members {
		if member.Phase != phase.Done {
			if err := e.leaveStoppedMember(ctx, tx, member, status); err != nil {
				return err
			}
		}
		if err := e.endClaims(ctx, tx, member, "end_session", true, stopClaimStarts,
			leftReason(stopBy, status), spared[member.Key]...); err != nil {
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

// openStopMembers answers the tree root of issue and the members beneath issue a stop reaches, those
// Dispatch shows open, each also when another stop already holds it.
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
	reaches, err := e.stopReaches(ctx, tx, beneath...)
	if err != nil {
		return record.Issue{}, nil, err
	}
	return root, slices.DeleteFunc(beneath, func(member record.Issue) bool { return !reaches[member.Key] }), nil
}

// fenceStop claims a stop that knows By's own sequence on one issue it reaches. The pair (By,
// BySeq) is the one Dispatch's notice of the stop carries to each open descendant of By, so of the
// local walk, that notice and a replay of either, whichever comes after the first finds the claim
// and leaves the issue as it stands, also after the issue's own todo resumed it. It answers false
// where the claim already stands. A stop with no sequence claims nothing and reaches each issue:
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

// fenceStops claims the stop on each reached issue, and answers the ones whose claim it won, those
// not held by another stop first: the open ones it marks and releases. A held issue is claimed too,
// so a replay of this stop after the issue's own todo does not take it again.
func (e *Engine) fenceStops(ctx context.Context, tx pgx.Tx, in record.StopInput, reached []record.Issue) ([]record.Issue, error) {
	open := make([]record.Issue, 0, len(reached))
	for _, issue := range reached {
		won, err := e.fenceStop(ctx, tx, issue.Key, in)
		if err != nil {
			return nil, err
		}
		if won && issue.StoppedBy == "" {
			open = append(open, issue)
		}
	}
	return open, nil
}

// unfinishedHandOvers answers which members a root's linger end hands over as roots of their own.
// A member a stop holds is not among them: the stop is what decides when it runs again, and a
// hand-over here would start it against that stop under a tree of its own.
func (e *Engine) unfinishedHandOvers(ctx context.Context, tx pgx.Tx, root record.Issue, members []record.Issue) ([]record.Issue, error) {
	done := root.Status == "done"
	var handed []record.Issue
	for _, member := range members {
		if member.Key == root.Key || record.OutOfWorkflow(member.Status) || member.StoppedBy != "" {
			continue
		}
		if !done {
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

func (e *Engine) mergeToLand(ctx context.Context, tx pgx.Tx, member record.Issue) (bool, error) {
	pr, err := e.store.MergeRunPullRequestRow(ctx, tx, member.Key)
	if err != nil || pr == nil {
		return false, err
	}
	switch pr.State {
	case record.PullRequestOpen:
		return true, nil
	case record.PullRequestMerged:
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
}

// ApplyStop marks the entire reached set with the original issue key. The caller owns the
// status and phase of the named issue: a verification park releases it without leaving. Where the
// stop knows its source's sequence, the caller has claimed it on the named issue, and ApplyStop
// claims it on each issue beneath that it marks or releases, skipping each whose claim stands.
func (e *Engine) ApplyStop(ctx context.Context, tx pgx.Tx, issue record.Issue, in record.StopInput) error {
	marked, err := e.applyStop(ctx, tx, issue, in)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a stop reached an issue", "issue", in.Issue, "by", in.By,
		"cause", string(in.Cause), "stopped", marked)
	return nil
}

func (e *Engine) applyStop(ctx context.Context, tx pgx.Tx, issue record.Issue, in record.StopInput) (int64, error) {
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
	root, reached, err := e.openStopMembers(ctx, tx, issue)
	if err != nil {
		return 0, err
	}
	members, err := e.fenceStops(ctx, tx, in, reached)
	if err != nil {
		return 0, err
	}
	roots, err := e.store.RootsBeneath(ctx, tx, issue.Project, issue.Key)
	if err != nil {
		return 0, err
	}
	roots = slices.DeleteFunc(roots, func(below record.Issue) bool { return below.Tree == issue.Tree })
	trees, below, err := e.treeStops(ctx, tx, roots, in)
	if err != nil {
		return 0, err
	}
	keys := make([]string, 1, 1+len(members)+len(below))
	keys[0] = in.Issue
	for _, member := range members {
		keys = append(keys, member.Key)
	}
	marked, err := e.store.MarkStopped(ctx, tx, append(keys, below...), in.By)
	if err != nil {
		return 0, err
	}
	if in.LeaveStatus == "" && issue.StoppedBy == "" {
		if err := e.endClaims(ctx, tx, issue, "end_session", true, stopClaimStarts, leftReason(in.By, status)); err != nil {
			return 0, err
		}
	}
	if err := e.stopMembers(ctx, tx, root, members, status, in.By); err != nil {
		return 0, err
	}
	return marked, e.stopTrees(ctx, tx, trees, status, in.By)
}

// treeStops answers the separate trees beneath a stop's issue that it reaches and the keys it marks
// there. A root the stop reaches, held by another stop or not, takes the claim, and the stop goes
// into its tree only on a won claim: a lost one means this stop already reached that tree.
func (e *Engine) treeStops(ctx context.Context, tx pgx.Tx, roots []record.Issue, in record.StopInput) ([]treeStop, []string, error) {
	reaches, err := e.stopReaches(ctx, tx, roots...)
	if err != nil {
		return nil, nil, err
	}
	trees := make([]treeStop, 0, len(roots))
	var keys []string
	for _, below := range roots {
		if reaches[below.Key] {
			won, err := e.fenceStop(ctx, tx, below.Key, in)
			if err != nil {
				return nil, nil, err
			}
			if !won {
				continue
			}
		}
		_, reachedMembers, err := e.openStopMembers(ctx, tx, below)
		if err != nil {
			return nil, nil, err
		}
		open, err := e.fenceStops(ctx, tx, in, reachedMembers)
		if err != nil {
			return nil, nil, err
		}
		reached := below.StoppedBy == "" && reaches[below.Key]
		trees = append(trees, treeStop{root: below, reached: reached, members: open})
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
			if err := e.leaveCutting(ctx, tx, tree.root, status, by, true, by); err != nil {
				return err
			}
		} else if err := e.stopMembers(ctx, tx, tree.root, []record.Issue{tree.root}, status, by); err != nil {
			return err
		}
	}
	return nil
}

// Unlike a verification park, this stop also leaves the issue's run.
func (e *Engine) stopReached(ctx context.Context, tx pgx.Tx, fact intake.StopReached) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		return intake.Result{}, e.stopBeneathUnrecorded(ctx, tx, fact)
	}
	held := issue.StoppedBy != ""
	if !held {
		reaches, err := e.stopReaches(ctx, tx, *issue)
		if err != nil || !reaches[issue.Key] {
			return intake.Result{}, err
		}
	}
	if fact.BySeq <= 0 {
		return intake.Result{}, unsequencedStop(fact)
	}
	claimed, err := e.claimStop(ctx, tx, fact, fact.Issue)
	if err != nil || !claimed {
		return intake.Result{}, err
	}
	in := record.StopInput{Issue: fact.Issue, By: fact.By, Cause: fact.Cause, BySeq: fact.BySeq}
	if held {
		in.LeaveStatus = receivedLeave(fact.Cause)
		marked, err := e.applyStop(ctx, tx, *issue, in)
		if err != nil {
			return intake.Result{}, err
		}
		e.logOnCommit(ctx, "workflow: a stop of another project's issue reached one that a stop already holds; it keeps that stop, and the stop reaches what runs beneath it",
			"issue", fact.Issue, "by", fact.By, "bySeq", fact.BySeq, "heldBy", issue.StoppedBy, "cause", string(fact.Cause), "stopped", marked)
		return intake.Result{}, nil
	}
	if issue.Phase == phase.Done && record.OutOfWorkflow(issue.Status) {
		return intake.Result{}, e.ApplyStop(ctx, tx, *issue, in)
	}
	return intake.Result{}, e.stopLeaving(ctx, tx, *issue, receivedLeave(fact.Cause), fact.By, in)
}

func (e *Engine) stopBeneathUnrecorded(ctx context.Context, tx pgx.Tx, fact intake.StopReached) error {
	roots, err := e.store.RootsBeneath(ctx, tx, e.cfg.Project, fact.Issue)
	if err != nil {
		return err
	}
	if len(roots) == 0 {
		e.logOnCommit(ctx, "workflow: a stop names an issue this project does not record",
			"issue", fact.Issue, "by", fact.By, "cause", string(fact.Cause))
		return nil
	}
	if fact.BySeq <= 0 {
		return unsequencedStop(fact)
	}
	in := record.StopInput{Issue: fact.Issue, By: fact.By, Cause: fact.Cause, BySeq: fact.BySeq}
	trees, keys, err := e.treeStops(ctx, tx, roots, in)
	if err != nil {
		return err
	}
	marked, err := e.store.MarkStopped(ctx, tx, keys, fact.By)
	if err != nil {
		return err
	}
	if err := e.stopTrees(ctx, tx, trees, receivedLeave(fact.Cause), fact.By); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a stop that names an issue this project does not record reached the trees beneath it",
		"issue", fact.Issue, "by", fact.By, "bySeq", fact.BySeq, "cause", string(fact.Cause), "roots", len(trees), "stopped", marked)
	return nil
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
	closed := []any{"tree", issue.Key, "generation", issue.Generation, "issues", len(members)}
	if len(kept) > 0 {
		closed = append(closed, "retrosOpen", kept)
	}
	e.logOnCommit(ctx, "workflow: linger closed the tree", closed...)
	handed, err := e.unfinishedHandOvers(ctx, tx, *issue, members)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.closeLinger(ctx, issue.Tree); err != nil {
		return intake.Result{}, err
	}
	if err := e.store.EndTreeFlowRuns(ctx, tx, *issue, e.now(), "linger-closed"); err != nil {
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
	e.warnOnCommit(ctx, "workflow: the tree closed while it still owed a person's decision to an architect; the controller already has its parked-decision notice",
		"ref", ref, "root", root, "issue", issue, "where", where)
}
