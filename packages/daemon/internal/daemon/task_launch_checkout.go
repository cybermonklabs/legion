package daemon

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func (w *workflowRuntime) endTaskCheckoutMismatch(ctx context.Context, launch store.SavedTaskLaunch) (report.Retirement, error) {
	client, ok := w.dispatch.(dispatch.TaskCheckoutMismatchClient)
	if !ok {
		return report.Retirement{}, errors.New("the daemon cannot report a task checkout mismatch to Dispatch")
	}
	return client.EndTaskCheckoutMismatch(ctx, launch.TaskLaunch, launch.TaskLaunchProof)
}

func (w *workflowRuntime) retireSelectedTaskLaunch(ctx context.Context, launch store.SavedTaskLaunch) (report.Retirement, error) {
	if launch.ProcessGeneration == 0 && launch.Session == "" {
		return w.endTaskCheckoutMismatch(ctx, launch)
	}
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return report.Retirement{}, errors.New("the daemon cannot retire the task's ended launch in Dispatch")
	}
	return client.RetireReportLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch)
}
