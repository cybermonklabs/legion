package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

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
	w.forgetFirstTodos(records, ancestry)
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
	below := make(map[string]string)
	keys := make(map[string]struct{})
	for key, issue := range records {
		_, slotted := holders[key]
		if issue.Project == w.dispatchProject && !record.OutOfWorkflow(issue.Status) &&
			(!slotted || issue.Status == "todo" || issue.Phase == phase.Admitted || issue.Answered()) {
			keys[key] = struct{}{}
		}
	}
	for _, summary := range listed {
		if w.taskIssues != nil && w.taskIssues.holdListingDuringStatusReplay(summary.Key) {
			keys[summary.Key] = struct{}{}
			continue
		}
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
		readTask := w.taskSnapshotOnce(fact.Key)
		if recorded := records[fact.Key]; recorded != nil && (recorded.Behind(fact.Seq) || !rootLostItsLabel(recorded, fact)) {
			var err error
			if fact, err = w.readTaskBinding(ctx, readTask, fact, *recorded); err != nil {
				w.log.Warn("could not read whether a task binds the listed root; the issue reconcile reads it again", "issue", fact.Key, "error", err)
				w.taskIssues.deferAdmissionRead(fact.Key)
				continue
			}
		}
		recorded, waits := records[fact.Key], false
		if w.taskIssues != nil && recorded != nil && recorded.Project == w.dispatchProject && (claim.IsTreeRoot(recorded.Key, recorded.Tree) ||
			recorded.Parent == nil && fact.Parent == "" && fact.AdmissionBound() && recorded.Behind(fact.Seq)) && awaitsTodo(*recorded, fact) {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			events, err := w.listingHoldsTodo(ctx, *recorded, fact)
			if err != nil {
				w.log.Warn("could not read whether the stopped issue's todo waits for its own event; the issue reconcile reads it again", "issue", fact.Key, "error", err)
				w.taskIssues.deferAdmissionRead(fact.Key)
			}
			if len(events) > 0 {
				w.offerListedEvents(ctx, events, hint, func(rest []intake.IssueHint) { w.taskIssues.deferReplay(rest, hint) })
			}
			waits = err != nil || len(events) > 0
		}
		if !fact.AdmissionBound() || rootLostItsLabel(recorded, fact) {
			if recorded != nil {
				standing = append(standing, fact)
				if !waits && !boot && w.taskIssues != nil && recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) {
					unseen = append(unseen, fact)
				}
			}
			continue
		}
		if waits {
			continue
		}
		if w.taskIssues != nil && (recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree)) && w.stopHoldsListedTodo(ctx, records, ancestry, recorded, &fact, below) {
			continue
		}
		if w.taskIssues != nil && recorded != nil && recorded.Parent != nil && *recorded.Parent == fact.Parent &&
			recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			settled, err := w.recoverListedTaskChildTodo(ctx, readTask, fact)
			if err != nil {
				w.log.Warn("could not settle the child before admitting its listed todo", "issue", fact.Key, "error", err)
				if recorded.StoppedBy != "" && !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
					w.taskIssues.deferAdmissionRead(fact.Key)
				} else {
					w.oweListed(*recorded, fact, err)
					w.taskIssues.deferAdmissionRead(fact.Key)
				}
				continue
			}
			if settled {
				continue
			}
			if !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
				events, err := w.listingHoldsTodo(ctx, *recorded, fact)
				if err != nil {
					w.log.Warn("could not read whether the stopped child's todo waits for its own event; the issue reconcile reads it again", "issue", fact.Key, "error", err)
					w.taskIssues.deferAdmissionRead(fact.Key)
					continue
				}
				if len(events) > 0 {
					w.offerListedEvents(ctx, events, hint, func(rest []intake.IssueHint) { w.taskIssues.deferReplay(rest, hint) })
					continue
				}
			}
		}
		if boot && recorded != nil && nothingStarts(*recorded, fact) {
			w.log.Warn("Dispatch shows this root at todo, and it stands with no stop and no run: nothing starts it until a person parks it and sets it to todo again",
				"issue", fact.Key, "seq", fact.Seq)
		}
		readLog := w.rootLogReadOnce(recorded)
		if recorded != nil && !fact.TaskBound {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			recoverClose := recorded.VerifiedClosedRoot()
			if !recoverClose && recorded.TaskRootNeedsHistory(fact.Seq) {
				closed, err := intake.ReadUnobservedTaskClose(ctx, readLog, fact.Key, recorded.LastDispatchSeq, fact.Seq)
				if err != nil {
					w.log.Warn("could not verify the status history of the root before admitting it", "issue", fact.Key, "error", err)
					w.taskIssues.deferAdmissionRead(fact.Key)
					continue
				}
				recoverClose = closed.Event != 0
				if !recoverClose {
					current, err := w.taskRootIssueAt(ctx, fact.Key, w.dispatchProject, fact.Status, fact.Seq)
					if err != nil {
						w.log.Warn("could not confirm root membership before admitting it", "issue", fact.Key, "error", err)
						w.taskIssues.deferAdmissionRead(fact.Key)
						continue
					}
					if !current.HandedOver {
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
			change, todo, err := w.listingProof(ctx, recorded, fact, w.taskIssues != nil)
			if err == nil && len(todo.replay) > 0 {
				w.replayListedEvents(ctx, todo.replay, intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}, todo.orderedReplay)
				continue
			}
			if err != nil || todo.move == 0 {
				w.log.Warn("a listing re-admits no issue whose Dispatch event log proves no move back to todo; it reads the issue again",
					"issue", fact.Key, "listed", fact.Seq, "recorded", recorded.LastDispatchSeq, "error", err)
				if w.taskIssues != nil {
					w.taskIssues.deferRead(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
					if err != nil {
						w.taskIssues.deferAdmissionRead(fact.Key)
					}
				}
				continue
			}
			fact.TodoMoveSeq, fact.FirstLabelSeq = todo.move, todo.label
			attributeListedChange(&fact, change)
			fact.ListedTodoByPerson = change != nil && change.Seq == todo.move && change.Person() != ""
		} else if recorded != nil && (unprovenTodoChild(*recorded, fact) || staleTodoChild(*recorded, fact)) {
			todo, err := w.unprovenTodoMove(ctx, *recorded, fact)
			if err != nil || todo.refused {
				if err != nil {
					w.log.Warn("could not read the event log of a todo child whose move back to todo nothing proves", "issue", fact.Key, "error", err)
				}
				if w.taskIssues != nil {
					w.taskIssues.deferRead(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
					if err != nil {
						w.taskIssues.deferAdmissionRead(fact.Key)
					}
				}
				continue
			}
			if len(todo.replay) > 0 {
				w.replayListedEvents(ctx, todo.replay, intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}, false)
				continue
			}
			fact.TodoMoveSeq, fact.FirstLabelSeq = todo.move, todo.label
		}
		stranded := recorded != nil && !claim.IsTreeRoot(recorded.Key, recorded.Tree) && recorded.ReadmittedSeq == 0 && treeEnded(records[recorded.Tree])
		if recorded != nil && (fact.TodoMoveSeq <= recorded.ReadmittedSeq || stranded) && w.taskIssues != nil && recorded.Project == w.dispatchProject && (boot || recorded.Behind(fact.Seq)) {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			var passed []intake.IssueHint
			err := intake.ErrTaskLogUnusable
			if (stranded || claim.IsTreeRoot(recorded.Key, recorded.Tree)) && recorded.Behind(fact.Seq) {
				passes := w.listingPassesStopOfRoot
				if stranded {
					passes = w.listingPassesParkBelowEndedTree
				}
				passed, err = passes(ctx, readLog, *recorded, fact)
				if err != nil && !errors.Is(err, intake.ErrTaskLogUnusable) {
					w.log.Warn("could not read whether the listing passes a stop of the root; the issue reconcile reads it again", "issue", fact.Key, "error", err)
					w.taskIssues.deferAdmissionRead(fact.Key)
					continue
				}
			}
			if errors.Is(err, intake.ErrTaskLogUnusable) {
				passed, err = w.listingPassesOwnStop(ctx, *recorded, fact.Seq)
			}
			if err != nil {
				w.log.Warn("could not read whether the listing passes a stop of the issue that the issue worker has not taken", "issue", fact.Key, "error", err)
				w.taskIssues.deferRead(hint)
				w.taskIssues.deferAdmissionRead(fact.Key)
				continue
			}
			if len(passed) > 0 {
				w.replayListedEvents(ctx, passed, hint, false)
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
			w.oweListed(*records[fact.Key], fact, err)
		}
	}
	if err := w.oweTodosBelow(ctx, below, ancestry, boot); err != nil {
		return err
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
		mirrored := summaries
		if boot {
			refilled, err := w.takeDispatchRefill(ctx, tx, listed)
			if err != nil {
				return err
			}
			if refilled {
				mirrored = listed
			}
		}
		typedOnlyIfAsked := blockers.WithNativeAdmission(ctx, func(ctx context.Context, key string) bool {
			_, read := keys[key]
			return read && w.admission.UsesTypedAdmission(ctx, key)
		})
		if err := blockers.Reconcile(typedOnlyIfAsked, tx, w.records, w.dispatchProject, mirrored); err != nil {
			return err
		}
		reconcile := w.admission.Recover
		if boot {
			if err := w.holdForCatchUp(ctx, tx); err != nil {
				return err
			}
			reconcile = w.admission.Reconcile
		}
		if _, err := reconcile(ctx, tx, candidates, intake.NoBarrier(), intake.DispatchConsumerPosition{}); err != nil {
			return err
		}
		w.admission.QueueRetainedListings(ctx, retained)
		return nil
	})
}

func (w *workflowRuntime) stopHoldsListedTodo(ctx context.Context, records map[string]*record.Issue, shown ancestry, recorded *record.Issue, todo *intake.DispatchIssue, below map[string]string) bool {
	unread, stopped, err := w.stopAboveTodo(ctx, records, shown, recorded, todo)
	if err != nil {
		w.log.Warn("could not read whether a stop above a listed todo holds it; the issue reconcile reads it again", "issue", todo.Key, "error", err)
		w.taskIssues.deferAdmissionRead(todo.Key)
		return true
	}
	if unread != "" {
		below[todo.Key] = unread
		return true
	}
	return stopped
}

func (w *workflowRuntime) stopAboveTodo(ctx context.Context, records map[string]*record.Issue, shown ancestry, recorded *record.Issue, todo *intake.DispatchIssue) (unread string, stopped bool, err error) {
	if recorded != nil && treeEnded(records[recorded.Tree]) {
		return "", false, nil
	}
	chain, err := w.chainOf(ctx, shown, todo.Key, todo.Parent)
	if err != nil {
		return "", false, err
	}
	runs := false
	for _, key := range chain {
		above := records[key]
		if leftUnread(above, shown[key]) {
			return key, false, nil
		}
		runs = runs || !treeEnded(above)
	}
	if recorded != nil || !todo.HandedOver && !runs {
		return "", false, nil
	}
	stopped, err = w.firstTodoStopped(ctx, todo)
	return "", stopped, err
}

func (w *workflowRuntime) todoWaitsForStopAbove(ctx context.Context, todo *intake.DispatchIssue) (bool, error) {
	records, shown, err := w.listingAncestry(ctx, nil)
	if err != nil {
		return false, err
	}
	recorded := records[todo.Key]
	if recorded != nil && claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return false, nil
	}
	above, _, err := w.stopAboveTodo(ctx, records, shown, recorded, todo)
	if err != nil || above == "" {
		return false, err
	}
	w.log.Info("workflow: a todo waits for a stop above it that the daemon has not taken", "issue", todo.Key, "sequence", todo.Seq, "above", above)
	w.wakeIssueReconcile(above)
	w.wakeIssueReconcile(todo.Key)
	return true, nil
}

func (w *workflowRuntime) listingPassesParkBelowEndedTree(ctx context.Context, read eventPageRead, recorded record.Issue, listed intake.DispatchIssue) ([]intake.IssueHint, error) {
	missed, _, err := intake.ReadTaskMissedStops(ctx, read, recorded.Key, rootLogUnread(recorded), listed.Seq, intake.IssueHint{})
	if err != nil || !slices.ContainsFunc(missed, func(event intake.TaskMissedEvent) bool {
		return event.Lifecycle != nil && event.Lifecycle.Change.Parked
	}) {
		return nil, err
	}
	return w.listingPassesStopOfRoot(ctx, read, recorded, listed)
}

func treeEnded(top *record.Issue) bool {
	return top == nil || top.StoppedBy != "" || record.OutOfWorkflow(top.Status)
}

type firstTodo struct {
	seq, resumed int64
	stop         string
}

func (w *workflowRuntime) firstTodoStopped(ctx context.Context, todo *intake.DispatchIssue) (bool, error) {
	w.issueReconcileMu.Lock()
	read := w.firstTodos[todo.Key]
	w.issueReconcileMu.Unlock()
	if read.seq != todo.Seq {
		stop, resumed, err := intake.FirstTodoHeldBy(ctx, w.dispatch.EventsPage, todo.Key, todo.Seq)
		if errors.Is(err, intake.ErrTaskLogUnusable) {
			w.log.Warn("workflow: a listed todo starts its issue though Dispatch's log does not show whether a stop is newer", "issue", todo.Key, "sequence", todo.Seq, "error", err)
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if stop != "" {
			w.log.Info("workflow: a listed todo starts nothing, since a stop is newer than it; the next todo starts the issue",
				"issue", todo.Key, "sequence", todo.Seq, "stop", stop)
		}
		read = firstTodo{seq: todo.Seq, resumed: resumed, stop: stop}
		w.issueReconcileMu.Lock()
		if w.firstTodos == nil {
			w.firstTodos = make(map[string]firstTodo)
		}
		w.firstTodos[todo.Key] = read
		w.issueReconcileMu.Unlock()
	}
	todo.TodoMoveSeq = max(todo.TodoMoveSeq, read.resumed)
	return read.stop != "", nil
}

func (w *workflowRuntime) forgetFirstTodos(records map[string]*record.Issue, shown ancestry) {
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	maps.DeleteFunc(w.firstTodos, func(key string, _ firstTodo) bool { return records[key] != nil || shown[key].Status != "todo" })
}

func (w *workflowRuntime) oweTodosBelow(ctx context.Context, below map[string]string, shown ancestry, boot bool) error {
	for _, key := range slices.Sorted(maps.Keys(below)) {
		above := below[key]
		recorded, err := w.recordOf(ctx, above)
		if err != nil {
			return err
		}
		if !leftUnread(recorded, shown[above]) {
			w.wakeIssueReconcile(key)
			continue
		}
		w.log.Info("workflow: a listed todo waits for a stop above it that the daemon has not taken", "issue", key, "above", above)
		owe := w.taskIssues.deferAdmissionRead
		if boot {
			owe = w.wakeIssueReconcile
		}
		owe(above)
		owe(key)
	}
	return nil
}

func rootLostItsLabel(recorded *record.Issue, listed intake.DispatchIssue) bool {
	return recorded != nil && (recorded.HandedOver || recorded.StoppedBy != "") && !listed.HandedOver && claim.IsTreeRoot(recorded.Key, recorded.Tree)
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
	closed := !snapshot.Open && fact.Status == record.DoneStatus
	if !closed && !taskSnapshotStops(snapshot) {
		if snapshot.Open && snapshot.Parent != nil {
			if _, _, err := w.taskIssues.foldTaskChildTodo(ctx, snapshot, false); err != nil {
				return err
			}
		}
		return w.recordRootParent(ctx, fact)
	}
	takes, err := w.taskIssues.takesStops(ctx, snapshot)
	if err != nil {
		return err
	}
	if takes {
		stopped, err := w.taskIssues.recoverTaskStop(ctx, snapshot, fact, &missedStopScan{})
		switch {
		case closed && errors.Is(err, intake.ErrTaskLogUnusable):
			w.log.Warn("workflow: a close that the listing shows is taken with no stop before it",
				"issue", fact.Key, "sequence", fact.Seq, "error", err)
		case err != nil:
			return err
		case !closed:
			return w.recordRootParent(ctx, fact)
		case stopped:
			return nil
		}
	}
	fact.Type = "issue.closed"
	fact.VerifiedCloseAt, err = w.listedVerifiedClose(ctx, snapshot, fact)
	switch {
	case errors.Is(err, intake.ErrTaskLogUnusable):
		w.log.Warn("workflow: a close that the listing shows is taken with no word of its checks",
			"issue", fact.Key, "sequence", fact.Seq, "error", err)
	case err != nil:
		return err
	}
	if fact.TaskCloseWorkers, err = w.heldTaskCloseWorkers(ctx, snapshot, fact.VerifiedCloseAt != nil); err != nil {
		return err
	}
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

func (w *workflowRuntime) recordEventPriorities(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	if !hint.Priority || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	issue, err := w.issueAfterEvent(ctx, snapshot, hint, readEvent)
	if err != nil {
		return err
	}
	return w.recordPriorities(ctx, []intake.DispatchIssue{issue})
}

func (w *workflowRuntime) issueAfterEvent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) (intake.DispatchIssue, error) {
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
	if err != nil {
		return intake.DispatchIssue{}, err
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		return intake.DispatchIssue{}, fmt.Errorf("Dispatch event %d of %s carries no issue", hint.Event, hint.Issue)
	}
	if snapshot.Revision > issue.Seq {
		shown, err := w.issueShownAt(ctx, snapshot)
		shown.ParentKnown = issue.ParentKnown
		return shown, err
	}
	return issue, nil
}

func (w *workflowRuntime) issueShownAt(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (intake.DispatchIssue, error) {
	current, err := w.dispatch.IssueRow(ctx, snapshot.Issue)
	if err != nil {
		return intake.DispatchIssue{}, err
	}
	if current.Key != snapshot.Issue || current.LastSeq < snapshot.Revision {
		return intake.DispatchIssue{}, fmt.Errorf("Dispatch shows %s at revision %d, behind its workflow at %d", current.Key, current.LastSeq, snapshot.Revision)
	}
	return intake.ObservedIssue(current), nil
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

func (w *workflowRuntime) recoverListedTaskChildTodo(ctx context.Context, read taskSnapshotRead, fact intake.DispatchIssue) (bool, error) {
	snapshot, err := read(ctx)
	if err != nil {
		return false, err
	}
	if snapshot.Issue != fact.Key || snapshot.Project != w.dispatchProject || snapshot.Revision < fact.Seq {
		return false, fmt.Errorf("Dispatch workflow does not cover the listed todo of %s at revision %d", fact.Key, fact.Seq)
	}
	if !snapshot.Open || snapshot.Parent != nil && snapshot.Parent.Issue != fact.Parent {
		return true, nil
	}
	if snapshot.Status != "todo" {
		_, _, err := w.taskIssues.foldTaskChildTodo(ctx, snapshot, false)
		return true, err
	}
	if snapshot.Parent == nil {
		return snapshot.Revision > fact.Seq, nil
	}
	return w.taskIssues.recoverTaskChildTodo(ctx, snapshot, w.dispatch.IssueEvent)
}

func (w *workflowRuntime) listedVerifiedClose(ctx context.Context, snapshot dispatch.WorkflowSnapshot, listed intake.DispatchIssue) (*time.Time, error) {
	recorded, err := w.recordOf(ctx, listed.Key)
	if err != nil || recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return nil, err
	}
	var closedAt *time.Time
	if recorded.VerifiedClosedRoot() {
		closedAt = recorded.ClosedOnChecksAt
	}
	if people := snapshot.People; people != nil && people.Status.Changed != nil && !recorded.Behind(people.Status.Changed.Sequence) {
		return closedAt, nil
	}
	if snapshot.Parent != nil {
		return nil, nil
	}
	last, err := intake.ReadLastTaskClose(ctx, w.dispatch.EventsPage, listed.Key, recorded.LastDispatchSeq, listed.Seq)
	switch {
	case err != nil:
		return nil, err
	case last == nil:
		return closedAt, nil
	}
	return last.VerifiedCloseAt, nil
}

func (w *workflowRuntime) oweListed(recorded record.Issue, listed intake.DispatchIssue, err error) {
	if err != nil && !errors.Is(err, intake.ErrTaskLogUnusable) && claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		w.taskIssues.deferAdmissionRead(listed.Key)
		return
	}
	w.taskIssues.deferRead(intake.IssueHint{Issue: listed.Key, Revision: listed.Seq, Reload: true})
}

func awaitsTodo(recorded record.Issue, listed intake.DispatchIssue) bool {
	if claim.IsTreeRoot(recorded.Key, recorded.Tree) && (!listed.HandedOver || record.OutOfWorkflow(listed.Status)) {
		return false
	}
	return recorded.StoppedBy != "" || recorded.VerifiedClosedRoot() && listed.TaskBound || recorded.Status == record.DoneStatus && listed.Status != "todo"
}

func nothingStarts(recorded record.Issue, listed intake.DispatchIssue) bool {
	return recorded.Readmittable() && recorded.StoppedBy == "" && dispatch.Parked(recorded.Status) && recorded.DispatchStatus == "todo" && !recorded.Behind(listed.Seq)
}

func (w *workflowRuntime) listingHoldsTodo(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue) ([]intake.IssueHint, error) {
	if !awaitsTodo(recorded, listed) {
		return nil, nil
	}
	after := recorded.LastDispatchSeq
	if claim.IsTreeRoot(recorded.Key, recorded.Tree) && recorded.StopSeq > 0 {
		after = recorded.StopSeq
	}
	log, err := w.dispatch.EventsAfter(ctx, recorded.Key, after)
	if err != nil {
		return nil, fmt.Errorf("read the event log of %s after %d for a todo of the stopped issue: %w", recorded.Key, after, err)
	}
	entries, err := decodeEventLog(w.dispatchProject, recorded.Key, log)
	if err != nil {
		return nil, err
	}
	// A session's own todo of an issue it stopped clears that stop only through the issue worker's
	// custody write (ResumeOwnStop), so it too waits for its own event.
	var held string
	if recorded.StoppedBy == recorded.Key {
		if held, err = w.ownStopActor(ctx, recorded.Key); err != nil {
			return nil, err
		}
	}
	var events []intake.IssueHint
	controllerReopens := recorded.Status == record.DoneStatus
	for i, entry := range entries {
		if entry.seq > listed.Seq {
			break
		}
		if entry.seq <= after {
			continue
		}
		notice, err := ownStopNotice(log[i])
		if err != nil {
			return nil, err
		}
		asked := false
		if entry.issue != nil && entry.issue.DaemonActor && entry.issue.StatusChanged && entry.issue.Status == "todo" {
			if asked, err = w.taskIssues.personMayHaveAskedTodo(ctx, *entry.issue); err != nil {
				return nil, err
			}
		}
		if entry.issue != nil {
			entry.issue.TaskBound = listed.TaskBound
		}
		switch issue := entry.issue; {
		case notice:
			events = append(events, intake.IssueHint{Issue: recorded.Key, Kind: intake.StopReachedEventType, Event: entry.id, Revision: entry.seq})
		case issue != nil && (recorded.StopSeq == 0 || recorded.TodoClearsHold(entry.seq)) &&
			(asked || issue.StatusChanged && workflow.TodoMoveClearsStop(recorded, *issue) || controllerReopens && workflow.ControllerMovesToTodo(*issue) ||
				held != "" && sessionTodoActor(recorded, *issue, entry.seq) == held):
			events = append(events, intake.IssueHint{Issue: recorded.Key, Kind: issue.Type, Event: entry.id, Revision: entry.seq, Lifecycle: true})
		}
		controllerReopens = controllerReopens && (!recorded.VerifiedClosedRoot() || entry.issue == nil || !entry.issue.StatusChanged)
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

func (w *workflowRuntime) taskGrantRevision(ctx context.Context, client *dispatch.HTTPClient, r record.SlotReservation) (int64, error) {
	if !r.MoveToActive {
		return client.CheckIssueAdmission(ctx, r.Issue, r.Revision, r.ID, false)
	}
	if r.LocalRevision > r.Revision {
		return moveToActive(ctx, client, r)
	}
	var revision int64
	var cleanupErr error
	err := intake.WriteOwnStatus(ctx, w.pool, w.records, intake.OwnWrite{
		Asker: record.OwnWriteAsker{Issue: r.Issue, ReadingSeq: r.Revision, Status: "in_progress",
			Operation: "legion:admission:" + r.ID},
		RetakesSameWrite: true,
		Send: func(asker record.OwnWriteAsker, _ bool) (bool, error) {
			if w.beforeAdmissionMove != nil {
				if err := w.beforeAdmissionMove(ctx, asker.Issue, asker.Operation); err != nil {
					return false, err
				}
			}
			var err error
			revision, err = moveToActive(ctx, client, r)
			return revision == 0 && err == nil, err
		},
		DropFailed: func(_ record.OwnWriteAsker, err error) { cleanupErr = err },
	})
	return revision, errors.Join(err, cleanupErr)
}

func moveToActive(ctx context.Context, client *dispatch.HTTPClient, r record.SlotReservation) (int64, error) {
	revision, err := client.CheckIssueAdmission(ctx, r.Issue, r.Revision, r.ID, true)
	if err != nil || revision != 0 {
		return revision, err
	}
	return moveLandedUnderTheFormerKey(ctx, client, r)
}

func moveLandedUnderTheFormerKey(ctx context.Context, client *dispatch.HTTPClient, r record.SlotReservation) (int64, error) {
	page, err := client.EventsPage(ctx, r.Issue, r.Revision)
	if dispatch.Missing(err) || err == nil && len(page.Events) == 0 {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	firstEvent, err := intake.NewestStatusChangeUpTo(page.Events[:1], math.MaxInt64)
	if err != nil || firstEvent == nil || !firstEvent.DaemonActor || firstEvent.Status != "in_progress" {
		return 0, err
	}
	return firstEvent.Seq, nil
}
