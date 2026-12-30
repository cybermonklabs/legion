package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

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
	return w.reconcileTaskAdmissionRead(ctx, listed, boot, nil)
}

func (w *workflowRuntime) reconcileTaskAdmissionRead(ctx context.Context, listed []dispatch.IssueSummary, boot bool, recovery *taskListingRecovery) error {
	records, ancestry, err := w.listingAncestry(ctx, listed)
	if err != nil {
		return err
	}
	var rows map[string]dispatch.Issue
	if recovery != nil {
		listed = recovery.readDetails(ctx, w, listed, records)
		rows = recovery.rows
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
	var folds []dispatch.IssueSummary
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
		if summary.Status == record.DoneStatus && issue != nil && issue.Project == w.dispatchProject &&
			issue.Behind(summary.LastSeq) && canReadFold(*issue, record.DoneStatus) {
			folds = append(folds, summary)
		}
		if issue != nil && issue.Project == w.dispatchProject && !record.OutOfWorkflow(issue.Status) {
			keys[summary.Key] = struct{}{}
		}
		fact := intake.ListedIssue(summary)
		if row, read := rows[summary.Key]; read {
			fact.Links, fact.LinksKnown = intake.DetailLinks(row)
			fact.Labels = row.Labels
			fact.CancelledCloseSeq = row.CancelledCloseSeq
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
		levelRead := recovery != nil && issue != nil && issue.Project == w.dispatchProject && fact.LinksKnown &&
			issue.Behind(fact.Seq) && !issueStale(*issue, summary) && !record.OutOfWorkflow(issue.Status)
		if !fact.AdmissionBound() && !levelRead {
			if recorded := records[fact.Key]; recorded != nil {
				standing = append(standing, fact)
				if !boot && w.taskIssues != nil && recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) {
					unseen = append(unseen, fact)
				}
			}
			continue
		}
		recorded := records[fact.Key]
		if fact.AdmissionBound() && w.taskIssues != nil && recorded != nil && recorded.Parent != nil && *recorded.Parent == fact.Parent &&
			recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			settled, err := w.recoverListedTaskChildTodo(ctx, fact)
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
		if fact.AdmissionBound() && fact.Parent == "" && recorded != nil {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			recoverClose := recorded.VerifiedClosedRoot()
			if !recoverClose && recorded.TaskRootNeedsHistory(fact.Seq) {
				closed, err := intake.ReadUnobservedTaskClose(ctx, w.dispatch.EventsPage, fact.Key, recorded.LastDispatchSeq, fact.Seq)
				if errors.Is(err, intake.ErrTaskRootMembershipChanged) {
					continue
				}
				if err != nil {
					w.log.Warn("could not verify the status history of the root before admitting it", "issue", fact.Key, "error", err)
					w.taskIssues.deferRead(hint)
					continue
				}
				recoverClose = closed.Event != 0
				if !recoverClose {
					if recovery != nil {
						current, read := recovery.readDetail(ctx, w, summary, true)
						if !read {
							continue
						}
						if current.Parent != nil {
							recovery.owe(fact.Key)
							continue
						}
						fact.Links, fact.LinksKnown = intake.DetailLinks(current)
						fact.Labels = current.Labels
						fact.CancelledCloseSeq = current.CancelledCloseSeq
					} else {
						current, err := w.taskRootIssueAt(ctx, fact.Key, w.dispatchProject, fact.Status, fact.Seq)
						if err != nil {
							w.log.Warn("could not confirm root membership before admitting it", "issue", fact.Key, "error", err)
							w.taskIssues.deferRead(hint)
							continue
						}
						if current.Parent != nil || !current.HandedOver {
							continue
						}
					}
					fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: fact.Seq}
				}
			}
			if recoverClose {
				if !w.taskIssues.offer(ctx, hint, w.taskIssues.retryAfter(w.life, hint)) && ctx.Err() == nil {
					w.taskIssues.deferRead(hint)
				}
				continue
			}
		}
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
			fact.TodoMoveSeq = todo.move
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
	for _, summary := range folds {
		row, read := rows[summary.Key]
		if err := w.applyCommittedTaskFoldWithRow(ctx, records[summary.Key], summary.LastSeq, row, read); err != nil {
			w.log.Warn("could not reconcile a committed child fold", "issue", summary.Key, "error", err)
			if w.taskIssues != nil {
				w.taskIssues.deferRead(intake.IssueHint{Issue: summary.Key, Revision: summary.LastSeq, Reload: true})
			}
		}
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
	reconcile := w.admission.Recover
	if boot {
		reconcile = w.admission.Reconcile
	}
	settle := func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		return reconcile(ctx, tx, candidates, intake.NoBarrier(), intake.DispatchConsumerPosition{})
	}
	if recovery != nil && (len(candidates) > 0 || len(retained) > 0) {
		read, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
		target, position, err := w.consumers.ReconcileDispatch(read)
		cancel()
		if err != nil {
			return err
		}
		if !position.Reached(target) {
			candidates = append(candidates, retained...)
			retained = nil
		}
		settle = func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			return w.admission.Recover(ctx, tx, candidates, target, position)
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
	changed, err := w.changedPriorities(ctx, slices.Concat(standing, candidates))
	if err != nil {
		return err
	}
	if err := w.recordPriorities(ctx, changed); err != nil {
		return err
	}
	return store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := blockers.Reconcile(ctx, tx, w.records, w.dispatchProject, summaries); err != nil {
			return err
		}
		if boot {
			if err := w.holdForCatchUp(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := settle(ctx, tx); err != nil {
			return err
		}
		w.admission.QueueRetainedListings(ctx, retained)
		return nil
	})
}

type taskListingRecovery struct {
	rows       map[string]dispatch.Issue
	owe        func(string)
	unanswered bool
}

func (r *taskListingRecovery) readDetails(ctx context.Context, w *workflowRuntime, listed []dispatch.IssueSummary, records map[string]*record.Issue) []dispatch.IssueSummary {
	byKey := make(map[string]dispatch.IssueSummary)
	for _, summary := range listed {
		issue := records[summary.Key]
		if issue == nil || issue.Project != w.dispatchProject || !issue.Behind(summary.LastSeq) {
			continue
		}
		// The root's history proof must confirm membership after reading the history.
		if summary.Status == "todo" && summary.HandedOver && summary.Parent == nil && issue.TaskRootNeedsHistory(summary.LastSeq) {
			continue
		}
		byKey[summary.Key] = summary
	}
	refused := make(map[string]bool)
	for _, key := range slices.Sorted(maps.Keys(byKey)) {
		if _, read := r.readDetail(ctx, w, byKey[key], false); !read {
			refused[key] = true
		}
	}
	if len(refused) == 0 {
		return listed
	}
	return slices.DeleteFunc(slices.Clone(listed), func(summary dispatch.IssueSummary) bool {
		return refused[summary.Key]
	})
}

func (r *taskListingRecovery) readDetail(ctx context.Context, w *workflowRuntime, summary dispatch.IssueSummary, recheck bool) (dispatch.Issue, bool) {
	key := summary.Key
	row, read := r.rows[key]
	var err error
	if !read || recheck {
		if r.unanswered {
			r.owe(key)
			return dispatch.Issue{}, false
		}
		read, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
		row, err = w.taskRootIssueAt(read, key, w.dispatchProject, summary.Status, summary.LastSeq)
		cancel()
	}
	if err == nil && (row.HandedOver != summary.HandedOver || (row.Parent == nil) != (summary.Parent == nil) ||
		intake.ParentKey(row.Parent) != intake.ParentKey(summary.Parent)) {
		err = fmt.Errorf("Dispatch details of %s do not cover its listing at revision %d", key, summary.LastSeq)
	}
	if err != nil {
		var transient *dispatch.TransientError
		r.unanswered = r.unanswered || errors.As(err, &transient)
		r.owe(key)
		w.log.Warn("could not read the details of a listed issue; the issue is read again", "issue", key, "revision", summary.LastSeq, "error", err)
		return dispatch.Issue{}, false
	}
	r.rows[key] = row
	return row, true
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
	if snapshot.Revision != fact.Seq || snapshot.Status != fact.Status || fact.LinksKnown && snapshot.Labeled != fact.HandedOver {
		w.taskIssues.deferRead(intake.IssueHint{Issue: fact.Key, Revision: snapshot.Revision, Reload: true})
		return nil
	}
	if taskSnapshotStops(snapshot) {
		_, err := w.taskIssues.recoverTaskStop(ctx, snapshot, fact)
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

func (w *workflowRuntime) changedPriorities(ctx context.Context, listed []intake.DispatchIssue) ([]intake.DispatchIssue, error) {
	keys := make([]string, len(listed))
	for i := range listed {
		keys[i] = listed[i].Key
	}
	issues, err := store.ReadOnly(ctx, w.pool, "read the priorities of the listed issues", func(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
		return w.records.IssuesOf(ctx, tx, w.dispatchProject, keys)
	})
	if err != nil {
		return nil, err
	}
	records := recordsByKey(issues)
	var changed []intake.DispatchIssue
	for _, fact := range listed {
		shown := records[fact.Key]
		if shown == nil || record.OutOfWorkflow(shown.Status) || !shown.ShowPriority(fact.Priority, fact.Resolved, fact.Seq) {
			continue
		}
		var confirmed bool
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			confirmed, err = w.records.ConfirmPriority(ctx, tx, *shown)
			return err
		}); err != nil {
			return nil, err
		}
		if !confirmed {
			changed = append(changed, fact)
		}
	}
	return changed, nil
}

func (w *workflowRuntime) recordPriorities(ctx context.Context, shown []intake.DispatchIssue) error {
	if len(shown) == 0 {
		return nil
	}
	return store.TransactKept(ctx, w.pool, "record the priorities Dispatch shows", func(ctx context.Context, tx pgx.Tx) error {
		for _, fact := range shown {
			stored, err := w.records.Issue(ctx, tx, fact.Key)
			if err != nil {
				return fmt.Errorf("read %s to record the priorities Dispatch shows: %w", fact.Key, err)
			}
			if stored == nil || stored.Project != w.dispatchProject || record.OutOfWorkflow(stored.Status) ||
				stored.Outdates(record.ReadSeq, fact.Seq) || !stored.ShowPriority(fact.Priority, fact.Resolved, fact.Seq) {
				continue
			}
			if err := w.engine.WriteIssue(ctx, tx, *stored); err != nil {
				return fmt.Errorf("record the priorities Dispatch shows of %s: %w", fact.Key, err)
			}
		}
		return nil
	})
}

func (w *workflowRuntime) recordEventPriorities(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
	if !hint.Priority || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	fact, err := intake.ReadTaskIssueFact(ctx, w.dispatch.IssueEvent, hint)
	if err != nil {
		return err
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		return fmt.Errorf("Dispatch event %d of %s carries no issue", hint.Event, hint.Issue)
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
	return w.recordPriorities(ctx, []intake.DispatchIssue{issue})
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

func (w *workflowRuntime) recoverListedTaskChildTodo(ctx context.Context, fact intake.DispatchIssue) (bool, error) {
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
	return w.taskIssues.recoverTaskChildTodo(ctx, snapshot)
}

func (w *workflowRuntime) listingHoldsStoppedTodo(ctx context.Context, recorded record.Issue, upTo int64) ([]intake.IssueHint, error) {
	if recorded.StoppedBy == "" || claim.IsTreeRoot(recorded.Key, recorded.Tree) {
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
	return w.applyCommittedTaskFoldWithRow(ctx, recorded, revision, dispatch.Issue{}, false)
}

func (w *workflowRuntime) applyCommittedTaskFoldWithRow(ctx context.Context, recorded *record.Issue, revision int64, current dispatch.Issue, read bool) error {
	if recorded == nil || recorded.Project != w.dispatchProject ||
		!canReadFold(*recorded, record.DoneStatus) || !recorded.Behind(revision) {
		return nil
	}
	if !read {
		var err error
		current, err = w.dispatch.IssueRow(ctx, recorded.Key)
		if dispatch.Missing(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the closed issue %s from Dispatch: %w", recorded.Key, err)
		}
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
	kind := "fold-close"
	if change.FoldedCloseSeq == 0 {
		fact.CancelledCloseSeq, kind = change.CancelledCloseSeq, "cancelled-close"
	}
	// The committed event decides the close. The current row supplies its issue fields.
	fact.Observed = false
	fact, err = w.prepareIssueOn(ctx, fact, recorded, true)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("%s:%s:%d", kind, recorded.Key, fact.Seq)
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", id, fact, w.handlers...)
	return err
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
