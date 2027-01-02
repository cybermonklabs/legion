package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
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
	return w.reconcileReadTaskAdmission(ctx, listed, nil, boot, nil)
}

func (w *workflowRuntime) reconcileReadTaskAdmission(ctx context.Context, listed []dispatch.IssueSummary,
	reads map[string]dispatch.Issue, boot bool, owe func(string),
) error {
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
	var standingReads []standingStatusRead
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
				// A stopped root's missed todo that a later in_progress move hides from the listing still
				// waits for its own event, as on an admission-bound listing below, where the issue worker
				// takes that todo: on an open, labelled, unparked listing of a root that never began. A
				// begun root's later move supersedes its todo (applyLifecycleEventShown), and a close or a
				// later stop applies through the unseen status below, so its todo would be offered for ever.
				if w.taskIssues != nil && stoppedRootListedBehind(recorded, fact, w.dispatchProject) && fact.HandedOver &&
					fact.Status != record.DoneStatus && !dispatch.Parked(fact.Status) {
					hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
					events, err := w.listingHoldsStoppedTodo(ctx, *recorded, fact.Seq)
					if err != nil {
						w.log.Warn("could not read whether the stopped root's todo waits for its own event; the issue reconcile reads it again", "issue", fact.Key, "error", err)
						w.taskIssues.deferAdmissionRead(fact.Key)
						continue
					}
					if len(events) > 0 {
						w.offerListedEvents(ctx, events, hint, func(rest []intake.IssueHint) { w.taskIssues.deferReplay(rest, hint) })
						continue
					}
				}
				standing = append(standing, fact)
				if owe != nil && w.taskIssues != nil && w.canTakeStandingStatus(recorded, fact) {
					read, covered, err := w.readStandingStatus(ctx, *recorded, fact, reads[fact.Key])
					if err != nil {
						if ctx.Err() != nil {
							return ctx.Err()
						}
						w.log.Warn("workflow: could not read an issue's history before recording its status; the issue reconcile reads it again", "issue", fact.Key, "error", err)
						owe(fact.Key)
						continue
					}
					if covered {
						standingReads = append(standingReads, standingStatusRead{before: *recorded, read: read})
						continue
					}
				}
				if !boot && w.taskIssues != nil && recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) {
					unseen = append(unseen, fact)
				}
			}
			continue
		}
		recorded := records[fact.Key]
		if w.taskIssues != nil && recorded != nil && stoppedRootListedBehind(recorded, fact, w.dispatchProject) {
			// A stopped root's own todo waits for its own event, as a stopped child's does: a listing that
			// took its revision while the stop holds would leave that event outdated, so the root would stay
			// done at its old generation once the issue worker's custody write clears the stop. That holds
			// also where the listing shows the root under a new parent, which is no stop (R36). A read that
			// fails here is owed to the issue reconcile, whose snapshot reload hands a root's missed todo to
			// the custody write (recoverMissedTaskStop), and a replay that fails keeps its events.
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			events, err := w.listingHoldsStoppedTodo(ctx, *recorded, fact.Seq)
			if err != nil {
				w.log.Warn("could not read whether the stopped root's todo waits for its own event; the issue reconcile reads it again", "issue", fact.Key, "error", err)
				w.taskIssues.deferAdmissionRead(fact.Key)
				continue
			}
			if len(events) > 0 {
				w.offerListedEvents(ctx, events, hint, func(rest []intake.IssueHint) { w.taskIssues.deferReplay(rest, hint) })
				continue
			}
		}
		if w.taskIssues != nil && recorded != nil && recorded.Parent != nil && *recorded.Parent == fact.Parent &&
			recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			settled, err := w.recoverListedTaskChildTodo(ctx, fact)
			if err != nil {
				w.log.Warn("could not settle the child before admitting its listed todo", "issue", fact.Key, "error", err)
				if recorded.StoppedBy != "" {
					w.taskIssues.deferAdmissionRead(fact.Key)
				} else {
					w.taskIssues.deferReads(hint, err)
				}
				continue
			}
			if settled {
				continue
			}
			events, err := w.listingHoldsStoppedTodo(ctx, *recorded, fact.Seq)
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
		if fact.Parent == "" && recorded != nil {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			recoverClose := recorded.VerifiedClosedRoot()
			if !recoverClose && recorded.TaskRootNeedsHistory(fact.Seq) && w.taskIssues != nil {
				snapshot, err := w.taskIssues.workflowSnapshot(ctx, fact.Key)
				if err == nil && snapshot.Issue == fact.Key && snapshot.Project == recorded.Project &&
					snapshot.Revision == fact.Seq {
					snapshot = workflowReadmissionForIssue(snapshot, recorded)
					close := snapshotVerifiedRootClose(snapshot)
					recoverClose = close != nil && close.Seq > recorded.LastDispatchSeq
				}
			}
			if !recoverClose && recorded.TaskRootNeedsHistory(fact.Seq) {
				closed, err := intake.ReadUnobservedTaskClose(ctx, w.dispatch.EventsPage, fact.Key, recorded.LastDispatchSeq, fact.Seq)
				if errors.Is(err, intake.ErrTaskRootMembershipChanged) {
					continue
				}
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
			change, todo, err := w.listingProof(ctx, recorded, fact)
			if err != nil || todo.move == 0 {
				w.log.Warn("a listing re-admits no issue whose Dispatch event log proves no move back to todo; it reads the issue again",
					"issue", fact.Key, "listed", fact.Seq, "recorded", recorded.LastDispatchSeq, "error", err)
				if w.taskIssues != nil {
					w.taskIssues.deferReads(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}, err)
				}
				continue
			}
			if len(todo.replay) > 0 {
				w.replayListedStops(ctx, todo.replay, intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true})
				continue
			}
			fact.TodoMoveSeq = todo.move
			fact.ListedTodoByPerson = change != nil && change.Seq == todo.move && change.Person() != ""
		} else if recorded != nil && (unprovenTodoChild(*recorded, fact) || staleTodoChild(*recorded, fact)) {
			todo, err := w.unprovenTodoMove(ctx, *recorded, fact)
			if err != nil || todo.refused {
				if err != nil {
					w.log.Warn("could not read the event log of a todo child whose move back to todo nothing proves", "issue", fact.Key, "error", err)
				}
				if w.taskIssues != nil {
					w.taskIssues.deferReads(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}, err)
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
				w.taskIssues.deferReads(hint, err)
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
	preparedParents := make(map[string]bool)
	for _, fact := range candidates {
		preparedParents[fact.Key] = len(fact.AncestryReads) != 0
	}
	for _, fact := range retained {
		preparedParents[fact.Key] = len(fact.AncestryReads) != 0
	}
	var queued []record.Issue
	for key := range keys {
		if issue := records[key]; issue != nil && !preparedParents[key] && needsAdmissionParents(*issue) {
			queued = append(queued, *issue)
		}
	}
	ctx = admit.WithQueuedRootReads(ctx, w.readQueuedRootParents(ctx, ancestry, queued))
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
	if !boot {
		w.readOrderForPass(ctx, listingOrderLimit)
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
		for _, standing := range standingReads {
			if err := w.takeStandingStatus(ctx, tx, standing, owe); err != nil {
				return fmt.Errorf("record the status shown by the read of %s: %w", standing.read.Key, err)
			}
		}
		return nil
	})
}

type standingStatusRead struct {
	before record.Issue
	read   intake.DispatchIssue
}

func (w *workflowRuntime) canTakeStandingStatus(issue *record.Issue, read intake.DispatchIssue) bool {
	return issue != nil && issue.Project == w.dispatchProject && issue.Key == read.Key &&
		issue.LastDispatchSeq > 0 && issue.Behind(read.Seq) && issue.StoppedBy == "" &&
		issue.HandedOver && read.HandedOver && intake.ParentKey(issue.Parent) == read.Parent &&
		!record.OutOfWorkflow(issue.Status) && !record.OutOfWorkflow(issue.DispatchStatus) &&
		read.Status != "" && read.Status != "todo" && !record.OutOfWorkflow(read.Status) &&
		issue.DispatchStatus != read.Status
}

func (w *workflowRuntime) readStandingStatus(ctx context.Context, before record.Issue, listed intake.DispatchIssue, row dispatch.Issue) (intake.DispatchIssue, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancel()
	if row.Key == "" {
		var err error
		row, err = w.dispatch.IssueRow(ctx, listed.Key)
		if err != nil {
			return intake.DispatchIssue{}, false, err
		}
	}
	if row.Project != w.dispatchProject {
		return intake.DispatchIssue{}, false, fmt.Errorf("Dispatch read %s in project %s, expected %s", row.Key, row.Project, w.dispatchProject)
	}
	read := intake.ObservedIssue(row)
	if read.Seq != listed.Seq || read.Status != listed.Status || !w.canTakeStandingStatus(&before, read) {
		return intake.DispatchIssue{}, false, fmt.Errorf("Dispatch did not show the standing issue %s at listed revision %d", listed.Key, listed.Seq)
	}
	snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, read.Key)
	if err != nil {
		return intake.DispatchIssue{}, false, err
	}
	sameIssue := snapshot.Issue == read.Key && snapshot.Project == w.dispatchProject
	if sameIssue && snapshot.Revision > read.Seq {
		return read, false, nil
	}
	if !sameIssue || !snapshot.Open || !snapshot.Labeled ||
		snapshot.Revision != read.Seq || snapshot.Status != read.Status ||
		(snapshot.Parent != nil && snapshot.Parent.Issue != read.Parent) {
		return intake.DispatchIssue{}, false, fmt.Errorf("Dispatch did not confirm the open issue %s at revision %d", read.Key, read.Seq)
	}
	covered, err := intake.StandingStatusReadCoversHistory(ctx, w.dispatch.EventsPage, read.Key, before.LastDispatchSeq, read.Seq)
	return read, covered, err
}

func (w *workflowRuntime) takeStandingStatus(ctx context.Context, tx pgx.Tx, standing standingStatusRead, owe func(string)) error {
	before, read := standing.before, standing.read
	issue, err := w.records.Issue(ctx, tx, read.Key)
	if err != nil || !w.canTakeStandingStatus(issue, read) {
		return err
	}
	if issue.LastDispatchSeq != before.LastDispatchSeq || issue.Tree != before.Tree || issue.Generation != before.Generation {
		owe(read.Key)
		return nil
	}
	locked, err := w.records.LockCurrentIssue(ctx, tx, *issue)
	if err != nil {
		return err
	}
	if !locked {
		owe(read.Key)
		return nil
	}
	by, _, err := w.records.IssueStop(ctx, tx, read.Key)
	if err != nil || by != "" {
		return err
	}
	pending, err := intake.PendingOwnWriteThrough(ctx, tx, w.pool.InFlight(), read.Key, read.Seq)
	if err != nil {
		return err
	}
	if pending != nil {
		owe(read.Key)
		return nil
	}
	issue.Title, issue.DispatchStatus, issue.LastDispatchSeq = read.Title, read.Status, read.Seq
	return w.engine.WriteIssue(ctx, tx, *issue)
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
		_, err := w.taskIssues.recoverTaskStop(ctx, snapshot, fact, &missedStopScan{})
		return err
	}
	if snapshot.Open && snapshot.Parent != nil {
		_, _, err := w.taskIssues.foldTaskChildTodo(ctx, snapshot, false)
		return err
	}
	if snapshot.Open && intake.TaskReadmissionFact(snapshot) != nil {
		local, err := w.recordOf(ctx, fact.Key)
		if err != nil {
			return err
		}
		snapshot = workflowReadmissionForIssue(snapshot, local)
		if intake.TaskReadmissionFact(snapshot) != nil && local != nil && claim.IsTreeRoot(local.Key, local.Tree) &&
			(snapshotPersonTodo(snapshot) != nil || snapshotVerifiedRootClose(snapshot) != nil) {
			return w.taskIssues.recoverMissedTaskStop(ctx, snapshot, snapshot.Revision, 0, &missedStopScan{}, fromCursor)
		}
	}
	if snapshot.Open || fact.Status != record.DoneStatus {
		return nil
	}
	fact.Type = "issue.closed"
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
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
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
	ctx, advanced, err := w.admission.ReadTaskGrantChecks(ctx, reservations)
	if err != nil || len(advanced) == 0 {
		return ctx, err
	}
	checked := make([]record.Issue, 0, len(advanced))
	for _, r := range reservations {
		if advanced[r.Issue] != 0 {
			checked = append(checked, record.Issue{Key: r.Issue, Project: r.Project, Tree: r.Tree})
		}
	}
	return admit.WithQueuedRootReads(ctx, w.readQueuedRootParents(ctx, make(ancestry), checked)), nil
}

func (w *workflowRuntime) recoverListedTaskChildTodo(ctx context.Context, fact intake.DispatchIssue) (bool, error) {
	snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, fact.Key)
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
		if snapshot.Revision > fact.Seq {
			w.taskIssues.deferAdmissionRead(fact.Key)
			return true, nil
		}
		return false, nil
	}
	return w.taskIssues.recoverTaskChildTodo(ctx, snapshot, w.dispatch.IssueEvent)
}

// stoppedRootListedBehind says that fact lists recorded, a stopped root, past its record, where the
// issue worker takes the root's held todo from the listing's replay. That is a listing at todo with no
// parent, and else only a root that never began (TaskRootNeedsHistory), whose todo no later move
// supersedes: a listing under a new parent, of a root with a Dispatch parent outside its Legion tree,
// or at a later in_progress. A begun root's todo that a later move supersedes the worker leaves
// (applyLifecycleEventShown), or clears its stop while admission still asks for its history, so its
// listing records as before.
func stoppedRootListedBehind(recorded *record.Issue, fact intake.DispatchIssue, project string) bool {
	if recorded.StoppedBy == "" || recorded.Project != project || !recorded.Behind(fact.Seq) {
		return false
	}
	if recorded.Parent == nil && fact.Parent == "" && fact.AdmissionBound() {
		return true
	}
	return claim.IsTreeRoot(recorded.Key, recorded.Tree) && !recorded.TaskRootNeedsHistory(fact.Seq)
}

func (w *workflowRuntime) listingHoldsStoppedTodo(ctx context.Context, recorded record.Issue, upTo int64) ([]intake.IssueHint, error) {
	if recorded.StoppedBy == "" {
		return nil, nil
	}
	if w.taskIssues != nil && recorded.Parent == nil && claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		snapshot, err := w.taskIssues.workflowSnapshot(ctx, recorded.Key)
		snapshot = workflowReadmissionForIssue(snapshot, &recorded)
		readmission := intake.TaskReadmissionFact(snapshot)
		if err == nil && snapshot.Issue == recorded.Key && snapshot.Project == recorded.Project && snapshot.Revision == upTo &&
			readmission != nil && snapshotRecoversTaskLifecycle(snapshot, recorded) {
			verifiedClose := recorded.VerifiedClosedRoot()
			if verifiedClose && snapshot.Open && snapshot.Status == "todo" && snapshot.Labeled &&
				snapshotVerifiedRootClose(snapshot) != nil && readmission.Todo != nil && readmission.Todo.Seq > recorded.LastDispatchSeq {
				return nil, nil
			}
			todo := snapshotPersonTodo(snapshot)
			if !verifiedClose && todo != nil && todo.Seq > recorded.LastDispatchSeq && recorded.TodoClearsHold(todo.Seq) {
				return w.untakenEvents(ctx, []intake.IssueHint{
					{Issue: recorded.Key, Kind: "issue.updated", Event: todo.ID, Revision: todo.Seq, Lifecycle: true},
				})
			}
		}
	}
	log, err := w.dispatch.EventsAfter(ctx, recorded.Key, recorded.LastDispatchSeq)
	if err != nil {
		return nil, fmt.Errorf("read the event log of %s after %d for a todo of the stopped child: %w", recorded.Key, recorded.LastDispatchSeq, err)
	}
	entries, err := decodeEventLog(w.dispatchProject, recorded.Key, log)
	if err != nil {
		return nil, err
	}
	// A session's own todo of a child it stopped clears that stop only through the issue worker's
	// custody write (ResumeOwnStop), so it too waits for its own event.
	var held string
	if recorded.StoppedBy == recorded.Key {
		if held, err = w.ownStopActor(ctx, recorded.Key); err != nil {
			return nil, err
		}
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
		case issue != nil && (recorded.StopSeq == 0 || recorded.TodoClearsHold(entry.seq)) &&
			(workflow.StoppedTodoEvent(recorded, *issue) || held != "" && sessionTodoActor(recorded, *issue, entry.seq) == held):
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

func (w *workflowRuntime) readPlacementParents(ctx context.Context, issue record.Issue) (intake.AncestryRead, error) {
	row, err := w.readPlacementIssue(ctx, issue)
	if err != nil {
		return intake.AncestryRead{}, err
	}
	return w.readAncestry(ctx, make(ancestry), issue.Key, issue.Project, intake.ParentKey(row.Parent), row.LastSeq), nil
}

func (w *workflowRuntime) readPlacementIssue(ctx context.Context, issue record.Issue) (dispatch.Issue, error) {
	row, err := w.dispatch.IssueRow(ctx, issue.Key)
	if err != nil {
		return dispatch.Issue{}, err
	}
	if row.Key != issue.Key || row.Project != issue.Project || row.LastSeq < issue.LastDispatchSeq || row.LastSeq <= 0 {
		return dispatch.Issue{}, fmt.Errorf("Dispatch has not shown the current state of %s at revision %d", issue.Key, issue.LastDispatchSeq)
	}
	return row, nil
}

func (w *workflowRuntime) placementParentsCurrent(ctx context.Context, tx pgx.Tx, issue record.Issue, read intake.AncestryRead) (bool, error) {
	if !read.Complete || read.Seq < issue.LastDispatchSeq || read.Parent != intake.ParentKey(issue.Parent) ||
		issue.Key != issue.Tree && !slices.Contains(read.Chain, issue.Tree) {
		return false, nil
	}
	return w.records.CheckDispatchParentReads(ctx, tx, read.Parents)
}

var errReservedParentageUnread = errors.New("the reserved status write waits for current Dispatch parentage")

func (w *workflowRuntime) checkAdmissionMoveParentage(ctx context.Context, r record.SlotReservation) (bool, error) {
	before, err := w.recordOf(ctx, r.Issue)
	if err != nil {
		return false, err
	}
	if before == nil || before.Tree != r.Tree || before.Generation != r.Generation || before.StoppedBy != "" {
		return false, nil
	}
	if before.Phase != phase.Admitted || before.Readmitted() != nil {
		return true, nil
	}
	read, err := w.readPlacementParents(ctx, *before)
	if err != nil {
		return false, err
	}
	if !read.Complete || read.Seq < max(r.Revision, r.LocalRevision) {
		return false, errReservedParentageUnread
	}
	return store.ReadOnly(ctx, w.pool, "check the parentage of the reserved issue before its status write", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		issue, err := w.records.Issue(ctx, tx, r.Issue)
		if err != nil || issue == nil || issue.StoppedBy != "" || issue.Tree != before.Tree || issue.Generation != before.Generation {
			return false, err
		}
		var reserved bool
		if err := tx.QueryRow(ctx, `select exists (select from admission_slot_reservations where issue = $1 and id = $2::uuid)`,
			r.Issue, r.ID).Scan(&reserved); err != nil || !reserved {
			return false, err
		}
		if read.Seq < issue.LastDispatchSeq {
			return false, errReservedParentageUnread
		}
		current, err := w.records.CheckDispatchParentReads(ctx, tx, read.Parents)
		if err != nil {
			return false, err
		}
		if !current {
			return false, errReservedParentageUnread
		}
		if read.Parent != intake.ParentKey(issue.Parent) || issue.Key != issue.Tree && !slices.Contains(read.Chain, issue.Tree) {
			return false, nil
		}
		if issue.Key != issue.Tree || len(read.Chain) == 0 {
			return true, nil
		}
		chain, err := w.engine.Ancestry(ctx, tx, *issue, read.Chain)
		if err != nil || len(chain) == 0 {
			return err == nil, err
		}
		live, err := record.LiveAncestor(ctx, w.records, tx, issue.Project, chain, w.gatedSteps)
		return !live, err
	})
}

func (w *workflowRuntime) taskGrantRevision(ctx context.Context, client *dispatch.HTTPClient, r record.SlotReservation) (int64, error) {
	if !r.MoveToActive {
		return client.CheckIssueAdmission(ctx, r.Issue, r.Revision, r.ID, false)
	}
	if r.LocalRevision > r.Revision {
		if allowed, err := w.checkAdmissionMoveParentage(ctx, r); err != nil || !allowed {
			return 0, err
		}
		return moveToActive(ctx, client, r)
	}
	var revision int64
	var cleanupErr error
	err := intake.WriteOwnStatus(ctx, w.pool, w.records, intake.OwnWrite{
		Asker: record.OwnWriteAsker{Issue: r.Issue, ReadingSeq: r.Revision, Status: "in_progress",
			Operation: "legion:admission:" + r.ID},
		RetakesSameWrite: true,
		Send: func(asker record.OwnWriteAsker, recorded bool) (bool, error) {
			if w.beforeAdmissionMove != nil {
				if err := w.beforeAdmissionMove(ctx, asker.Issue, asker.Operation); err != nil {
					return false, err
				}
			}
			if allowed, err := w.checkAdmissionMoveParentage(ctx, r); err != nil || !allowed {
				return recorded, err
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
