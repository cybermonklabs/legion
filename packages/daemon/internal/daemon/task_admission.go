package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
	candidates := make([]intake.DispatchIssue, 0, len(listed))
	summaries := make([]dispatch.IssueSummary, 0, len(listed))
	var retained []intake.DispatchIssue
	bindings := make(map[string]admit.ChildAdmissionBinding)
	for _, summary := range listed {
		fact := intake.ListedIssue(summary)
		if !fact.AdmissionBound() {
			continue
		}
		prepared, err := w.prepareListed(ctx, records, ancestry, fact, boot)
		if err != nil {
			return fmt.Errorf("prepare admission of %s: %w", summary.Key, err)
		}
		summaries = append(summaries, summary)
		if admit.NeedsRetainedListing(records[prepared.Key], prepared) {
			retained = append(retained, prepared)
			continue
		}
		if !prepared.HandedOver {
			bindings[prepared.Key] = w.readChildAdmissionBinding(ctx, prepared.Key)
		}
		candidates = append(candidates, prepared)
	}
	ctx = admit.WithChildAdmissionBindings(ctx, bindings)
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

func (w *workflowRuntime) readChildAdmissionBinding(ctx context.Context, issue string) admit.ChildAdmissionBinding {
	snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		if !dispatch.Missing(err) && ctx.Err() == nil {
			w.log.Warn("could not read the child's parent task for admission", "issue", issue, "error", err)
			w.readAdmittedTask(issue)
		}
		return admit.ChildAdmissionBinding{}
	}
	if snapshot.Issue != issue || snapshot.Project != w.dispatchProject || !snapshot.Open || snapshot.Status != "todo" {
		return admit.ChildAdmissionBinding{}
	}
	binding := admit.ChildAdmissionBinding{Revision: snapshot.Revision}
	if snapshot.Parent != nil && snapshot.Parent.TaskKey != "" {
		binding.Parent = snapshot.Parent.Issue
	}
	return binding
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
