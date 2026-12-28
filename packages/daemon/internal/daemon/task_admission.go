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
		if w.taskIssues != nil && recorded != nil && recorded.Parent != nil && *recorded.Parent == fact.Parent &&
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
			held, err := w.listingHoldsStoppedTodo(ctx, *recorded, fact.Seq)
			if err != nil {
				w.log.Warn("could not read whether the stopped child's todo waits for its own event", "issue", fact.Key, "error", err)
				w.taskIssues.deferRead(hint)
				continue
			}
			if held != nil {
				w.replayStoppedTodo(ctx, *held, hint)
				continue
			}
			notices, err := w.heldStopNotices(ctx, *recorded, fact.Seq)
			if err != nil {
				w.log.Warn("could not read the stop notices after the stopped child's record", "issue", fact.Key, "error", err)
				w.taskIssues.deferRead(hint)
				continue
			}
			if len(notices) > 0 {
				w.replayListedStops(ctx, notices, hint)
				continue
			}
		}
		if fact.Parent == "" && recorded != nil {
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
	return store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		w.priorityReads.note(issue.Key, issue.Seq)
		return w.recordListedPriorities(ctx, tx, []intake.DispatchIssue{issue})
	})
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

// listingHoldsStoppedTodo answers whether the listing holds a stopped child at its record: the
// child's event log names, after the record and up to the listing, a todo that releases the stop
// (workflow.StoppedTodoEvent: a person's move, or the controller's move of a child). It returns the
// lifecycle hint of the first such stored event, by its id and sequence, or nil. The issue worker
// clears the stop as it applies that event (applyTaskLifecycle), and the workflow re-admits the
// child from it. A listing that took that revision first would leave the event outdated, and the
// child at its old generation once the stop clears. E6's listing route reads the same todo
// (listed_writes.go applyStoppedTodo); there the workflow clears the stop, here only the issue
// worker does, so this listing holds, and replayStoppedTodo hands the event to the issue worker.
// This is one order that gives the R36 cross-project-stop result (ACME-2); that run's logs do not
// prove it was the order there.
//
// Only a todo later than the event that holds the child in its own log holds (TodoClearsHold). A
// todo made before the stop leaves the hold, and the listing goes on. Where the walk marked the
// child (StopSeq 0) and its own issue.stopped notice of the holding stop is unapplied in the log
// after the record, the listing holds there and hands that notice to the issue worker, which
// records its sequence (HoldStopSeq): a listing that took the notice's revision would leave no
// later todo able to clear the hold. The next listing hands over a todo later than the notice.
// Where the record names no holding event and the log after the record shows no holding notice
// before the todo, the listing hands the todo over: the issue worker reads the issue's whole log
// for the holding event (existingHoldOf) and clears the hold only on a todo after it.
//
// Upgrade limit: a record that a read advanced to the todo's revision before this hold existed
// stays there; a hold cannot step it back. A raw log entry names no asker, so the daemon's own
// todo a person asked for (PersonAskedOwnStatus) does not hold.
func (w *workflowRuntime) listingHoldsStoppedTodo(ctx context.Context, recorded record.Issue, upTo int64) (*intake.IssueHint, error) {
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
	for i, entry := range entries {
		if entry.seq > upTo {
			break
		}
		if entry.seq <= recorded.LastDispatchSeq {
			continue
		}
		if recorded.StopSeq == 0 {
			holding, err := holdingStopNotice(w.dispatchProject, recorded, log[i])
			if err != nil {
				return nil, err
			}
			if holding {
				return &intake.IssueHint{Issue: recorded.Key, Kind: intake.StopReachedEventType, Event: entry.id, Revision: entry.seq}, nil
			}
		}
		if issue := entry.issue; issue != nil && (recorded.StopSeq == 0 || recorded.TodoClearsHold(entry.seq)) && workflow.StoppedTodoEvent(recorded, *issue) {
			return &intake.IssueHint{Issue: recorded.Key, Kind: issue.Type, Event: entry.id, Revision: entry.seq, Lifecycle: true}, nil
		}
	}
	return nil, nil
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
	return ok && stop.By == recorded.StoppedBy, nil
}

// replayStoppedTodo hands the stored todo the listing holds at to the issue worker, as the stream
// delivers it (configureIntake: HandoffIssue): the worker reads the event back from Dispatch by key
// and id, checks its sequence and type (intake.ReadTaskIssueLifecycle), and applies it on the
// lifecycle path (applyTaskLifecycle). Its stream delivery may be lost, and no other route applies
// an ordinary parked child's todo: the snapshot recovery (recoverTaskChildTodo) takes only a reopen
// with retained check results. The event's id fences the apply (processed_events), so a delivery
// that also arrives applies nothing more. Where the event cannot be read or applied, the stop and
// the hold stay, and the issue is read and listed again (deferRead). The event may also be the
// child's own unapplied issue.stopped notice of the holding stop, which the worker applies as a
// delivered notice (applyStopReached).
func (w *workflowRuntime) replayStoppedTodo(ctx context.Context, todo, listed intake.IssueHint) {
	queue := w.taskIssues
	replayed := func(err error) {
		if err != nil && w.life.Err() == nil {
			w.log.Warn("could not replay the stopped child's own todo; the listing holds it and reads the issue again",
				"issue", todo.Issue, "event", todo.Event, "seq", todo.Revision, "error", err)
			queue.deferRead(listed)
		}
	}
	if !queue.offer(ctx, todo, replayed) && ctx.Err() == nil {
		w.log.Warn("could not schedule the replay of the stopped child's own todo; the listing reads the issue again",
			"issue", todo.Issue, "event", todo.Event, "seq", todo.Revision)
		queue.deferRead(listed)
	}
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
