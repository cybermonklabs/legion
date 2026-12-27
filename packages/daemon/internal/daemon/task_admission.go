package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) reconcileTaskAdmissionAtBoot(ctx context.Context) error {
	listed, err := w.dispatch.ListIssues(ctx, w.dispatchProject, nil)
	if err != nil {
		return fmt.Errorf("list Dispatch issues for admission: %w", err)
	}
	return w.reconcileTaskAdmission(ctx, listed, true)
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
	var retained []intake.DispatchIssue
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
		if summary.Status == record.DoneStatus && summary.Parent != nil {
			if err := w.applyCommittedTaskFold(ctx, issue, summary.LastSeq); err != nil {
				w.log.Warn("could not reconcile a committed child fold", "issue", summary.Key, "error", err)
				if w.taskIssues != nil {
					w.taskIssues.deferRead(intake.IssueHint{Issue: summary.Key, Revision: summary.LastSeq, Reload: true})
				}
			}
			if summary.CancelledCloseSeq > 0 {
				summaries = append(summaries, summary)
				if issue == nil {
					candidates = append(candidates, intake.ListedIssue(summary))
				}
			}
		}
		if issue != nil && issue.Project == w.dispatchProject && !record.OutOfWorkflow(issue.Status) {
			keys[summary.Key] = struct{}{}
		}
		fact := intake.ListedIssue(summary)
		if !fact.AdmissionBound() {
			if recorded := records[fact.Key]; recorded != nil && recorded.Project == w.dispatchProject &&
				(recorded.Phase == phase.Done || recorded.Phase == phase.Verifying && recorded.Parent == nil) &&
				fact.Status == "in_progress" && recorded.Behind(fact.Seq) &&
				(!w.engine.NeedsTaskRootReopen(*recorded) || recorded.DispatchStatus != fact.Status) {
				if err := w.observeParentStatusRepair(ctx, fact.Key, recorded.LastDispatchSeq, fact.Seq); err != nil {
					w.log.Warn("could not observe the parent status repair; it will be read again", "issue", fact.Key, "error", err)
					w.oweIssueReconcile(fact.Key)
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
	ctx = w.admission.ReadTaskAdmission(ctx, slices.Sorted(maps.Keys(keys)))
	return store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := blockers.Reconcile(ctx, tx, w.records, w.dispatchProject, summaries); err != nil {
			return err
		}
		reconcile := w.admission.Recover
		if boot {
			reconcile = w.admission.Reconcile
		}
		if _, err := reconcile(ctx, tx, candidates, 0, intake.DispatchConsumerPosition{}); err != nil {
			return err
		}
		w.admission.QueueRetainedListings(ctx, retained)
		return nil
	})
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

func (w *workflowRuntime) observeParentStatusRepair(ctx context.Context, issue string, after, through int64) error {
	fact, id, err := intake.ReadLatestParentStatusRepair(ctx, w.dispatch.EventsPage, issue, after, through)
	if err != nil || id == 0 {
		return err
	}
	snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return err
	}
	if snapshot.Issue != issue || snapshot.Project != w.dispatchProject || snapshot.Revision < fact.Seq {
		return fmt.Errorf("the current workflow does not cover the parent status repair of %s at revision %d", issue, fact.Seq)
	}
	return w.taskIssues.observeParentStatusRepair(ctx, snapshot, id, fact)
}

func (w *workflowRuntime) applyParentStatusRepair(ctx context.Context, id int64, fact intake.DispatchIssue) error {
	write := taskLifecycleWrite(func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, fact.Key)
		if err != nil || issue == nil || issue.Outdates(record.EventSeq, fact.Seq) {
			return err
		}
		if issue.Phase != phase.Done {
			return fmt.Errorf("Dispatch repaired %s at revision %d before the daemon recorded its close", fact.Key, fact.Seq)
		}
		if err := w.records.PutDispatchIssue(ctx, tx, record.DispatchReading{
			Key: issue.Key, Project: issue.Project, Seq: fact.Seq, Status: record.Carry(fact.Status), Applied: true,
		}); err != nil {
			return err
		}
		var shown string
		var revision int64
		err = tx.QueryRow(ctx, `select status, status_seq from dispatch_issues where key = $1`, issue.Key).Scan(&shown, &revision)
		if err != nil || revision != fact.Seq || shown != fact.Status {
			return err
		}
		issue.DispatchStatus = shown
		// Recovery uses the verified close's sequence to find its retained results.
		if !w.engine.NeedsTaskRootReopen(*issue) {
			issue.LastDispatchSeq = revision
		}
		return w.engine.WriteIssue(ctx, tx, *issue)
	})
	_, err := intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(id), fact, write)
	return err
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
	if recorded == nil || recorded.Project != w.dispatchProject || !recorded.Behind(revision) {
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
	if current.Status != record.DoneStatus || current.Parent == nil {
		return nil
	}
	fact := intake.ObservedIssue(current)
	change, err := w.listedWrite(ctx, *recorded, fact, false)
	if err != nil || change == nil || change.FoldedCloseSeq == 0 {
		return err
	}
	fact.FoldedCloseSeq = change.FoldedCloseSeq
	// The committed event decides the close. The current row supplies its issue fields.
	fact.Observed = false
	fact, err = w.prepareIssueOn(ctx, fact, recorded, true)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("fold-close:%s:%d", recorded.Key, fact.Seq)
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
