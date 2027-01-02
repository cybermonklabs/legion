package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func onlyTheStopIsMissed(local record.Issue, through int64) bool {
	return through == local.LastDispatchSeq+1
}

func recordsTheParentShown(snapshot dispatch.WorkflowSnapshot, local record.Issue) bool {
	if snapshot.Parent == nil || local.Parent == nil {
		return snapshot.Parent == nil && local.Parent == nil
	}
	return snapshot.Parent.Issue == *local.Parent
}

func (q *taskIssueQueue) takeOnlyMissedStopFromRead(ctx context.Context, snapshot dispatch.WorkflowSnapshot, local record.Issue,
	through, applied int64, scan *missedStopScan,
) (bool, error) {
	if applied != 0 || scan.parentNotice.Event > 0 && scan.parentNotice.Revision == through ||
		snapshot.Project != q.work.dispatchProject || !snapshot.Open || through != snapshot.Revision ||
		!onlyTheStopIsMissed(local, through) || !recordsTheParentShown(snapshot, local) ||
		!dispatch.Parked(snapshot.Status) && snapshot.Status != "triage" && (!local.HandedOver || snapshot.Labeled) {
		return false, nil
	}
	issue, err := q.work.dispatch.IssueRow(ctx, snapshot.Issue)
	if err != nil {
		return false, err
	}
	if issue.Key != snapshot.Issue || issue.LastSeq != snapshot.Revision || issue.Status != snapshot.Status || issue.HandedOver != snapshot.Labeled {
		return false, fmt.Errorf("Dispatch shows %s at revision %d with status %s, not as its workflow at revision %d with status %s; read it again",
			issue.Key, issue.LastSeq, issue.Status, snapshot.Revision, snapshot.Status)
	}
	stopped, err := q.takeStopFromRead(ctx, snapshot, intake.ObservedIssue(issue), scan)
	scan.stopped = scan.stopped || stopped
	return stopped, err
}

func (q *taskIssueQueue) takeStopFromRead(ctx context.Context, snapshot dispatch.WorkflowSnapshot, fact intake.DispatchIssue, scan *missedStopScan) (bool, error) {
	local, err := q.recordedForStop(ctx, snapshot.Issue)
	if err != nil || local == nil || !local.Behind(fact.Seq) {
		return false, err
	}
	change := intake.TaskIssueLifecycle{Parked: dispatch.Parked(snapshot.Status) || snapshot.Status == "triage",
		RemovedLabel: local.HandedOver && !snapshot.Labeled && !fact.HandedOver}
	if !taskLifecycleStops(snapshot, change) {
		return false, nil
	}
	change.Actor = record.StopActorDispatch
	if change.Parked {
		change.Actor = stopActorOfRead(snapshot, *local)
	}
	hint := intake.IssueHint{Issue: snapshot.Issue, Revision: fact.Seq, Kind: "issue.updated", Lifecycle: true}
	fact.Observed, fact.Delivered = false, nil
	if snapshot.Parent == nil {
		history, err := q.recoverVerifiedCloseBeforeTaskStop(ctx, snapshot, fact.Seq)
		if err != nil {
			return false, err
		}
		fact.TaskRootHistory = history
	}
	if q.work.log != nil {
		q.work.log.Info("workflow: took a stop from Dispatch's current facts, which no delivered event applied",
			"issue", snapshot.Issue, "revision", fact.Seq, "status", snapshot.Status, "labeled", snapshot.Labeled, "actor", change.Actor)
	}
	if _, err := q.applyTaskLifecycle(ctx, snapshot, hint, change, fact, false); err != nil {
		return false, err
	}
	return true, q.retryWaitingNotices(ctx, scan)
}
