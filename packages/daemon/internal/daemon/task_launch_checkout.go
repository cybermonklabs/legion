package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"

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

func (w *workflowRuntime) retireSelectedTaskLaunch(ctx context.Context, attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch) (report.Retirement, error) {
	bound := slices.ContainsFunc(attempt.Launches, func(held dispatch.WorkflowLaunch) bool {
		return held.Number == launch.Launch && held.Session != ""
	})
	if launch.ProcessGeneration == 0 && launch.Session == "" && !bound {
		return w.endTaskCheckoutMismatch(ctx, launch)
	}
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return report.Retirement{}, errors.New("the daemon cannot retire the task's ended launch in Dispatch")
	}
	return client.RetireReportLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch)
}

func (w *workflowRuntime) reportStands(issue string, retirement report.Retirement) bool {
	if retirement.Receipt == nil {
		return false
	}
	if w.life != nil {
		go w.wakeTaskObservation(w.life, issue)
	}
	return true
}

func (w *workflowRuntime) endPassedTaskLaunches(ctx context.Context, attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch, retired uint64) (report.Retirement, error) {
	for _, held := range attempt.Launches {
		if held.Retired || held.Number == launch.Launch {
			retired = max(retired, held.Number)
		}
	}
	if launch.Launch <= retired+1 {
		return report.Retirement{}, nil
	}
	saved, err := w.bootStore.TaskLaunches(ctx, launch.Issue, launch.Task)
	if err != nil {
		return report.Retirement{}, err
	}
	for _, passed := range saved {
		if passed.Attempt != launch.Attempt || passed.Launch <= retired || passed.Launch >= launch.Launch {
			continue
		}
		retirement, err := w.retireSelectedTaskLaunch(ctx, attempt, passed)
		if dispatch.ReportMissing(err) {
			client, ok := w.dispatch.(dispatch.RunReports)
			if !ok {
				return report.Retirement{}, errors.New("the daemon cannot seal a launch that Dispatch never got")
			}
			retirement, err = client.SealReportLaunch(ctx, passed.Issue, passed.Attempt, passed.Launch)
		}
		if taskCustodyRefusal(err) {
			err = taskLaunchRefusal{error: fmt.Errorf("end launch %d, which launch %d waits for: %w", passed.Launch, launch.Launch, err), launch: passed.TaskLaunch}
		}
		if err != nil || retirement.Receipt != nil {
			return retirement, err
		}
	}
	return report.Retirement{}, nil
}
