package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) settleTaskDeliveries(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	launches, err := w.bootStore.ActiveTaskLaunches(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	for _, launch := range launches {
		if err := w.settleTaskDelivery(ctx, snapshot, launch); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) settleTaskDelivery(ctx context.Context, snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) error {
	a, found := taskAttemptOf(snapshot, launch.Attempt)
	if !found {
		return nil
	}
	for _, original := range a.Launches {
		if original.Number == launch.Launch && incompatibleImportedCheckout(original) {
			return w.endFencedImportedTask(ctx, launch, original.Session)
		}
	}
	if slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Key == launch.Task && slot.Cancelled && slot.TeamRun == launch.TeamRun
	}) {
		return w.endReleasedTaskLaunch(ctx, launch)
	}
	if a.Current && !taskReportReceipted(a, launch) {
		return nil
	}
	m, unpin, exists, err := w.outbox.supervisor.MachineOf(ctx, launch.Claim)
	if err != nil || !exists {
		return err
	}
	defer unpin()
	c := m.View().Claim
	p := c.Pending
	if p != nil && p.TaskLaunch != nil && *p.TaskLaunch == launch.TaskLaunch &&
		(c.State != supervise.StateWorking || p.ConfirmedAt.IsZero()) {
		return m.DropTaskDelivery(ctx, launch.TaskLaunch)
	}
	return nil
}

func incompatibleImportedCheckout(launch dispatch.WorkflowLaunch) bool {
	return launch.Retired && launch.EndResult == report.CheckoutMismatch && launch.Session != ""
}

func (w *workflowRuntime) endFencedImportedTask(ctx context.Context, launch store.SavedTaskLaunch, session string) error {
	m, unpin, exists, err := w.outbox.supervisor.MachineOf(ctx, launch.Claim)
	if err != nil {
		return err
	}
	if !exists {
		return w.endReleasedTaskLaunch(ctx, launch)
	}
	defer unpin()
	c := m.View().Claim
	if c.Generation != launch.ProcessGeneration || c.Session != session {
		if c.Generation == launch.ProcessGeneration {
			return fmt.Errorf("the fenced task process belongs to another session")
		}
		return w.endReleasedTaskLaunch(ctx, launch)
	}
	locator := launch.ProcessLocator
	if locator == nil {
		return fmt.Errorf("the fenced task launch %s has no recorded process locator", launch.Attempt)
	}
	delivery := ""
	if p := c.Pending; p != nil && p.TaskLaunch == nil {
		stage, err := store.ReadTaskWorkflowImport(ctx, w.bootStore.Pool(), launch.Issue)
		if err != nil {
			return err
		}
		var source legacyTaskWorkflow
		if err := json.Unmarshal(stage.Legacy, &source); err != nil {
			return err
		}
		for _, run := range source.Runs {
			if run.ID(launch.Issue) == launch.Attempt && run.Claim == string(launch.Claim) {
				for _, d := range source.Deliveries {
					if d.Claim == run.Claim && d.Generation == run.Generation && d.Entry == run.Entry && d.ID == p.ID {
						delivery = d.ID
						break
					}
				}
				break
			}
		}
	}
	if err := m.StopFencedImportedTask(ctx, launch.ProcessGeneration, session, *locator, launch.TaskLaunch, delivery); err != nil {
		return err
	}
	return w.bootStore.RecordTaskProcessExit(ctx, launch)
}

func (w *workflowRuntime) importedReplacementCoversInput(ctx context.Context, issue, attempt, head string) (bool, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.bootStore.Pool(), issue)
	if err != nil {
		return false, err
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return false, err
	}
	for _, run := range source.Runs {
		if run.ID(issue) == attempt {
			return source.RequireRetainedReviewCoverage(stage.Tasks, run, head) == nil &&
				source.RequireFrozenReviewCoverage(stage.Payload, issue, attempt, run, head) == nil, nil
		}
	}
	return false, nil
}

func taskReportReceipted(attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch) bool {
	r := attempt.Report
	return r != nil && r.Status != report.Returned && r.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, launch.Session)
}
