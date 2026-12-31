package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runreport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func (w *workflowRuntime) importedReportLaunch(ctx context.Context, launch record.ReportLaunch) (bool, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.pool, launch.Issue)
	if err != nil || stage.ID == "" {
		return false, err
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return false, err
	}
	if !slices.ContainsFunc(source.Runs, func(run store.LegacyTaskRun) bool { return run.ID(launch.Issue) == launch.Run }) {
		return false, nil
	}
	if !stage.Imported {
		return true, wait.Errorf("report of %s waits for the import of run %s", launch.Issue, launch.Run)
	}
	var imported dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &imported); err != nil {
		return true, err
	}
	attempt := findImportAttempt(imported.Attempts, launch.Run)
	if attempt == nil || !slices.ContainsFunc(attempt.Launches, func(original dispatch.TaskImportLaunch) bool {
		return original.Number == launch.Launch && original.Session == launch.Session && original.BindingID == launch.BindingID
	}) {
		return true, fmt.Errorf("report of %s does not match imported run %s launch %d", launch.Issue, launch.Run, launch.Launch)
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
	for _, attempt := range snapshot.Attempts {
		if attempt.ID != launch.Run || attempt.Report == nil || attempt.Report.ID != receipt.ID ||
			!attempt.Report.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) ||
			!attempt.Report.Facts.SameAs(receipt.Facts) {
			continue
		}
		if !attempt.Current || !slices.ContainsFunc(attempt.Launches, func(current dispatch.WorkflowLaunch) bool {
			return current.Number == launch.Launch && current.Session == launch.Session && !current.Retired
		}) {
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
