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
	return w.reconcileReadTaskAdmission(ctx, listed, nil, boot, nil)
}

func (w *workflowRuntime) reconcileReadTaskAdmission(ctx context.Context, listed []dispatch.IssueSummary,
	reads map[string]dispatch.Issue, boot bool, owe func(string),
) error {
	records, ancestry, err := w.listingAncestry(ctx, listed)
	if err != nil {
		return err
	}
	snapshots := make(map[string]taskSnapshotRead)
	snapshotFor := func(key string) taskSnapshotRead {
		if snapshots[key] == nil {
			snapshots[key] = w.taskSnapshotOnce(key)
		}
		return snapshots[key]
	}
	readAncestorRow, readAncestorSummary, readAncestorReopen := w.taskAncestorReopenReader(listed, snapshotFor)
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
	var retained, standing []intake.DispatchIssue
	var unseen []unseenListing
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
		readTask := snapshotFor(fact.Key)
		recorded, waits := records[fact.Key], false
		if w.taskIssues != nil && takesAncestorReopen(recorded, fact, w.dispatchProject) {
			reopen, err := readAncestorReopen(ctx, fact.Key, recorded)
			if err != nil {
				w.log.Warn("could not read whether Dispatch's parent-status rule reopened the issue; the issue reconcile reads it again", "issue", fact.Key, "error", err)
				w.taskIssues.deferAdmissionRead(fact.Key)
				continue
			}
			fact = reopen
		}
		if recorded != nil && (recorded.Behind(fact.Seq) || !rootLostItsLabel(recorded, fact)) {
			var err error
			if fact, err = w.readTaskBinding(ctx, readTask, fact, *recorded); err != nil {
				w.log.Warn("could not read whether a task binds the listed root; the issue reconcile reads it again", "issue", fact.Key, "error", err)
				w.taskIssues.deferAdmissionRead(fact.Key)
				continue
			}
		}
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
		if !waits && fact.HasAncestorReopen() && fact.TaskBoundKnown && fact.TaskBound {
			prepared, err := w.prepareListed(ctx, records, ancestry, fact, boot)
			if err != nil {
				return fmt.Errorf("prepare reopened member %s: %w", fact.Key, err)
			}
			retained = append(retained, prepared)
			continue
		}
		if !fact.AdmissionBound() || rootLostItsLabel(recorded, fact) {
			if recorded != nil {
				standing = append(standing, fact)
				if owe != nil && w.taskIssues != nil && w.canTakeStandingStatus(recorded, fact) {
					read, covered, err := w.readStandingStatus(ctx, *recorded, fact, reads[fact.Key])
					switch {
					case err != nil && ctx.Err() != nil:
						return ctx.Err()
					case errors.Is(err, intake.ErrTaskLogUnusable):
						w.log.Warn("workflow: an issue's history cannot be used before recording its status; the listing decides it alone", "issue", fact.Key, "error", err)
					case err != nil:
						w.log.Warn("workflow: could not read an issue's history before recording its status; the issue reconcile reads it again", "issue", fact.Key, "error", err)
						owe(fact.Key)
						continue
					case covered:
						standingReads = append(standingReads, standingStatusRead{before: *recorded, read: read})
						continue
					}
				}
				if !waits && !boot && w.taskIssues != nil && recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) {
					unseen = append(unseen, unseenListing{fact: fact, read: readTask})
				}
			}
			continue
		}
		if waits {
			continue
		}
		var chain []string
		if w.taskIssues != nil && admit.NeedsReopenedAncestors(fact, recorded) && recorded != nil &&
			recorded.Project == w.dispatchProject && !claim.IsTreeRoot(recorded.Key, recorded.Tree) &&
			fact.Parent == intake.ParentKey(recorded.Parent) {
			chain, err = dispatchChain(ctx, ancestry, fact.Key, fact.Parent, readAncestorRow)
			held := false
			if err == nil {
				held, err = w.takeListedTodoBeforeLabelStop(ctx, fact, recorded, chain, records, readAncestorSummary, readTask)
			}
			if err != nil {
				w.log.Warn("could not read a listed todo and its ancestors before admission", "issue", fact.Key, "error", err)
				w.taskIssues.deferAdmissionRead(fact.Key)
				continue
			}
			if held {
				continue
			}
		}
		if w.taskIssues != nil && recorded != nil && recorded.Parent != nil && *recorded.Parent == fact.Parent &&
			recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) && !fact.AncestorReopened() {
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
		pastLog := false
		if recorded != nil && !fact.TaskBound && !fact.AncestorReopened() {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			recoverClose := recorded.VerifiedClosedRoot()
			if !recoverClose && recorded.Parent == nil && fact.Parent == "" && recorded.TaskRootNeedsHistory(fact.Seq) && w.taskIssues != nil {
				snapshot, err := readTask(ctx)
				if err == nil && snapshot.Issue == fact.Key && snapshot.Project == recorded.Project &&
					snapshot.Revision == fact.Seq {
					snapshot = workflowReadmissionForIssue(snapshot, recorded)
					close := snapshotVerifiedRootClose(snapshot)
					recoverClose = close != nil && close.Seq > recorded.LastDispatchSeq
				}
			}
			if !recoverClose && recorded.TaskRootNeedsHistory(fact.Seq) {
				closed, err := intake.ReadUnobservedTaskClose(ctx, readLog, fact.Key, recorded.LastDispatchSeq, fact.Seq)
				// A root with a parent takes each later stop from its log alone, so the listing stands for a history
				// that the log cannot return and carries the record past it.
				pastLog = linkedRootPastLog(recorded, err)
				if err != nil && !pastLog {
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
			var replay taskSnapshotRead
			if w.taskIssues != nil {
				replay = readTask
			}
			change, todo, err := w.listingProof(ctx, recorded, fact, replay)
			if err == nil && len(todo.replay) > 0 {
				w.replayListedEvents(ctx, todo.replay, intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}, todo.orderedReplay)
				continue
			}
			if err != nil || todo.move == 0 {
				w.log.Warn("a listing re-admits no issue whose Dispatch event log proves no move back to todo; it reads the issue again",
					"issue", fact.Key, "listed", fact.Seq, "recorded", recorded.LastDispatchSeq, "error", err)
				if w.taskIssues != nil {
					w.taskIssues.deferReads(intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}, err)
				}
				continue
			}
			fact.TodoMoveSeq, fact.FirstLabelSeq = todo.move, todo.label
			attributeListedChange(&fact, change)
			fact.ListedTodoByPerson = change != nil && change.Seq == todo.move && change.Person() != ""
			if pastLog && !fact.ListedTodoByPerson {
				w.log.Warn("a listing re-admits no issue on a todo that may follow a close which its event log cannot return, unless a person set it",
					"issue", fact.Key, "listed", fact.Seq, "recorded", recorded.LastDispatchSeq)
				w.taskIssues.deferAdmissionRead(fact.Key)
				continue
			}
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
				w.replayListedEvents(ctx, todo.replay, intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}, false)
				continue
			}
			fact.TodoMoveSeq, fact.FirstLabelSeq = todo.move, todo.label
		}
		if recorded != nil && fact.TodoMoveSeq <= recorded.ReadmittedSeq && w.taskIssues != nil && recorded.Project == w.dispatchProject && (boot || recorded.Behind(fact.Seq)) {
			hint := intake.IssueHint{Issue: fact.Key, Revision: fact.Seq, Reload: true}
			var passed []intake.IssueHint
			err := intake.ErrTaskLogUnusable
			if claim.IsTreeRoot(recorded.Key, recorded.Tree) && recorded.Behind(fact.Seq) {
				passed, err = w.listingPassesStopOfRoot(ctx, readLog, *recorded, fact)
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
				w.taskIssues.deferReads(hint, err)
				continue
			}
			if len(passed) > 0 {
				w.replayListedEvents(ctx, passed, hint, false)
				continue
			}
		}
		if len(chain) != 0 {
			var readErr error
			fact.ReopenedAncestors, readErr = w.readReopenedAncestors(ctx, chain, records, readAncestorReopen)
			if readErr != nil {
				w.log.Warn("could not read the ancestors of the listed todo; the issue reconcile reads it again", "issue", fact.Key, "error", readErr)
				w.taskIssues.deferAdmissionRead(fact.Key)
				continue
			}
		}
		keys[summary.Key] = struct{}{}
		prepared, err := w.prepareListed(ctx, records, ancestry, fact, boot)
		if err != nil {
			return fmt.Errorf("prepare admission of %s: %w", summary.Key, err)
		}
		summaries = append(summaries, summary)
		if admit.NeedsRetainedListing(records[prepared.Key], prepared) ||
			w.taskIssues != nil && needsReopenTaskBinding(prepared, records[prepared.Key], records[prepared.Parent]) {
			retained = append(retained, prepared)
			continue
		}
		candidates = append(candidates, prepared)
	}
	// A read past a status no delivered event applied takes it from the current facts (R53), before
	// admission decides on the listing.
	for _, listing := range unseen {
		fact := listing.fact
		if err := w.applyUnseenListedStatus(ctx, listing.read, fact); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			w.log.Warn("workflow: could not take a status the listing shows and no delivered event applied; the issue is read again",
				"issue", fact.Key, "sequence", fact.Seq, "status", fact.Status, "error", err)
			w.oweListed(*records[fact.Key], fact, err)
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
	deferBinding := map[string]bool{}
	ready := retained[:0]
	for _, summary := range retained {
		if w.taskIssues != nil && !summary.TaskBoundKnown && needsReopenTaskBinding(summary, records[summary.Key], records[summary.Parent]) {
			parent, err := admit.ReadTaskBoundParent(ctx, summary.Key, summary.Seq)
			if err == nil {
				err = setReopenTaskBinding(&summary, parent)
			}
			if err != nil {
				w.log.Warn("could not read the listed child's task binding; the issue reconcile reads it again",
					"issue", summary.Key, "error", err)
				w.taskIssues.deferAdmissionRead(summary.Key)
				deferBinding[summary.Key] = true
				continue
			}
		}
		if w.admission.UsesTypedAdmission(ctx, summary.Key) {
			summary.Blockers = nil
		}
		ready = append(ready, summary)
	}
	retained = ready
	if len(deferBinding) != 0 {
		summaries = slices.DeleteFunc(summaries, func(summary dispatch.IssueSummary) bool { return deferBinding[summary.Key] })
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

func (w *workflowRuntime) takeListedTodoBeforeLabelStop(ctx context.Context, todo intake.DispatchIssue, stored *record.Issue,
	chain []string, records map[string]*record.Issue, readSummary func(context.Context, string) (dispatch.IssueSummary, error),
	readTask taskSnapshotRead,
) (bool, error) {
	stopping := make(map[string]bool)
	for _, key := range chain {
		row := records[key]
		if row == nil || row.Project != w.dispatchProject || !row.Readmittable() || !row.HandedOver && row.StoppedBy != key {
			continue
		}
		shown, err := readSummary(ctx, key)
		if err != nil {
			return false, err
		}
		if !shown.HandedOver && dispatch.ActiveStatus(shown.Status) {
			stopping[key] = true
		}
	}
	if len(stopping) == 0 {
		return false, nil
	}
	snapshot, err := readTask(ctx)
	if err != nil {
		return false, err
	}
	if snapshot.Issue != todo.Key || snapshot.Project != w.dispatchProject || snapshot.Revision < todo.Seq {
		return false, fmt.Errorf("Dispatch workflow does not cover the listed todo of %s at revision %d", todo.Key, todo.Seq)
	}
	if !snapshot.Open || snapshot.Status != "todo" || snapshot.Parent != nil && snapshot.Parent.Issue != todo.Parent {
		w.taskIssues.deferAdmissionRead(todo.Key)
		return true, nil
	}
	var after int64
	if stored != nil {
		after = stored.LastDispatchSeq
	}
	history, _, err := intake.ReadTaskMissedStops(ctx, w.dispatch.EventsPage, todo.Key, after, snapshot.Revision, intake.IssueHint{})
	if err != nil {
		return false, err
	}
	var move *intake.TaskStopEvent
	var notice *intake.TaskStopNotice
	for _, event := range history {
		if life := event.Lifecycle; life != nil && life.Issue.Status == "todo" {
			move, notice = life, nil
		}
		if stop := event.Notice; stop != nil && stop.Fact.Cause == record.StopLabelRemoved && stopping[stop.Fact.By] {
			notice = stop
		}
	}
	if move == nil || notice == nil {
		return false, nil
	}
	return true, w.taskIssues.applyTodoBeforeLabelStop(ctx, move.Hint.Event, move.Issue, *notice, snapshot)
}

func takesAncestorReopen(recorded *record.Issue, fact intake.DispatchIssue, project string) bool {
	if recorded == nil {
		return fact.HandedOver && fact.UnderParentOfItsProject() && dispatch.ActiveStatus(fact.Status) && fact.Seq > 0
	}
	if recorded.Project != project || recorded.StoppedBy != "" || !dispatch.ActiveStatus(fact.Status) || !recorded.Behind(fact.Seq) {
		return false
	}
	if claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return recorded.Readmittable() && !dispatch.Parked(recorded.Status) && fact.HandedOver &&
			(fact.Parent != "" || recorded.Parent == nil)
	}
	return recorded.Phase == phase.Done && recorded.Parent != nil && *recorded.Parent == fact.Parent
}

func reopenTaskBinding(fact *intake.DispatchIssue, snapshot dispatch.WorkflowSnapshot, project string) error {
	if snapshot.Issue != fact.Key || snapshot.Project != project || snapshot.Revision < fact.Seq || !snapshot.Open {
		return fmt.Errorf("the workflow snapshot for %s does not cover its open revision %d", fact.Key, fact.Seq)
	}
	return setReopenTaskBinding(fact, admit.TaskBoundParent(snapshot))
}

func setReopenTaskBinding(fact *intake.DispatchIssue, parent string) error {
	if parent != "" && parent != fact.Parent {
		return fmt.Errorf("the workflow snapshot for %s binds it to %s instead of %s", fact.Key, parent, fact.Parent)
	}
	fact.TaskBound, fact.TaskBoundKnown = parent != "", true
	return nil
}

func needsReopenTaskBinding(fact intake.DispatchIssue, stored, parent *record.Issue) bool {
	if !admit.NeedsReopenedAncestors(fact, stored) {
		return false
	}
	if stored == nil {
		return parent != nil || len(fact.ReopenedAncestors) != 0
	}
	if claim.IsTreeRoot(stored.Key, stored.Tree) {
		return fact.HandedOver && stored.Readmittable()
	}
	return stored.Phase == phase.Done && (parent == nil || parent.Tree != stored.Tree)
}

type taskAncestorReopenRead func(context.Context, string, *record.Issue) (intake.DispatchIssue, error)

func (w *workflowRuntime) taskAncestorReopenReader(listed []dispatch.IssueSummary, snapshotFor func(string) taskSnapshotRead) (
	func(context.Context, string) (dispatch.Issue, error),
	func(context.Context, string) (dispatch.IssueSummary, error),
	taskAncestorReopenRead,
) {
	rows := make(map[string]dispatch.IssueSummary, len(listed))
	for _, row := range listed {
		rows[row.Key] = row
	}
	// A keyed listing's chain and reopen proof use the same Dispatch observation of each ancestor.
	readRow := func(ctx context.Context, key string) (dispatch.Issue, error) {
		row, err := w.dispatch.IssueRow(ctx, key)
		if err != nil {
			return dispatch.Issue{}, err
		}
		if row.Key != key {
			return dispatch.Issue{}, fmt.Errorf("Dispatch returned issue %q for ancestor %s", row.Key, key)
		}
		rows[key] = summaryOf(row)
		return row, nil
	}
	readSummary := func(ctx context.Context, key string) (dispatch.IssueSummary, error) {
		if row, ok := rows[key]; ok {
			return row, nil
		}
		row, err := readRow(ctx, key)
		return summaryOf(row), err
	}
	type answer struct {
		fact intake.DispatchIssue
		err  error
	}
	reads := make(map[string]answer)
	readReopen := func(ctx context.Context, key string, recorded *record.Issue) (intake.DispatchIssue, error) {
		if read, ok := reads[key]; ok {
			return read.fact, read.err
		}
		read := func() (intake.DispatchIssue, error) {
			row, err := readSummary(ctx, key)
			if err != nil {
				return intake.DispatchIssue{}, fmt.Errorf("read reopened ancestor %s: %w", key, err)
			}
			fact := intake.ListedIssue(row)
			if takesAncestorReopen(recorded, fact, w.dispatchProject) {
				var after int64
				if recorded != nil {
					after = recorded.LastDispatchSeq
				} else {
					snapshot, err := snapshotFor(key)(ctx)
					if err != nil {
						return intake.DispatchIssue{}, fmt.Errorf("read the task binding of unrecorded %s: %w", key, err)
					}
					if err := reopenTaskBinding(&fact, snapshot, w.dispatchProject); err != nil {
						return intake.DispatchIssue{}, err
					}
					if !fact.TaskBound || !snapshot.Labeled || !snapshot.Admission.Eligible {
						return fact, nil
					}
				}
				seq, err := intake.ReadTaskAncestorReopen(ctx, w.dispatch.EventsPage, fact.Key, after, fact.Seq)
				if err != nil {
					return intake.DispatchIssue{}, fmt.Errorf("read reopen history of %s: %w", fact.Key, err)
				}
				fact.AncestorReopenSeq = seq
				if recorded != nil && fact.HasAncestorReopen() && fact.Parent != "" && claim.IsTreeRoot(recorded.Key, recorded.Tree) {
					snapshot, err := snapshotFor(key)(ctx)
					if err != nil {
						return intake.DispatchIssue{}, fmt.Errorf("read the task binding of reopened %s: %w", fact.Key, err)
					}
					if err := reopenTaskBinding(&fact, snapshot, w.dispatchProject); err != nil {
						return intake.DispatchIssue{}, err
					}
					if !fact.TaskBound && intake.ParentKey(recorded.Parent) != fact.Parent {
						fact.AncestorReopenSeq = 0
					}
				}
			}
			return fact, nil
		}
		fact, err := read()
		reads[key] = answer{fact, err}
		return fact, err
	}
	return readRow, readSummary, readReopen
}

func (w *workflowRuntime) readReopenedAncestors(ctx context.Context, chain []string, records map[string]*record.Issue,
	read taskAncestorReopenRead,
) ([]intake.DispatchIssue, error) {
	var reopened []intake.DispatchIssue
	for _, key := range slices.Backward(chain) {
		ancestor := records[key]
		if ancestor != nil && (ancestor.Project != w.dispatchProject || ancestor.StoppedBy != "" ||
			ancestor.Phase != phase.Done && !ancestor.Readmittable()) {
			continue
		}
		observed, err := read(ctx, key, ancestor)
		if err != nil {
			return nil, err
		}
		if !observed.HasAncestorReopen() || observed.TaskBound && !observed.UnderParentOfItsProject() {
			continue
		}
		if ancestor != nil {
			var owesFollow bool
			observed, owesFollow = w.prepareRecorded(ctx, observed, ancestor, false, nil)
			if owesFollow {
				w.requestFollowOf(observed.Key)
			}
		} else {
			observed, err = w.prepareUnrecorded(ctx, observed, false)
			if err != nil {
				return nil, fmt.Errorf("prepare reopened member %s: %w", observed.Key, err)
			}
		}
		reopened = append(reopened, observed)
	}
	return reopened, nil
}

func rootLostItsLabel(recorded *record.Issue, listed intake.DispatchIssue) bool {
	return recorded != nil && (recorded.HandedOver || recorded.StoppedBy != "") && !listed.HandedOver && claim.IsTreeRoot(recorded.Key, recorded.Tree)
}

type unseenListing struct {
	fact intake.DispatchIssue
	read taskSnapshotRead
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
func (w *workflowRuntime) applyUnseenListedStatus(ctx context.Context, read taskSnapshotRead, fact intake.DispatchIssue) error {
	snapshot, err := read(ctx)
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
		} else if snapshot.Open && intake.TaskReadmissionFact(snapshot) != nil {
			local, err := w.recordOf(ctx, fact.Key)
			if err != nil {
				return err
			}
			shown := workflowReadmissionForIssue(snapshot, local)
			if intake.TaskReadmissionFact(shown) != nil && local != nil && claim.IsTreeRoot(local.Key, local.Tree) &&
				(snapshotPersonTodo(shown) != nil || snapshotVerifiedRootClose(shown) != nil) {
				if err := w.taskIssues.recoverMissedTaskStop(ctx, shown, shown.Revision, 0, &missedStopScan{}, fromCursor); err != nil {
					return err
				}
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
		if snapshot.Revision > fact.Seq {
			w.taskIssues.deferAdmissionRead(fact.Key)
			return true, nil
		}
		return false, nil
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
	if snapshot.Parent != nil || recorded.Parent == nil && listed.Parent == "" {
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
	if recorded.StoppedBy != "" && w.taskIssues != nil && recorded.Parent == nil && claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		snapshot, err := w.taskIssues.workflowSnapshot(ctx, recorded.Key)
		snapshot = workflowReadmissionForIssue(snapshot, &recorded)
		readmission := intake.TaskReadmissionFact(snapshot)
		if err == nil && snapshot.Issue == recorded.Key && snapshot.Project == recorded.Project && snapshot.Revision == listed.Seq &&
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
			entry.issue.TaskBound, entry.issue.TaskBoundKnown = listed.TaskBound, listed.TaskBoundKnown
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
