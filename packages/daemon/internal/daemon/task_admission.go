package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) reconcileTaskAdmissionAtBoot(ctx context.Context) error {
	listed, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
	if err != nil {
		return fmt.Errorf("list Dispatch issues for admission: %w", err)
	}
	if _, err := w.catchUpListedOwnWrites(ctx, listed); err != nil {
		return err
	}
	if err := w.reconcileTaskAdmission(ctx, listed, true); err != nil {
		return err
	}
	return w.readRankOrder(ctx)
}

func (w *workflowRuntime) reconcileTaskAdmission(ctx context.Context, listed []dispatch.IssueSummary, boot bool) error {
	records, ancestry, err := w.listingAncestry(ctx, listed)
	if err != nil {
		return err
	}
	slots, err := store.ReadOnly(ctx, w.pool, "read slot holders before checking current task admission", w.records.Slots)
	if err != nil {
		return err
	}
	holders := make(map[string]struct{}, len(slots))
	for _, slot := range slots {
		holders[slot.Issue] = struct{}{}
	}
	candidates := make([]intake.DispatchIssue, 0, len(listed))
	summaries := make([]dispatch.IssueSummary, 0, len(listed))
	var retained, standing, unseen []intake.DispatchIssue
	keys := make(map[string]struct{})
	for key, issue := range records {
		_, slotted := holders[key]
		if issue.Project == w.dispatchProject && !record.OutOfWorkflow(issue.Status) &&
			(!slotted || issue.Status == "todo" || issue.Phase == phase.Admitted || issue.Answered()) {
			keys[key] = struct{}{}
		}
	}
	for _, summary := range listed {
		issue := records[summary.Key]
		if summary.Status == record.DoneStatus {
			if err := w.applyCommittedTaskFold(ctx, issue, summary.LastSeq); err != nil {
				w.log.Warn("could not reconcile a committed child fold", "issue", summary.Key, "error", err)
				if w.taskIssues != nil {
					w.taskIssues.deferRead(intake.IssueHint{Issue: summary.Key, Revision: summary.LastSeq, Reload: true})
				}
			}
		}
		if issue != nil && issue.Project == w.dispatchProject && !record.OutOfWorkflow(issue.Status) {
			keys[summary.Key] = struct{}{}
		}
		fact := intake.ListedIssue(summary)
		independent := recordedIndependentRoot(issue, w.dispatchProject)
		linked := fact.AdmissionBound() && issue != nil && issue.Project == w.dispatchProject &&
			(issue.Parent != nil || fact.Parent != "") && awaitsFirstHandout(*issue)
		if w.taskIssues != nil && fact.Status != record.DoneStatus && (independent || linked) && issue.Behind(fact.Seq) {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, fact.Key)
			if err == nil && (snapshot.Issue != fact.Key || snapshot.Project != w.dispatchProject || snapshot.Revision < fact.Seq) {
				err = fmt.Errorf("Dispatch workflow does not cover the listing of %s at revision %d", fact.Key, fact.Seq)
			}
			var handled bool
			switch {
			case err != nil:
			case independent:
				handled, err = w.taskIssues.catchUpIndependentRoot(ctx, snapshot, snapshot.Revision)
			default:
				handled, err = w.recoverListedRootStop(ctx, snapshot)
			}
			if err != nil {
				w.log.Warn("could not settle the independent root before applying its listing", "issue", fact.Key, "error", err)
				w.taskIssues.deferRead(hint)
			}
			if err != nil || handled {
				standing = append(standing, fact)
				continue
			}
		}
		if records[fact.Key] == nil && fact.LabelledTriageRoot() {
			handover, handed, err := w.listedPersonHandover(ctx, fact)
			if err != nil {
				return err
			}
			if handed {
				candidates = append(candidates, handover)
			}
			continue
		}
		if !fact.AdmissionBound() {
			if recorded := records[fact.Key]; recorded != nil {
				standing = append(standing, fact)
				if !boot && w.taskIssues != nil && recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) {
					unseen = append(unseen, fact)
				}
			}
			continue
		}
		recorded := records[fact.Key]
		if w.taskIssues != nil && recorded != nil && recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) &&
			(recorded.Parent != nil && *recorded.Parent == fact.Parent ||
				(recorded.Parent != nil || fact.Parent != "") && recorded.StoppedBy != "" && claim.IsTreeRoot(recorded.Key, recorded.Tree)) {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			settled, err := w.recoverListedTaskChildTodo(ctx, *recorded, fact)
			if err != nil {
				w.log.Warn("could not settle the child before admitting its listed todo", "issue", fact.Key, "error", err)
				w.taskIssues.deferRead(hint)
				continue
			}
			if settled {
				continue
			}
			events, err := w.listingHoldsStoppedTodo(ctx, *recorded, fact.Seq)
			if err != nil {
				w.log.Warn("could not read whether the stopped child's todo waits for its own event", "issue", fact.Key, "error", err)
				w.taskIssues.deferRead(hint)
				continue
			}
			if len(events) > 0 {
				w.offerListedEvents(ctx, events, hint, func([]intake.IssueHint) { w.taskIssues.deferRead(hint) })
				continue
			}
		}
		if w.taskIssues != nil && recorded != nil && recorded.TaskRootNeedsHistory(fact.Seq) && (fact.Parent != "" || recorded.Parent != nil) {
			history, closed, err := w.taskIssues.historyAcrossParentEdit(ctx, fact.Key, fact.Seq)
			if err != nil || closed {
				w.taskIssues.deferRead(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
				continue
			}
			fact.TaskRootHistory = history
		} else if fact.Parent == "" && recorded != nil {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			recoverClose := recorded.VerifiedClosedRoot()
			if !recoverClose && recorded.TaskRootNeedsHistory(fact.Seq) {
				closed, err := intake.ReadUnobservedTaskClose(ctx, w.dispatch.EventsPage, fact.Key, recorded.LastDispatchSeq, fact.Seq)
				if errors.Is(err, intake.ErrTaskRootMembershipChanged) {
					w.taskIssues.deferRead(hint)
					continue
				}
				if err != nil {
					w.log.Warn("could not verify the status history of the root before admitting it", "issue", fact.Key, "error", err)
					w.taskIssues.deferRead(hint)
					continue
				}
				recoverClose = closed.Event != 0
				if !recoverClose {
					current, err := w.taskRootIssueAt(ctx, fact.Key, w.dispatchProject, fact.Status, fact.Seq)
					if err != nil {
						w.log.Warn("could not confirm root membership before admitting it", "issue", fact.Key, "error", err)
						w.taskIssues.deferRead(hint)
						continue
					}
					if current.Parent != nil || !current.HandedOver {
						continue
					}
					fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: fact.Seq}
				}
			}
			if recoverClose {
				w.offerListedRead(ctx, hint)
				continue
			}
		}
		var proven int64
		if recorded != nil && listingReadmits(*recorded, fact) {
			_, todo, err := w.listingProof(ctx, recorded, fact)
			if err != nil || todo.move == 0 {
				w.log.Warn("a listing re-admits no issue whose Dispatch event log proves no move back to todo; it reads the issue again",
					"issue", fact.Key, "listed", fact.Seq, "recorded", recorded.LastDispatchSeq, "error", err)
				if w.taskIssues != nil {
					w.taskIssues.deferRead(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
				}
				continue
			}
			if len(todo.replay) > 0 {
				w.replayListedStops(ctx, todo.replay, intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
				continue
			}
			fact.TodoMoveSeq = todo.move
		} else if recorded != nil && (unprovenTodoChild(*recorded, fact) || staleTodoChild(*recorded, fact)) {
			todo, err := w.unprovenTodoMove(ctx, *recorded, fact)
			if err != nil || todo.refused {
				if err != nil {
					w.log.Warn("could not read the event log of a todo child whose move back to todo nothing proves", "issue", fact.Key, "error", err)
				}
				if w.taskIssues != nil {
					w.taskIssues.deferRead(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
				}
				continue
			}
			if len(todo.replay) > 0 {
				w.replayListedStops(ctx, todo.replay, intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
				continue
			}
			fact.TodoMoveSeq, proven = todo.move, todo.move
		}
		if recorded != nil && fact.TodoMoveSeq <= recorded.ReadmittedSeq && w.taskIssues != nil && recorded.Project == w.dispatchProject && (boot || recorded.Behind(fact.Seq)) {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			passed, err := w.listingPassesOwnStop(ctx, *recorded, fact.Seq)
			if err != nil {
				w.log.Warn("could not read whether the listing passes a stop notice of the issue that the issue worker has not taken", "issue", fact.Key, "error", err)
				w.taskIssues.deferRead(hint)
				continue
			}
			if len(passed) > 0 {
				w.replayListedStops(ctx, passed, hint)
				continue
			}
		}
		if recorded != nil && w.taskIssues != nil {
			waits, err := w.listingWaitsForMissedStop(ctx, *recorded, fact.Seq, proven)
			if err != nil {
				w.log.Warn("could not read whether the listing passes a stop that the child missed", "issue", fact.Key, "error", err)
				w.taskIssues.deferRead(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
			}
			if err != nil || waits {
				standing = append(standing, fact)
				continue
			}
		}
		keys[summary.Key] = struct{}{}
		prepared, err := w.prepareListed(ctx, records, ancestry, fact, boot)
		if err != nil {
			return fmt.Errorf("prepare admission of %s: %w", summary.Key, err)
		}
		summaries = append(summaries, summary)
		if admit.NeedsRetainedListing(records[prepared.Key], prepared) {
			retained = append(retained, prepared)
			continue
		}
		candidates = append(candidates, prepared)
	}
	// A read past a status no delivered event applied takes it from the current facts (R53), before
	// admission decides on the listing.
	for _, fact := range unseen {
		if err := w.applyUnseenListedStatus(ctx, fact); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			w.log.Warn("workflow: could not take a status the listing shows and no delivered event applied; the issue is read again",
				"issue", fact.Key, "sequence", fact.Seq, "status", fact.Status, "error", err)
			w.taskIssues.deferRead(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
		}
	}
	ctx = w.admission.ReadTaskAdmission(ctx, slices.Sorted(maps.Keys(keys)))
	ctx, err = w.readTaskGrantChecks(ctx)
	if err != nil {
		return err
	}
	ctx = blockers.WithNativeAdmission(ctx, w.admission.UsesTypedAdmission)
	for i := range candidates {
		if w.admission.UsesTypedAdmission(ctx, candidates[i].Key) {
			candidates[i].Blockers = nil
		}
	}
	for i := range retained {
		if w.admission.UsesTypedAdmission(ctx, retained[i].Key) {
			retained[i].Blockers = nil
		}
	}
	return store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := blockers.Reconcile(ctx, tx, w.records, w.dispatchProject, summaries); err != nil {
			return err
		}
		if err := w.recordListedPriorities(ctx, tx, standing); err != nil {
			return err
		}
		reconcile := w.admission.Recover
		if boot {
			if err := w.holdForCatchUp(ctx, tx); err != nil {
				return err
			}
			reconcile = w.admission.Reconcile
		}
		if _, err := reconcile(ctx, tx, candidates, 0, intake.DispatchConsumerPosition{}); err != nil {
			return err
		}
		w.admission.QueueRetainedListings(ctx, retained)
		return nil
	})
}

// applyUnseenListedStatus applies a status a read of Dispatch shows on a recorded issue that no
// delivered event applied, as the delivered event would have: a backlog, icebox, triage or a removed
// label stops the issue and its open descendants (taskIssueQueue.recoverTaskStop), and a done closes
// it. A workflow that has moved past the read is read again by the task queue at its own revision.
func (w *workflowRuntime) applyUnseenListedStatus(ctx context.Context, fact intake.DispatchIssue) error {
	snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, fact.Key)
	if err != nil {
		return err
	}
	if snapshot.Issue != fact.Key || snapshot.Project != w.dispatchProject {
		return fmt.Errorf("received workflow %s from project %s for %s", snapshot.Issue, snapshot.Project, fact.Key)
	}
	if snapshot.Revision != fact.Seq || snapshot.Status != fact.Status {
		w.taskIssues.deferRead(intake.IssueHint{Issue: fact.Key, Revision: snapshot.Revision, Reload: true})
		return nil
	}
	if taskSnapshotStops(snapshot) {
		recorded, err := w.recordOf(ctx, fact.Key)
		if err != nil || recorded == nil {
			return err
		}
		if waits, err := w.listingWaitsForMissedStop(ctx, *recorded, snapshot.Revision, 0); err != nil || waits {
			return err
		}
		_, err = w.taskIssues.recoverTaskStop(ctx, snapshot, fact)
		return err
	}
	if snapshot.Open || fact.Status != record.DoneStatus {
		return nil
	}
	fact.Type = "issue.closed"
	handlers := w.taskIssues.lifecycleHandlers
	if len(handlers) == 0 {
		handlers = w.handlers
	}
	if err := w.catchUpPendingOwnWrite(ctx, fact); err != nil {
		return err
	}
	_, err = intake.ApplyFact(ctx, w.pool, taskStatusReadSource, fmt.Sprintf("status:%s:%d", fact.Key, fact.Seq), fact, handlers...)
	return err
}

// taskStatusReadSource is the source of a close the daemon took from a read of Dispatch's current facts.
const taskStatusReadSource = "dispatch-status-read"

type priorityReads struct {
	mu   sync.Mutex
	seqs map[string]int64
}

func (r *priorityReads) note(key string, seq int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seqs == nil {
		r.seqs = map[string]int64{}
	}
	r.seqs[key] = max(r.seqs[key], seq)
}

func (r *priorityReads) newerThan(key string, seq int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return seq < r.seqs[key]
}

func (w *workflowRuntime) recordListedPriorities(ctx context.Context, tx pgx.Tx, listed []intake.DispatchIssue) error {
	for _, fact := range listed {
		stored, err := w.records.Issue(ctx, tx, fact.Key)
		if err != nil {
			return fmt.Errorf("read %s to record the priorities its listing shows: %w", fact.Key, err)
		}
		if stored == nil || stored.Project != w.dispatchProject || record.OutOfWorkflow(stored.Status) ||
			stored.Outdates(record.ReadSeq, fact.Seq) || w.priorityReads.newerThan(fact.Key, fact.Seq) ||
			stored.Priority == fact.Priority && stored.Resolved == fact.Resolved {
			continue
		}
		stored.Priority, stored.Resolved = fact.Priority, fact.Resolved
		if err := w.engine.WriteIssue(ctx, tx, *stored); err != nil {
			return fmt.Errorf("record the priorities the listing shows of %s: %w", fact.Key, err)
		}
	}
	return nil
}

func (w *workflowRuntime) recordEventPriorities(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	if !hint.Priority || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	issue, err := w.readTaskIssueFact(ctx, hint, readEvent)
	if err != nil {
		return err
	}
	if snapshot.Revision > issue.Seq {
		current, err := w.dispatch.IssueRow(ctx, hint.Issue)
		if err != nil {
			return err
		}
		if current.Key != hint.Issue || current.LastSeq < snapshot.Revision {
			return fmt.Errorf("Dispatch shows %s at revision %d, behind its workflow at %d", current.Key, current.LastSeq, snapshot.Revision)
		}
		issue = intake.ObservedIssue(current)
	}
	return store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		w.priorityReads.note(issue.Key, issue.Seq)
		return w.recordListedPriorities(ctx, tx, []intake.DispatchIssue{issue})
	})
}

func (w *workflowRuntime) readTaskIssueFact(ctx context.Context, hint intake.IssueHint, readEvent taskIssueEventRead) (intake.DispatchIssue, error) {
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
	if err != nil {
		return intake.DispatchIssue{}, err
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		return intake.DispatchIssue{}, fmt.Errorf("Dispatch event %d of %s carries no issue", hint.Event, hint.Issue)
	}
	return issue, nil
}

func (w *workflowRuntime) readTaskGrantChecks(ctx context.Context) (context.Context, error) {
	if w.taskIssues == nil {
		return ctx, nil
	}
	reservations, err := store.ReadOnly(ctx, w.pool, "read reserved admission slots before checking Dispatch", w.records.SlotReservations)
	if err != nil {
		return ctx, err
	}
	return w.admission.ReadTaskGrantChecks(ctx, reservations)
}

func (w *workflowRuntime) recoverListedRootStop(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	if !snapshot.Open {
		return true, nil
	}
	if err := w.taskIssues.recoverMissedTaskStop(ctx, snapshot, snapshot.Revision, new(int64)); err != nil {
		return false, err
	}
	current, err := w.recordOf(ctx, snapshot.Issue)
	if err != nil {
		return false, err
	}
	return current == nil || !awaitsFirstHandout(*current), nil
}

func awaitsFirstHandout(issue record.Issue) bool {
	return claim.IsTreeRoot(issue.Key, issue.Tree) && issue.Phase == phase.Admitted && issue.HandoutSeq == 0 &&
		issue.Status == "todo" && issue.DispatchStatus != "in_progress" && issue.StoppedBy == ""
}

func (w *workflowRuntime) recoverListedTaskChildTodo(ctx context.Context, recorded record.Issue, fact intake.DispatchIssue) (bool, error) {
	snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, fact.Key)
	if err != nil {
		return false, err
	}
	if snapshot.Issue != fact.Key || snapshot.Project != w.dispatchProject || snapshot.Revision < fact.Seq {
		return false, fmt.Errorf("Dispatch workflow does not cover the listed todo of %s at revision %d", fact.Key, fact.Seq)
	}
	if !snapshot.Open || snapshot.Status != "todo" || snapshot.Parent != nil && snapshot.Parent.Issue != fact.Parent {
		return true, nil
	}
	if snapshot.Parent == nil {
		return snapshot.Revision > fact.Seq, nil
	}
	reopen, err := w.taskIssues.readTaskChildReopen(ctx, snapshot, w.dispatch.IssueEvent)
	if err != nil || reopen == nil {
		return false, err
	}
	if waits, err := w.listingWaitsForMissedStop(ctx, recorded, snapshot.Revision, 0); err != nil || waits {
		return waits, err
	}
	return w.taskIssues.applyTaskChildReopen(ctx, snapshot, reopen)
}

func (w *workflowRuntime) listingWaitsForMissedStop(ctx context.Context, recorded record.Issue, revision, provenTodo int64) (bool, error) {
	if claim.IsTreeRoot(recorded.Key, recorded.Tree) || recorded.Project != w.dispatchProject || !recorded.Behind(revision-1) {
		return false, nil
	}
	missed, _, err := intake.ReadTaskMissedStops(ctx, w.dispatch.EventsPage, recorded.Key, recorded.LastDispatchSeq, revision)
	if err != nil {
		return false, err
	}
	notices, err := w.taskIssues.missedStopNotices(ctx, recorded, missed)
	if err != nil {
		return false, err
	}
	reaches := recorded.Status != record.DoneStatus
	reopened := reaches
	for _, event := range missed {
		stops := false
		switch {
		case event.Notice != nil:
			source := notices[event.Notice.Event].source
			stops = event.Notice.Fact.Seq > provenTodo && (source == lostStopNoticeSource && reaches || source == "dispatch" && reopened)
		case event.Lifecycle != nil:
			change := event.Lifecycle.Change
			reopened = reopened || event.Lifecycle.Issue.Status != record.DoneStatus
			reaches = reaches || change.Resumed && event.Lifecycle.Issue.HandedOver
			stops = change.Parked || change.RemovedLabel
		}
		if stops {
			w.offerListedRead(ctx, intake.IssueHint{Issue: recorded.Key, Revision: revision, Reload: true})
			return true, nil
		}
	}
	return false, nil
}

func (w *workflowRuntime) listingHoldsStoppedTodo(ctx context.Context, recorded record.Issue, upTo int64) ([]intake.IssueHint, error) {
	if recorded.StoppedBy == "" {
		return nil, nil
	}
	log, err := w.dispatch.EventsAfter(ctx, recorded.Key, recorded.LastDispatchSeq)
	if err != nil {
		return nil, fmt.Errorf("read the event log of %s after %d for a todo of the stopped child: %w", recorded.Key, recorded.LastDispatchSeq, err)
	}
	entries, err := decodeEventLog(w.dispatchProject, recorded.Key, log)
	if err != nil {
		return nil, err
	}
	var events []intake.IssueHint
	for i, entry := range entries {
		if entry.seq > upTo {
			break
		}
		if entry.seq <= recorded.LastDispatchSeq {
			continue
		}
		notice, err := ownStopNotice(log[i])
		if err != nil {
			return nil, err
		}
		switch issue := entry.issue; {
		case notice:
			events = append(events, intake.IssueHint{Issue: recorded.Key, Kind: intake.StopReachedEventType, Event: entry.id, Revision: entry.seq})
		case issue != nil && (recorded.StopSeq == 0 || recorded.TodoClearsHold(entry.seq)) && workflow.StoppedTodoEvent(recorded, *issue):
			events = append(events, intake.IssueHint{Issue: recorded.Key, Kind: issue.Type, Event: entry.id, Revision: entry.seq, Lifecycle: true})
		}
	}
	return w.untakenEvents(ctx, events)
}

func ownStopNotice(raw json.RawMessage) (bool, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return false, err
	}
	return head.Type == intake.StopReachedEventType, nil
}

func holdingStopNotice(project string, recorded record.Issue, raw json.RawMessage) (bool, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil || head.Type != intake.StopReachedEventType {
		return false, err
	}
	fact, _, err := intake.DecodeDispatchEvent(project, recorded.Key, raw)
	if err != nil {
		return false, fmt.Errorf("decode the stop notice of %s: %w", recorded.Key, err)
	}
	stop, ok := fact.(intake.StopReached)
	hidden := stop.By == record.HiddenAncestor && !claim.KeyOfProject(project, recorded.StoppedBy)
	return ok && (stop.By == recorded.StoppedBy || hidden), nil
}

func (w *workflowRuntime) taskRootIssueAt(ctx context.Context, key, project, status string, revision int64) (dispatch.Issue, error) {
	issue, err := w.dispatch.IssueRow(ctx, key)
	if err != nil {
		return dispatch.Issue{}, err
	}
	if issue.Key != key || issue.Project != project || issue.LastSeq != revision || issue.Status != status {
		return dispatch.Issue{}, fmt.Errorf("Dispatch issue %s in %s at revision %d with status %s does not match %s in %s at revision %d with status %s",
			issue.Key, issue.Project, issue.LastSeq, issue.Status, key, project, revision, status)
	}
	return issue, nil
}

func (w *workflowRuntime) applyCommittedTaskFold(ctx context.Context, recorded *record.Issue, revision int64) error {
	if recorded == nil || recorded.Project != w.dispatchProject ||
		!canReadFold(*recorded, record.DoneStatus) || !recorded.Behind(revision) {
		return nil
	}
	current, err := w.dispatch.IssueRow(ctx, recorded.Key)
	if dispatch.Missing(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the closed issue %s from Dispatch: %w", recorded.Key, err)
	}
	if current.LastSeq < revision {
		return fmt.Errorf("Dispatch issue %s is at revision %d, need at least %d", recorded.Key, current.LastSeq, revision)
	}
	if current.Status != record.DoneStatus {
		return nil
	}
	fact := intake.ObservedIssue(current)
	change, err := w.listedWrite(ctx, *recorded, fact)
	if err == nil && change == nil && fact.CancelledCloseSeq > recorded.LastDispatchSeq && fact.CancelledCloseSeq <= fact.Seq {
		// A settled child's close receipt reads a reasoned cancellation as no fold, so listedWrite
		// leaves it. Dispatch's row still names a cancelled close after the record: the log says which.
		events, readErr := w.dispatch.EventsAfter(ctx, recorded.Key, recorded.LastDispatchSeq)
		if readErr != nil {
			return fmt.Errorf("read the event log of %s after %d for its cancelled close: %w", recorded.Key, recorded.LastDispatchSeq, readErr)
		}
		change, err = intake.NewestStatusChange(events, fact.Seq)
	}
	if err != nil || change == nil || change.FoldedCloseSeq == 0 && change.CancelledCloseSeq == 0 {
		return err
	}
	// The committed close event decides fold or reasoned cancellation: a fold's close request is
	// null, a reasoned cancellation names one (intake decode), and the engine reads a fold first. A
	// missed reasoned cancellation reaches no other listing or reload route, and its stream message
	// may be gone.
	fact.FoldedCloseSeq = change.FoldedCloseSeq
	if change.FoldedCloseSeq == 0 {
		fact.CancelledCloseSeq = change.CancelledCloseSeq
	}
	// The committed event decides the close. The current row supplies its issue fields.
	fact.Observed = false
	return w.applyTaskFold(ctx, recorded, taskFoldID(fact), fact)
}

func taskFoldID(fact intake.DispatchIssue) string {
	kind := "fold-close"
	if fact.FoldedCloseSeq == 0 {
		kind = "cancelled-close"
	}
	return fmt.Sprintf("%s:%s:%d", kind, fact.Key, fact.Seq)
}

func (w *workflowRuntime) applyTaskFold(ctx context.Context, recorded *record.Issue, id string, fact intake.DispatchIssue) error {
	fact, err := w.prepareIssueOn(ctx, fact, recorded, true)
	if err != nil {
		return err
	}
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", id, fact, w.handlers...)
	return err
}

func (w *workflowRuntime) offerListedRead(ctx context.Context, hint intake.IssueHint) {
	if !w.taskIssues.offer(ctx, hint, w.taskIssues.retryAfter(w.life, hint)) && ctx.Err() == nil {
		w.taskIssues.deferRead(hint)
	}
}

func (w *workflowRuntime) readAdmittedTask(issue string) {
	queue := w.taskIssues
	hint := intake.IssueHint{Issue: issue, Reload: true}
	if !queue.offer(w.life, hint, queue.retryAfter(w.life, hint)) && w.life.Err() == nil {
		queue.deferRead(hint)
	}
}

func (w *workflowRuntime) productionCheckRole() string {
	return string(w.engine.ProductionCheckRole())
}

func (w *workflowRuntime) listedPersonHandover(ctx context.Context, fact intake.DispatchIssue) (intake.DispatchIssue, bool, error) {
	setter, err := w.labelSetter(ctx, fact.Key)
	if w.leftOutOfListing(fact.Key, err) {
		return fact, false, nil
	}
	if err != nil {
		return fact, false, fmt.Errorf("prepare who set the label of %s for admission: %w", fact.Key, err)
	}
	fact.LabelSetter = setter
	return fact, fact.LabelSetByPerson(), nil
}
