package daemon

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) endTaskSetupFailure(ctx context.Context, launch store.SavedTaskLaunch) (report.Retirement, error) {
	result := launch.EndResult
	if result == "" {
		result = report.CheckoutMismatch
	}
	if client, ok := w.dispatch.(dispatch.TaskSetupFailureClient); ok {
		return client.EndTaskSetupFailure(ctx, launch.TaskLaunch, launch.TaskLaunchProof, result)
	}
	if result == report.CheckoutMismatch {
		if client, ok := w.dispatch.(dispatch.TaskCheckoutMismatchClient); ok {
			return client.EndTaskCheckoutMismatch(ctx, launch.TaskLaunch, launch.TaskLaunchProof)
		}
	}
	return report.Retirement{}, errors.New("the daemon cannot report the task workspace setup failure to Dispatch")
}

func (w *workflowRuntime) retireSelectedTaskLaunch(ctx context.Context, launch store.SavedTaskLaunch) (report.Retirement, error) {
	if launch.ProcessGeneration == 0 {
		return w.endTaskSetupFailure(ctx, launch)
	}
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return report.Retirement{}, errors.New("the daemon cannot retire the task's ended launch in Dispatch")
	}
	return client.RetireReportLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch)
}
