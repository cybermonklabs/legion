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
	records, ancestry, err := w.listingAncestry(ctx, listed)
	if err != nil {
		return err
	}
	readAncestorReopen := w.taskAncestorReopenReader(listed)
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
		if recorded := records[fact.Key]; w.taskIssues != nil && recorded != nil && takesAncestorReopen(*recorded, fact, w.dispatchProject) {
			reopen, err := readAncestorReopen(ctx, *recorded)
			if err != nil {
				w.log.Warn("could not read whether Dispatch's parent-status rule reopened the issue; the issue reconcile reads it again", "issue", fact.Key, "error", err)
				w.taskIssues.deferAdmissionRead(fact.Key)
				continue
			}
			fact = reopen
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
		if w.taskIssues != nil && recorded != nil && recorded.Parent == nil && fact.Parent == "" && recorded.StoppedBy != "" &&
			recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) {
			// A stopped root's own todo waits for its own event, as a stopped child's does: a listing that
			// took its revision while the stop holds would leave that event outdated, so the root would stay
			// done at its old generation once the issue worker's custody write clears the stop. A snapshot
			// reload does not hand over that todo while the stop is recorded, so a read that fails here is
			// owed to the issue reconcile, which decides the root again, and a replay that fails keeps its
			// events.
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
			recorded.Project == w.dispatchProject && recorded.Behind(fact.Seq) && !fact.AncestorReopened() {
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
		if fact.Parent == "" && recorded != nil && !fact.AncestorReopened() {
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
		if w.taskIssues != nil {
			fact.ReopenedAncestors, err = w.readReopenedAncestors(ctx, fact, records, readAncestorReopen)
			if err != nil {
				w.log.Warn("could not read the ancestors of the listed todo; the issue reconcile reads it again", "issue", fact.Key, "error", err)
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
		// UsesTypedAdmission reads an issue this pass did not ask Dispatch about as native, which is
		// right for admission. A refill also writes such issues, a closed one for example: each keeps
		// the blockers its listing shows.
		asked := blockers.WithNativeAdmission(ctx, func(ctx context.Context, key string) bool {
			_, read := keys[key]
			return read && w.admission.UsesTypedAdmission(ctx, key)
		})
		if err := blockers.Reconcile(asked, tx, w.records, w.dispatchProject, mirrored); err != nil {
			return err
		}
		// The catch-up hold comes after the priorities: their WriteIssue derives the phase that
		// record.CatchesUp reads (workflow.derivedStanding).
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

// takesAncestorReopen reports whether a listing of a recorded issue at an active status past its record
// can be the parent-status rule's reopen (INFRA-3570 R41): a closed handed-over root, or a closed member
// of a tree under the parent it had, neither stopped. The listing reads the issue's history for it.
func takesAncestorReopen(recorded record.Issue, fact intake.DispatchIssue, project string) bool {
	if recorded.Project != project || recorded.StoppedBy != "" || !dispatch.ActiveStatus(fact.Status) || !recorded.Behind(fact.Seq) {
		return false
	}
	if recorded.Parent == nil {
		return recorded.Readmittable() && fact.Parent == "" && fact.HandedOver
	}
	return !claim.IsTreeRoot(recorded.Key, recorded.Tree) && recorded.Phase == phase.Done && *recorded.Parent == fact.Parent
}

type taskAncestorReopenRead func(context.Context, record.Issue) (intake.DispatchIssue, error)

func (w *workflowRuntime) taskAncestorReopenReader(listed []dispatch.IssueSummary) taskAncestorReopenRead {
	rows := make(map[string]dispatch.IssueSummary, len(listed))
	for _, row := range listed {
		rows[row.Key] = row
	}
	type answer struct {
		fact intake.DispatchIssue
		err  error
	}
	reads := make(map[string]answer)
	return func(ctx context.Context, recorded record.Issue) (intake.DispatchIssue, error) {
		if read, ok := reads[recorded.Key]; ok {
			return read.fact, read.err
		}
		read := func() (intake.DispatchIssue, error) {
			row, ok := rows[recorded.Key]
			if !ok {
				current, err := w.dispatch.IssueRow(ctx, recorded.Key)
				if err != nil {
					return intake.DispatchIssue{}, fmt.Errorf("read reopened ancestor %s: %w", recorded.Key, err)
				}
				row = summaryOf(current)
			}
			fact := intake.ListedIssue(row)
			if takesAncestorReopen(recorded, fact, w.dispatchProject) {
				seq, err := intake.ReadTaskAncestorReopen(ctx, w.dispatch.EventsPage, fact.Key, recorded.LastDispatchSeq, fact.Seq)
				if err != nil {
					return intake.DispatchIssue{}, fmt.Errorf("read reopen history of %s: %w", fact.Key, err)
				}
				fact.AncestorReopenSeq = seq
			}
			return fact, nil
		}
		fact, err := read()
		reads[recorded.Key] = answer{fact, err}
		return fact, err
	}
}

func (w *workflowRuntime) readReopenedAncestors(ctx context.Context, fact intake.DispatchIssue, records map[string]*record.Issue,
	read taskAncestorReopenRead) ([]intake.DispatchIssue, error) {
	child := records[fact.Key]
	if fact.Status != "todo" || child == nil || child.Project != w.dispatchProject || !child.Behind(fact.Seq) ||
		claim.IsTreeRoot(child.Key, child.Tree) || fact.Parent != intake.ParentKey(child.Parent) {
		return nil, nil
	}
	var ancestors []*record.Issue
	seen := make(map[string]bool)
	for parent := fact.Parent; parent != "" && parent != child.Tree && !seen[parent]; {
		seen[parent] = true
		ancestor := records[parent]
		if ancestor == nil || ancestor.Tree != child.Tree || ancestor.Project != w.dispatchProject {
			break
		}
		if ancestor.Phase == phase.Done && ancestor.StoppedBy == "" {
			ancestors = append(ancestors, ancestor)
		}
		parent = intake.ParentKey(ancestor.Parent)
	}
	if root := records[child.Tree]; root != nil && root.Project == w.dispatchProject &&
		root.Readmittable() && root.Parent == nil && root.StoppedBy == "" {
		ancestors = append(ancestors, root)
	}

	var reopened []intake.DispatchIssue
	for _, ancestor := range slices.Backward(ancestors) {
		observed, err := read(ctx, *ancestor)
		if err != nil {
			return nil, err
		}
		if !observed.HasAncestorReopen() {
			continue
		}
		observed, owesFollow := w.prepareRecorded(ctx, observed, ancestor, false, nil)
		if owesFollow {
			w.requestFollowOf(observed.Key)
		}
		reopened = append(reopened, observed)
	}
	return reopened, nil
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
	return w.taskIssues.recoverTaskChildTodo(ctx, snapshot, w.dispatch.IssueEvent)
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
