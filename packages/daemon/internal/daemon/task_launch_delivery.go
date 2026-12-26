package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	if !isOutsideTaskLaunch(launch) {
		for _, original := range a.Launches {
			if original.Number == launch.Launch && incompatibleImportedCheckout(original) {
				return w.endFencedImportedTask(ctx, launch, original.Session)
			}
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

func fencedImportedPredecessor(next, checkoutRetired uint64, launches []dispatch.WorkflowLaunch) uint64 {
	// Reconciliation may have confirmed this retirement since reading the snapshot.
	if checkoutRetired != 0 && checkoutRetired+1 == next {
		next = checkoutRetired
	}
	for _, prior := range slices.Backward(launches) {
		if prior.Number >= next {
			continue
		}
		if prior.Number+1 != next || !prior.Retired || prior.EndResult != report.CheckoutMismatch {
			return 0
		}
		if prior.Session != "" {
			return prior.Number
		}
		// A failed checkout before registration consumed a number without establishing a compatible session.
		next = prior.Number
	}
	return 0
}

func isFencedImportedTaskProcess(launch store.SavedTaskLaunch) bool {
	locator := launch.ProcessLocator
	return launch.Session == "" && launch.ProcessGeneration > 0 && launch.ProcessGeneration == launch.Launch &&
		locator != nil && locator.Claim == launch.Claim && locator.Incarnation != "" && !isOutsideTaskLaunch(launch)
}

func (w *workflowRuntime) endFencedImportedTask(ctx context.Context, launch store.SavedTaskLaunch, session string) error {
	locator := launch.ProcessLocator
	if !isFencedImportedTaskProcess(launch) {
		return fmt.Errorf("the fenced task launch %s/%d has no exact teardown-only process", launch.Attempt, launch.Launch)
	}
	sup := w.outbox.supervisor
	m, unpin, exists, err := sup.MachineOf(ctx, launch.Claim)
	if err != nil {
		return err
	}
	if exists {
		defer unpin()
		c := m.View().Claim
		if c.Generation == launch.ProcessGeneration {
			delivery, err := w.fencedImportedDelivery(ctx, launch, c.Pending)
			if err != nil {
				return err
			}
			if err := m.StopFencedImportedTask(ctx, launch.ProcessGeneration, session, *locator, launch.TaskLaunch, launch.TaskLaunchProof, delivery); err != nil {
				return err
			}
			return w.bootStore.RecordTaskProcessExit(ctx, launch)
		}
	}
	runner := sup.deps.Runtime
	observed, err := runner.Probe(ctx, *locator)
	if err != nil {
		return err
	}
	if observed.Kind == runtime.Alive {
		// The claim may now address another process. Stop only through a generation-fenced runtime call.
		stopper, ok := runner.(runtime.TaskScopeStopper)
		if !ok {
			return fmt.Errorf("the runtime cannot stop the displaced fenced process of %s/%d", launch.Attempt, launch.Launch)
		}
		if err := stopper.StopTaskScope(ctx, *locator, launch.ProcessGeneration); err != nil {
			return err
		}
		observed, err = runner.Probe(ctx, *locator)
		if err != nil {
			return err
		}
	}
	return w.bootStore.RecordObservedTaskExit(ctx, launch, observed)
}

func (w *workflowRuntime) fencedImportedDelivery(ctx context.Context, launch store.SavedTaskLaunch, pending *supervise.Delivery) (string, error) {
	if pending == nil || pending.TaskLaunch != nil {
		return "", nil
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, w.bootStore.Pool(), launch.Issue)
	if err != nil || !stage.Imported {
		return "", err
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return "", err
	}
	for _, run := range source.Runs {
		if run.ID(launch.Issue) == launch.Attempt && run.Claim == string(launch.Claim) {
			d := source.DeliveryForRun(run)
			if d != nil && d.ID == pending.ID && d.Generation == int64(pending.Generation) &&
				cmp.Or(d.Entry, d.PhaseAssignmentEntry) == cmp.Or(pending.Entry, pending.PhaseAssignmentEntry) {
				return d.ID, nil
			}
			break
		}
	}
	return "", nil
}

func (w *workflowRuntime) importedReplacementCoversInput(ctx context.Context, issue, attempt, head string) (bool, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.bootStore.Pool(), issue)
	if err != nil || !stage.Imported {
		return false, err
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return false, err
	}
	for _, run := range source.Runs {
		if run.ID(issue) == attempt {
			return source.RequireFrozenReviewCoverage(stage.Tasks, stage.Payload, issue, attempt, run, head) == nil, nil
		}
	}
	return false, nil
}

func taskReportReceipted(attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch) bool {
	r := attempt.Report
	return r != nil && r.Status != report.Returned && r.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, launch.Session)
}
