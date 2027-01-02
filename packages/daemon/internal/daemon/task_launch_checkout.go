package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) endTaskCheckoutMismatch(ctx context.Context, launch store.SavedTaskLaunch) (report.Retirement, error) {
	client, ok := w.dispatch.(dispatch.TaskCheckoutMismatchClient)
	if !ok {
		return report.Retirement{}, errors.New("the daemon cannot report a task checkout mismatch to Dispatch")
	}
	return client.EndTaskCheckoutMismatch(ctx, launch.TaskLaunch, launch.TaskLaunchProof)
}

type unendedTaskLaunch struct {
	error
	launch store.SavedTaskLaunch
}

func (e unendedTaskLaunch) Unwrap() error { return e.error }

func refusedTaskLaunch(launch store.SavedTaskLaunch, refusal error) (refused store.SavedTaskLaunch, ending bool) {
	var unended unendedTaskLaunch
	if errors.As(refusal, &unended) {
		return unended.launch, true
	}
	return launch, false
}

func (w *workflowRuntime) endTaskLaunch(ctx context.Context, launch store.SavedTaskLaunch) (report.Retirement, error) {
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return report.Retirement{}, errors.New("the daemon cannot retire the task's ended launch in Dispatch")
	}
	var retirement report.Retirement
	var err error
	unstarted := !isOutsideTaskLaunch(launch) && launch.ScopeEnd != nil && launch.ScopeEnd.Kind == report.TaskScopeNotStarted
	checkoutMismatch := launch.ProcessGeneration == 0 && launch.Session == "" && !unstarted
	if checkoutMismatch {
		retirement, err = w.endTaskCheckoutMismatch(ctx, launch)
	}
	if !checkoutMismatch || dispatch.ReportConflict(err) {
		retirement, err = client.RetireReportLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch)
	}
	if dispatch.ReportMissing(err) {
		retirement, err = client.SealReportLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch)
	}
	if err == nil {
		return retirement, nil
	}
	err = unendedTaskLaunch{error: fmt.Errorf("end launch %d of task %s, attempt %s: %w", launch.Launch, launch.Task, launch.Attempt, err), launch: launch}
	if taskCustodyRefusal(err) {
		err = taskLaunchRefusal{err}
	}
	return report.Retirement{}, err
}

// reportWait keys, in formerWaits, the time since which nobody knows if a launch left a report.
type reportWait struct{ claim.TaskLaunch }

// ranByCommand says whether the ended process of a launch can have saved a report for its launcher to send. It
// reads the record of the runs, because the settings do not name a role that a plan or a repository defines.
func (w *workflowRuntime) ranByCommand(ctx context.Context, launch store.SavedTaskLaunch) (bool, error) {
	runs, err := w.bootStore.TaskwayRuns(ctx, []claim.Token{launch.Claim})
	if err != nil {
		return false, err
	}
	run, recorded := runs[launch.Claim]
	return recorded && run.Generation >= launch.ProcessGeneration, nil
}

// awaitsReport says why an ended launch must stay open in Dispatch, or gives "". A report does not count after
// Dispatch has the end of its launch, and the launcher may still send one.
func (w *workflowRuntime) awaitsReport(launch store.SavedTaskLaunch, byCommand bool) (why string) {
	reader, ok := w.outbox.supervisor.deps.Runtime.(runtime.UnansweredReportReader)
	if !ok || launch.ProcessLocator == nil {
		return ""
	}
	count, known := reader.UnansweredReports(*launch.ProcessLocator)
	if count == 0 && !known && byCommand {
		now := w.clockNow()
		since, _ := w.formerWaits.LoadOrStore(reportWait{launch.TaskLaunch}, now)
		if now.Sub(since.(time.Time)) < runtime.UnknownReportsBound {
			return "it is not known if its launcher still sends a report"
		}
		w.log.Warn("the end of a task launch goes to Dispatch, and it is not known if its launcher still sends a report",
			"issue", launch.Issue, "task", launch.Task, "attempt", launch.Attempt, "launch", launch.Launch)
		return ""
	}
	w.formerWaits.Delete(reportWait{launch.TaskLaunch})
	if count > 0 {
		return fmt.Sprintf("its launcher sends %d reports that have no answer yet", count)
	}
	return ""
}

func (w *workflowRuntime) endEarlierTaskLaunches(ctx context.Context, attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch, ended uint64) (report.Retirement, error) {
	var retired uint64
	for _, held := range attempt.Launches {
		if held.Number == launch.Launch {
			return report.Retirement{}, nil
		}
		if held.Retired || held.Number == ended {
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
	for _, earlier := range saved {
		if earlier.Attempt != launch.Attempt || earlier.Launch <= retired || earlier.Launch >= launch.Launch || earlier.Launch == ended {
			continue
		}
		retirement, err := w.endTaskLaunch(ctx, earlier)
		if err != nil || retirement.Receipt != nil {
			return retirement, err
		}
	}
	return report.Retirement{}, nil
}

func (w *workflowRuntime) readTaskIssueAgain(issue string) {
	if w.life != nil {
		go w.wakeTaskObservation(w.life, issue)
	}
}
