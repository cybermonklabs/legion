package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runreport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func (w *workflowRuntime) taskOwnsReport(ctx context.Context, launch record.ReportLaunch) (bool, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.pool, launch.Issue)
	if err != nil || stage.ID == "" {
		return false, err
	}
	if !stage.Imported || stage.PendingRun == launch.Run {
		return true, wait.Errorf("report of %s waits for its task workflow import: run %s", launch.Issue, launch.Run)
	}
	return true, nil
}

func (w *workflowRuntime) acknowledgeImportedReport(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch, receipt report.Receipt) (bool, error) {
	reader, ok := w.dispatch.(dispatch.TaskPlanClient)
	if !ok {
		return false, fmt.Errorf("cannot read Dispatch's task decision for imported report %s", receipt.ID)
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, launch.Issue)
	if err != nil {
		return false, err
	}
	if snapshot.Issue != launch.Issue || !claim.KeyOfProject(snapshot.Project, launch.Issue) {
		return false, fmt.Errorf("Dispatch returned the task workflow of %s in project %s for report %s of %s", snapshot.Issue, snapshot.Project, receipt.ID, launch.Issue)
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.ID != launch.Run || attempt.Report == nil || attempt.Report.ID != receipt.ID ||
			!attempt.Report.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) ||
			!attempt.Report.Facts.SameAs(receipt.Facts) {
			continue
		}
		bound := slices.IndexFunc(attempt.Launches, func(current dispatch.WorkflowLaunch) bool {
			return current.Number == launch.Launch && current.Session == launch.Session &&
				(current.BindingID == "" || current.BindingID == launch.BindingID)
		})
		if bound < 0 {
			break
		}
		if !attempt.Current || attempt.Launches[bound].Retired {
			return receipt.Status == report.Applied, nil
		}
		if attempt.Decision != "pass" && attempt.Decision != "fail" {
			break
		}
		if receipt.Status == report.Accepted {
			if err := client.ApplyRunReport(ctx, launch.Issue, launch.Run, receipt.ID); err != nil {
				return false, err
			}
		}
		return true, runreport.MarkRetired(ctx, w.pool, launch)
	}
	return false, wait.Errorf("imported report %s awaits its matching task decision in Dispatch", receipt.ID)
}
