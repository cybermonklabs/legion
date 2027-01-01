package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func workflowReadmissionForIssue(snapshot dispatch.WorkflowSnapshot, local *record.Issue) dispatch.WorkflowSnapshot {
	fact := intake.TaskReadmissionFact(snapshot)
	if fact == nil {
		return snapshot
	}
	if local != nil && local.Tree != "" && !claim.IsTreeRoot(local.Key, local.Tree) {
		if !snapshot.Open || fact.Todo != nil && fact.CloseClear != nil {
			return snapshot
		}
	} else {
		var closeSeq int64
		if fact.Close != nil {
			closeSeq = fact.Close.Seq
		}
		if local != nil && claim.IsTreeRoot(local.Key, local.Tree) && local.Parent == nil &&
			snapshot.Parent == nil && fact.ParentChangeSeq <= closeSeq {
			return snapshot
		}
	}
	lifecycle := *snapshot.Lifecycle
	lifecycle.Readmission = nil
	snapshot.Lifecycle = &lifecycle
	return snapshot
}

func snapshotLifecycleNamesEvent(lifecycle *report.TaskLifecycle, id int64) bool {
	if lifecycle == nil || id <= 0 {
		return false
	}
	if lifecycle.UnattributedTodo != nil && lifecycle.UnattributedTodo.ID == id {
		return true
	}
	if fact := lifecycle.Readmission; fact != nil {
		if fact.Close != nil && fact.Close.ID == id || fact.Todo != nil && fact.Todo.ID == id {
			return true
		}
	}
	return slices.ContainsFunc(
		[]*report.TaskLifecycleEvent{lifecycle.Last, lifecycle.Holding, lifecycle.Resumed},
		func(event *report.TaskLifecycleEvent) bool { return event != nil && event.ID == id },
	)
}

func snapshotRecoversTaskLifecycle(snapshot dispatch.WorkflowSnapshot, local record.Issue) bool {
	if snapshot.Lifecycle == nil {
		return false
	}
	fact := intake.TaskReadmissionFact(snapshot)
	if fact == nil && snapshot.Lifecycle.CloseSeq > local.LastDispatchSeq {
		return false
	}
	if !claim.IsTreeRoot(local.Key, local.Tree) {
		return true
	}
	return snapshot.Parent == nil && local.Parent == nil
}

func snapshotVerifiedRootClose(snapshot dispatch.WorkflowSnapshot) *report.TaskLifecycleEventRef {
	fact := intake.TaskReadmissionFact(snapshot)
	if snapshot.Parent != nil || fact == nil || !fact.CloseWasRoot || fact.Close == nil ||
		fact.Close.Seq != snapshot.Lifecycle.CloseSeq {
		return nil
	}
	return fact.Close
}

func snapshotPersonTodo(snapshot dispatch.WorkflowSnapshot) *report.TaskLifecycleEvent {
	lifecycle := snapshot.Lifecycle
	if lifecycle == nil || lifecycle.Last == nil || snapshot.Parent != nil || !snapshot.Open || !snapshot.Labeled ||
		(snapshot.Status != "todo" && snapshot.Status != "in_progress") {
		return nil
	}
	todo := lifecycle.Resumed
	if todo == nil || todo.Seq <= max(lifecycle.Last.Seq, lifecycle.CloseSeq) || todo.Status != "todo" ||
		!todo.Labeled || todo.Actor.Kind != "user" || todo.Actor.ID == "" {
		return nil
	}
	return todo
}

func (q *taskIssueQueue) recoverSnapshotLifecycle(ctx context.Context, snapshot dispatch.WorkflowSnapshot, through, applied int64, local *record.Issue, scan *missedStopScan) error {
	lifecycle := snapshot.Lifecycle
	events := []*report.TaskLifecycleEvent{lifecycle.Last, lifecycle.Holding, lifecycle.Resumed}
	var verifiedClose *report.TaskLifecycleEvent
	if close := snapshotVerifiedRootClose(snapshot); close != nil && claim.IsTreeRoot(local.Key, local.Tree) {
		verifiedClose = &report.TaskLifecycleEvent{ID: close.ID, Seq: close.Seq}
		events = append(events, verifiedClose)
	} else if lifecycle.Last == nil {
		return nil
	}
	events = slices.DeleteFunc(events, func(event *report.TaskLifecycleEvent) bool { return event == nil })
	slices.SortFunc(events, func(a, b *report.TaskLifecycleEvent) int { return cmp.Compare(a.Seq, b.Seq) })
	var current *dispatch.Issue
	for _, event := range events {
		if event.Seq <= local.LastDispatchSeq || event.Seq > through || event.ID == applied {
			continue
		}
		if event == verifiedClose {
			receipt, _, err := intake.ReadTaskReadmissionReceipts(ctx, q.work.dispatch.IssueEvent, snapshot)
			if err != nil {
				return err
			}
			if err := q.applyTaskCloseFact(ctx, snapshot, receipt.Event, receipt.Fact); err != nil {
				return err
			}
			continue
		}
		if event == lifecycle.Resumed && snapshot.Parent == nil && claim.IsTreeRoot(local.Key, local.Tree) &&
			(event.Seq < lifecycle.CloseSeq || verifiedClose != nil && verifiedClose.Seq > local.LastDispatchSeq) {
			continue
		}
		if event == lifecycle.Resumed && lifecycle.Last != nil && event.Seq < lifecycle.Last.Seq && local.StoppedBy == "" {
			continue
		}
		if fact := lifecycle.Readmission; fact != nil && fact.CloseWasRoot && fact.Close != nil &&
			snapshot.Parent == nil && snapshot.Open && snapshot.Status == "todo" &&
			fact.Todo != nil && fact.Todo.Seq > through && fact.CloseClear != nil && fact.CloseClear.ID == event.ID &&
			fact.Close.Seq > local.LastDispatchSeq && event.Cause == "backlog" {
			continue
		}
		id := intake.DispatchEventID(event.ID)
		taken, err := intake.Applied(ctx, q.work.pool, "dispatch", []string{id})
		if err != nil {
			return err
		}
		if taken[id] {
			continue
		}
		if event.Cause != "" && event.By != snapshot.Issue {
			stop := intake.StopReached{Issue: snapshot.Issue, By: event.By, BySeq: event.BySeq, Seq: event.Seq, Cause: record.StopCause(event.Cause)}
			if stop.By == "" {
				stop.By, stop.BySeq = record.HiddenAncestor, event.Seq
			}
			waiting, err := q.takeStopNotice(ctx, event.ID, stop)
			if err != nil {
				return err
			}
			if waiting {
				scan.waiting = append(scan.waiting, intake.TaskStopNotice{Event: event.ID, Fact: stop})
			}
			continue
		}
		if current == nil {
			issue, err := q.work.dispatch.IssueRow(ctx, snapshot.Issue)
			if err != nil {
				return err
			}
			if issue.Key != snapshot.Issue || issue.LastSeq != snapshot.Revision {
				return fmt.Errorf("Dispatch issue %s at revision %d differs from its workflow at revision %d", issue.Key, issue.LastSeq, snapshot.Revision)
			}
			current = &issue
		}
		stopped, err := q.applySnapshotLifecycleEvent(ctx, snapshot, *current, *local, event)
		if err != nil {
			return err
		}
		scan.stopped = scan.stopped || stopped
	}
	todo := lifecycle.UnattributedTodo
	fact := lifecycle.Readmission
	if todo == nil || lifecycle.Last == nil || lifecycle.Holding == nil || !snapshot.Open || !snapshot.Labeled ||
		snapshot.Parent != nil || snapshot.Status != "todo" ||
		todo.ID == applied || todo.Seq <= max(local.LastDispatchSeq, lifecycle.Last.Seq) || todo.Seq > through {
		return nil
	}
	if fact == nil && lifecycle.CloseSeq > local.LastDispatchSeq ||
		fact != nil && (todo.Seq <= lifecycle.CloseSeq || local.VerifiedClosedRoot() || fact.RootStartFenceSeq > todo.Seq) {
		return nil
	}
	if scan.readEvent == nil {
		scan.readEvent = q.reconcileEventReader().read
	}
	return q.recoverUnattributedTodo(ctx, snapshot, *local, *todo, scan.readEvent)
}

func (q *taskIssueQueue) recoverUnattributedTodo(ctx context.Context, snapshot dispatch.WorkflowSnapshot,
	local record.Issue, todo report.TaskLifecycleEventRef, readEvent taskIssueEventRead,
) error {
	id := intake.DispatchEventID(todo.ID)
	taken, err := intake.Applied(ctx, q.work.pool, "dispatch", []string{id})
	if err != nil || taken[id] {
		return err
	}
	hint := intake.IssueHint{Issue: snapshot.Issue, Event: todo.ID, Revision: todo.Seq, Kind: "issue.updated", Lifecycle: true}
	change, fact, err := intake.ReadTaskIssueLifecycle(ctx, readEvent, hint)
	if err != nil || !change.OwnTodo || fact.Parent != "" {
		return err
	}
	if intake.TaskReadmissionFact(snapshot) != nil {
		recorded, err := q.readTaskIssue(ctx, "read the root after taking its missed stop", snapshot.Issue)
		if err != nil || recorded == nil || !recorded.Behind(todo.Seq) || recorded.VerifiedClosedRoot() {
			return err
		}
		local = *recorded
	}
	fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: local.LastDispatchSeq, Through: todo.Seq}
	by := snapshot.Lifecycle.Holding.By
	if by == "" {
		by = record.HiddenAncestor
	}
	options := taskLifecycleApply{fromSnapshot: true, hold: provenHold{by: by, seq: snapshot.Lifecycle.HoldSeq}}
	_, err = q.applyTaskLifecycleFact(ctx, missedEventSnapshot(snapshot, fact), hint, change, fact, false, options)
	return err
}

func (q *taskIssueQueue) applySnapshotLifecycleEvent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, current dispatch.Issue,
	local record.Issue, event *report.TaskLifecycleEvent,
) (bool, error) {
	fact := intake.ObservedIssue(current)
	fact.Observed, fact.Type, fact.Seq, fact.StatusMoveSeq = false, "issue.updated", event.Seq, event.Seq
	fact.Status, fact.Parent, fact.HandedOver = event.Status, event.Parent, event.Labeled
	if !event.Labeled {
		fact.Labels = slices.DeleteFunc(slices.Clone(fact.Labels), func(label string) bool {
			return strings.EqualFold(label, dispatch.LegionLabel)
		})
	} else if !dispatch.CarriesLegionLabel(fact.Labels) {
		fact.Labels = append(slices.Clone(fact.Labels), dispatch.LegionLabel)
	}
	fact.ControllerStatusMove = event.WriterRole == record.StopActorController
	fact.StatusRole = claim.Role(event.WriterRole)
	switch event.Actor.Kind {
	case "user":
		fact.PersonActor, fact.Requester = event.Actor.ID, record.RequesterPerson
	case "session":
		fact.ActorSession = event.Actor.ID
	}
	change := intake.TaskIssueLifecycle{Actor: record.StopActorOf(event.Actor.Kind, event.Actor.ID, fact.ControllerStatusMove)}
	if held := snapshot.Lifecycle.Holding; held != nil && held.By == snapshot.Issue &&
		event.By == held.By && held.Actor.Kind == "" && record.SessionStop(change.Actor) {
		change.Actor = record.StopActorDispatch
	}
	switch event.Cause {
	case "cancelled":
		fact.Type, fact.Status, fact.CancelledCloseSeq = "issue.closed", record.DoneStatus, event.Seq
		return true, q.applyTaskCloseFactFrom(ctx, "dispatch", event.ID, fact)
	case "backlog":
		change.Parked, fact.StatusChanged, fact.ExplicitStop = true, !event.ExplicitStop, event.ExplicitStop
		change.ParentParked = event.WriterRole == "managing_parent" && !event.ExplicitStop
		fact.ManagingParentPark = change.ParentParked
	case "label_removed":
		change.RemovedLabel, fact.LabelSetter = true, event.WriterRole
	case "":
		if fact.ControllerStatusMove && claim.IsTreeRoot(local.Key, local.Tree) {
			return false, nil
		}
		fact.StatusChanged = true
		change.Resumed = fact.PersonActor != "" || fact.ControllerStatusMove
		change.SessionResume = !change.Resumed && record.SessionStop(change.Actor)
	}
	shown := missedEventSnapshot(snapshot, fact)
	if event.Parent != "" && shown.Parent == nil && !claim.IsTreeRoot(local.Key, local.Tree) {
		shown.Parent = &dispatch.WorkflowTaskReference{Issue: event.Parent}
	}
	stop := change.Parked || change.RemovedLabel
	hint := intake.IssueHint{Issue: snapshot.Issue, Event: event.ID, Revision: event.Seq, Kind: fact.Type, Lifecycle: true}
	if shown.Parent == nil {
		closeSeq := snapshot.Lifecycle.CloseSeq
		if snapshot.Lifecycle.Readmission == nil && closeSeq > local.LastDispatchSeq {
			_, err := q.applyLifecycleEventShown(ctx, shown, snapshot, hint, change, fact)
			return stop, err
		}
		if snapshot.Lifecycle.Readmission != nil && !stop && closeSeq > event.Seq {
			return false, nil
		}
		fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: local.LastDispatchSeq, Through: event.Seq}
		if event == snapshot.Lifecycle.Resumed && snapshot.Lifecycle.Last != nil && event.Seq > snapshot.Lifecycle.Last.Seq &&
			snapshot.Open && snapshot.Labeled && (snapshot.Status == "todo" ||
			snapshot.Lifecycle.Readmission != nil && snapshot.Status == "in_progress") && fact.PersonActor != "" &&
			local.Parent == nil && claim.IsTreeRoot(local.Key, local.Tree) && !local.VerifiedClosedRoot() {
			ctx = intake.WithSnapshotPersonTodo(ctx, fact.Key, fact.Seq)
		}
	}
	options := taskLifecycleApply{fromSnapshot: true}
	if event.ClearsSeq > 0 {
		by := event.By
		if by == "" {
			by = record.HiddenAncestor
		}
		options.hold = provenHold{by: by, seq: event.ClearsSeq}
	}
	_, err := q.applyTaskLifecycleFact(ctx, shown, hint, change, fact, false, options)
	return stop, err
}

func (q *taskIssueQueue) recoverSnapshotRootReopen(ctx context.Context, snapshot dispatch.WorkflowSnapshot, local record.Issue) (*intake.TaskRootHistoryRead, bool, error) {
	fact := intake.TaskReadmissionFact(snapshot)
	knownClose := local.VerifiedClosedRoot()
	close := snapshotVerifiedRootClose(snapshot)
	if !knownClose && !local.TaskRootNeedsHistory(snapshot.Revision) &&
		(close == nil || close.Seq <= local.LastDispatchSeq || !claim.IsTreeRoot(local.Key, local.Tree)) {
		return nil, false, nil
	}
	after := local.LastDispatchSeq
	if !knownClose && (close == nil || close.Seq <= after || !fact.CloseWasRoot) {
		if fact.PreviousRootCloseSeq > after {
			return nil, false, errTaskRootAdmissionMoved
		}
		if err := q.checkTaskRootAdmission(ctx, snapshot); err != nil {
			return nil, false, err
		}
		return &intake.TaskRootHistoryRead{After: after, Through: snapshot.Revision}, false, nil
	}
	if close == nil || !fact.CloseWasRoot || snapshot.Lifecycle.CloseSeq != close.Seq ||
		!knownClose && fact.PreviousRootCloseSeq > after || fact.InvalidRootMoveSeq > close.Seq ||
		fact.Todo == nil || fact.Todo.Seq <= after ||
		snapshot.Lifecycle.Last != nil && snapshot.Lifecycle.Last.Seq > fact.Todo.Seq {
		return nil, false, errTaskRootAdmissionMoved
	}
	observed, recovered, err := intake.ReadTaskReadmissionReceipts(ctx, q.work.dispatch.IssueEvent, snapshot)
	if err != nil {
		return nil, false, err
	}
	controllerReopened := recovered.Issue.ControllerStatusMove && !recovered.Issue.DaemonActor &&
		recovered.Change.Reopened && recovered.Hint.Event == recovered.Reopen.Event
	if recovered.Hint.Event == 0 || recovered.Issue.DispatchUser() == "" && !controllerReopened || !recovered.Issue.HandedOver ||
		knownClose && !recovered.ClosedAt.Equal(*local.ClosedOnChecksAt) {
		return nil, false, errTaskRootAdmissionMoved
	}
	if err := q.checkTaskRootAdmission(ctx, snapshot); err != nil {
		return nil, false, err
	}
	if knownClose {
		observed = intake.TaskCloseObservation{}
	}
	if err := q.applyRecoveredTaskClosedPeriod(ctx, observed, recovered); err != nil {
		return nil, false, err
	}
	resumed, err := q.applyTaskLifecycleFact(ctx, snapshot, recovered.Hint, recovered.Change, recovered.Issue, true,
		taskLifecycleApply{fromSnapshot: true})
	return nil, resumed, err
}
