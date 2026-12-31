package daemon

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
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

func (w *workflowRuntime) sealPassedTaskLaunches(ctx context.Context, attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch) (report.Retirement, error) {
	known := uint64(0)
	for _, held := range attempt.Launches {
		known = max(known, held.Number)
	}
	if launch.Launch <= known+1 {
		return report.Retirement{}, nil
	}
	saved, err := w.bootStore.TaskLaunches(ctx, launch.Issue, launch.Task)
	if err != nil {
		return report.Retirement{}, err
	}
	for _, passed := range saved {
		if passed.Attempt != launch.Attempt || passed.Launch <= known || passed.Launch >= launch.Launch {
			continue
		}
		retirement, err := w.retireSelectedTaskLaunch(ctx, passed)
		if dispatch.Missing(err) {
			client, ok := w.dispatch.(dispatch.RunReports)
			if !ok {
				return report.Retirement{}, errors.New("the daemon cannot seal a launch that Dispatch never got")
			}
			retirement, err = client.SealReportLaunch(ctx, passed.Issue, passed.Attempt, passed.Launch)
		}
		if taskCustodyRefusal(err) {
			err = taskLaunchRefusal{err}
		}
		if err != nil || retirement.Receipt != nil {
			return retirement, err
		}
	}
	return report.Retirement{}, nil
}
