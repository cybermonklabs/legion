package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type issueWorkflowReader interface {
	WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
}

func readIssueLifecycle(ctx context.Context, client any, issue, project string, revision int64) (*report.TaskLifecycle, error) {
	snapshot, err := readLifecycleWorkflow(ctx, client, issue, project, revision)
	return snapshot.Lifecycle, err
}

func readLifecycleWorkflow(ctx context.Context, client any, issue, project string, revision int64) (dispatch.WorkflowSnapshot, error) {
	reader, ok := client.(issueWorkflowReader)
	if !ok {
		return dispatch.WorkflowSnapshot{}, nil
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, issue)
	if dispatch.NoRouteAtV2(err) {
		return dispatch.WorkflowSnapshot{}, nil
	}
	if err != nil {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("read the workflow lifecycle of %s: %w", issue, err)
	}
	if snapshot.Lifecycle == nil {
		return dispatch.WorkflowSnapshot{}, nil
	}
	if snapshot.Issue != issue || snapshot.Project != project || revision != 0 && snapshot.Revision != revision {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("the workflow of %s in %s at %d does not match %s in %s at %d", snapshot.Issue,
			snapshot.Project, snapshot.Revision, issue, project, revision)
	}
	return snapshot, nil
}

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
			snapshot.Parent == nil && fact.ParentChangeSeq <= closeSeq && rootReadmissionProven(snapshot, *local, fact) {
			return snapshot
		}
	}
	return withoutWorkflowReadmission(snapshot)
}

func withoutWorkflowReadmission(snapshot dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
	lifecycle := *snapshot.Lifecycle
	lifecycle.Readmission = nil
	snapshot.Lifecycle = &lifecycle
	return snapshot
}

func rootReadmissionProven(snapshot dispatch.WorkflowSnapshot, local record.Issue, fact *report.TaskReadmission) bool {
	close := fact.Close
	if close == nil || !snapshot.Open {
		return true
	}
	clear, last := fact.CloseClear, snapshot.Lifecycle.Last
	if !fact.CloseWasRoot || snapshot.Lifecycle.CloseSeq != close.Seq {
		return false
	}
	if clear == nil || clear.Seq <= close.Seq {
		return false
	}
	todo := fact.Todo
	if todo == nil {
		if last == nil || last.Seq != clear.Seq || last.Cause != "backlog" || fact.InvalidRootMoveSeq > close.Seq {
			return false
		}
		through := clear.Seq
		if ownTodo := snapshot.Lifecycle.UnattributedTodo; ownTodo != nil {
			through = max(through, ownTodo.Seq)
		}
		return fact.RootStartFenceSeq <= through
	}
	if todo.Seq < clear.Seq || todo.Seq > snapshot.Revision || fact.RootStartFenceSeq > todo.Seq ||
		last != nil && last.Seq > todo.Seq {
		return false
	}
	if fact.InvalidRootMoveSeq <= close.Seq {
		return true
	}
	readmitted := local.Readmitted()
	return snapshot.Status == "in_progress" && readmitted != nil && readmitted.Seq == todo.Seq &&
		fact.InvalidRootMoveSeq > todo.Seq
}

func rootTodoAfterListedClose(snapshot dispatch.WorkflowSnapshot, local record.Issue) *report.TaskLifecycleEventRef {
	if local.Status != record.DoneStatus || local.ClosedOnChecksAt != nil || local.StoppedBy != "" {
		return nil
	}
	close := snapshotVerifiedRootClose(snapshot)
	fact := intake.TaskReadmissionFact(snapshot)
	if close == nil || close.Seq != local.LastDispatchSeq || fact.Todo == nil || fact.CloseClear == nil ||
		*fact.CloseClear != *fact.Todo {
		return nil
	}
	return fact.Todo
}

func readRootTodoReceipt(ctx context.Context, read taskIssueEventRead, issue string, receipt report.TaskLifecycleEventRef) (intake.TaskStopEvent, error) {
	hint := intake.IssueHint{Issue: issue, Event: receipt.ID, Revision: receipt.Seq, Kind: "issue.updated", Lifecycle: true}
	change, move, err := intake.ReadTaskIssueChange(ctx, read, hint)
	if err != nil {
		return intake.TaskStopEvent{}, fmt.Errorf("%w: %w", errRootSnapshotNeedsHistory, err)
	}
	if !change.Reopened || !change.Resumed || change.ParentChanged || move.Parent != "" ||
		move.Status != "todo" || !move.HandedOver || move.DispatchUser() == "" {
		return intake.TaskStopEvent{}, errRootSnapshotNeedsHistory
	}
	return intake.TaskStopEvent{Hint: hint, Change: change, Issue: move}, nil
}

func snapshotSupersedesChildTodo(snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) bool {
	fact := intake.TaskReadmissionFact(snapshot)
	return snapshot.Parent != nil && hint.Lifecycle && hint.Kind == "issue.updated" && hint.Event > 0 && !hint.ParentChanged &&
		fact != nil && fact.Close != nil && fact.Todo != nil &&
		fact.Todo.ID == hint.Event && fact.Todo.Seq == hint.Revision &&
		fact.Close.Seq > 0 && fact.Close.Seq < hint.Revision && hint.Revision < fact.ParentChangeSeq &&
		fact.ParentChangeSeq <= snapshot.Revision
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

func (q *taskIssueQueue) recoverStopWithMissingTodo(ctx context.Context, snapshot dispatch.WorkflowSnapshot, scan *missedStopScan) error {
	if snapshot.Lifecycle == nil || snapshot.Lifecycle.Holding == nil {
		return nil
	}
	local, err := q.readTaskIssue(ctx, "read the issue before taking its confirmed hold", snapshot.Issue)
	if err != nil || local == nil {
		return err
	}
	lifecycle := *snapshot.Lifecycle
	lifecycle.Last, lifecycle.Resumed, lifecycle.UnattributedTodo = lifecycle.Holding, nil, nil
	snapshot.Lifecycle = &lifecycle
	if err := q.recoverSnapshotLifecycle(ctx, snapshot, snapshot.Revision, 0, local, scan); err != nil {
		return err
	}
	return q.apply(ctx, snapshot)
}

func (q *taskIssueQueue) recoverSnapshotLifecycle(ctx context.Context, snapshot dispatch.WorkflowSnapshot, through, applied int64, local *record.Issue, scan *missedStopScan) error {
	lifecycle := snapshot.Lifecycle
	events := []*report.TaskLifecycleEvent{lifecycle.Last, lifecycle.Holding, lifecycle.Resumed}
	var verifiedClose *report.TaskLifecycleEvent
	var observedClose intake.TaskCloseObservation
	if close := snapshotVerifiedRootClose(snapshot); close != nil && claim.IsTreeRoot(local.Key, local.Tree) {
		verifiedClose = &report.TaskLifecycleEvent{ID: close.ID, Seq: close.Seq}
		events = append(events, verifiedClose)
		if close.Seq > local.LastDispatchSeq && close.Seq <= through && close.ID != applied {
			var err error
			observedClose, _, err = intake.ReadTaskReadmissionReceipts(ctx, q.work.dispatch.IssueEvent, snapshot)
			if err != nil {
				return fmt.Errorf("%w: %w", errRootSnapshotNeedsHistory, err)
			}
		}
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
			if err := q.applyTaskCloseFact(ctx, snapshot, observedClose.Event, observedClose.Fact); err != nil {
				return err
			}
			continue
		}
		if event == lifecycle.Resumed {
			if event.ID == scan.parentNotice.Event && event.Seq == scan.parentNotice.Revision &&
				snapshotSupersedesChildTodo(snapshot, scan.parentNotice) {
				continue
			}
			if todo := rootTodoAfterListedClose(snapshot, *local); todo != nil && event.ID == todo.ID && event.Seq == todo.Seq {
				continue
			}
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
		source := "dispatch"
		if event.Cause != "" && event.ID != scan.parentNotice.Event {
			source = taskStopReadSource
			taken, err := intake.Applied(ctx, q.work.pool, source, []string{id})
			if err != nil {
				return err
			}
			if taken[id] {
				continue
			}
		}
		if event.Cause != "" && event.By != snapshot.Issue {
			stop := intake.StopReached{Issue: snapshot.Issue, By: event.By, BySeq: event.BySeq, Seq: event.Seq, Cause: record.StopCause(event.Cause)}
			if stop.By == "" {
				stop.By, stop.BySeq = record.HiddenAncestor, event.Seq
			}
			waiting, err := q.takeStopNoticeFrom(workflow.WithDispatchStopRecipient(ctx, stop.Issue), source, event.ID, stop)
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
		stopped, err := q.applySnapshotLifecycleEvent(ctx, snapshot, *current, *local, event, source)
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
	local record.Issue, event *report.TaskLifecycleEvent, source string,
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
		ctx = workflow.WithDispatchStopRecipient(ctx, snapshot.Issue)
		return true, q.applyTaskCloseFactFrom(ctx, source, event.ID, fact)
	case "backlog":
		change.Parked, fact.StatusChanged, fact.ExplicitStop = true, !event.ExplicitStop, event.ExplicitStop
		fact.ParkSeq = event.Seq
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
	if !stop && shown.Parent != nil && local.Parent == nil && claim.IsTreeRoot(local.Key, local.Tree) &&
		(local.TaskRootNeedsHistory(event.Seq) || local.VerifiedClosedRoot()) {
		return false, nil
	}
	hint := intake.IssueHint{Issue: snapshot.Issue, Event: event.ID, Revision: event.Seq, Kind: fact.Type, Lifecycle: true}
	if stop && claim.IsTreeRoot(local.Key, local.Tree) && snapshot.Lifecycle.CloseSeq <= local.LastDispatchSeq {
		fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: local.LastDispatchSeq, Through: event.Seq}
	}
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
	options := taskLifecycleApply{fromSnapshot: true, source: source}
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

var errRootSnapshotNeedsHistory = errors.New("the root close and Todo need the ordered history")

func (q *taskIssueQueue) recoverSnapshotRootReopen(ctx context.Context, snapshot dispatch.WorkflowSnapshot, local record.Issue) (*intake.TaskRootHistoryRead, bool, error) {
	fact := intake.TaskReadmissionFact(snapshot)
	knownClose := local.VerifiedClosedRoot()
	close := snapshotVerifiedRootClose(snapshot)
	listedTodo := rootTodoAfterListedClose(snapshot, local)
	if !knownClose && listedTodo == nil && !local.TaskRootNeedsHistory(snapshot.Revision) &&
		(close == nil || close.Seq <= local.LastDispatchSeq || !claim.IsTreeRoot(local.Key, local.Tree)) {
		return nil, false, nil
	}
	after := local.LastDispatchSeq
	if listedTodo != nil {
		todo, err := readRootTodoReceipt(ctx, q.work.dispatch.IssueEvent, snapshot.Issue, *listedTodo)
		if err != nil {
			return nil, false, err
		}
		if err := q.checkTaskRootAdmission(ctx, snapshot); err != nil {
			return nil, false, err
		}
		todo.Issue.TaskRootHistory = &intake.TaskRootHistoryRead{After: after, Through: todo.Hint.Revision}
		resumed, err := q.applyTaskLifecycleFact(ctx, snapshot, todo.Hint, todo.Change, todo.Issue, false,
			taskLifecycleApply{fromSnapshot: true})
		return nil, resumed, err
	}
	if !knownClose && (close == nil || close.Seq <= after || !fact.CloseWasRoot) {
		if fact.PreviousRootCloseSeq > after {
			return nil, false, errRootSnapshotNeedsHistory
		}
		if err := q.checkTaskRootAdmission(ctx, snapshot); err != nil {
			return nil, false, err
		}
		return &intake.TaskRootHistoryRead{After: after, Through: snapshot.Revision}, false, nil
	}
	if fact.Todo == nil && knownClose && local.StoppedBy != "" {
		return nil, false, errTaskRootAdmissionMoved
	}
	if close == nil || !knownClose && fact.PreviousRootCloseSeq > after ||
		fact.Todo == nil || fact.Todo.Seq <= after {
		return nil, false, errRootSnapshotNeedsHistory
	}
	observed, recovered, err := intake.ReadTaskReadmissionReceipts(ctx, q.work.dispatch.IssueEvent, snapshot)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", errRootSnapshotNeedsHistory, err)
	}
	controllerReopened := recovered.Issue.ControllerStatusMove && !recovered.Issue.DaemonActor &&
		recovered.Change.Reopened && recovered.Hint.Event == recovered.Reopen.Event
	if recovered.Hint.Event == 0 || recovered.Issue.DispatchUser() == "" && !controllerReopened || !recovered.Issue.HandedOver ||
		knownClose && !recovered.ClosedAt.Equal(*local.ClosedOnChecksAt) {
		return nil, false, errRootSnapshotNeedsHistory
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
