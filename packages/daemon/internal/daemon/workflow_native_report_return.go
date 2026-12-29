package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (w *workflowRuntime) readNativeReportReturn(ctx context.Context, issue string, read record.RunReportRead) error {
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return nil
	}
	receipt, err := client.RunReportReceipt(ctx, issue, read.Run, read.Receipt)
	if err != nil {
		return err
	}
	if receipt.ID != read.Receipt || receipt.Issue != issue || receipt.Run != read.Run ||
		receipt.Status != report.Returned || receipt.Launch == 0 || receipt.Session == "" || receipt.Reason == "" {
		return nil
	}
	r := w.outboxWake.Load()
	if r == nil {
		return fmt.Errorf("report read has no Envoy executor")
	}
	launch, current, err := r.nativeReportReturnLaunch(ctx, issue, receipt.Run, receipt.Launch, receipt.Session)
	if err != nil || !current {
		return err
	}
	notice := record.ReturnedReport{Role: claim.RoleImplementer, Claim: launch.Claim, Session: launch.Session,
		Run: launch.Attempt, Launch: launch.Launch, Receipt: receipt.ID, Reason: receipt.Reason, Native: true}
	return w.publishNativeReportReturn(ctx, issue, notice)
}

func (r *outbox) nativeReportReturnLaunch(ctx context.Context, issue, run string, ordinal uint64, session string) (store.SavedTaskLaunch, bool, error) {
	var saved store.SavedTaskLaunch
	client, ok := r.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return saved, false, nil
	}
	launches, ok := r.trees.(interface {
		ReadTaskLaunch(context.Context, claim.TaskLaunch, string) (store.SavedTaskLaunch, error)
	})
	if !ok {
		return saved, false, fmt.Errorf("report return has no task launch store")
	}
	view, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return saved, false, err
	}
	attempt, current := taskAttemptOf(view, run)
	if !current || view.Issue != issue || !view.Open || !attempt.Current || attempt.Delivered || attempt.Report != nil ||
		!(attempt.TeamIssue == "" || attempt.TeamIssue == issue) || !strings.EqualFold(attempt.TeamProject, r.dispatchProject) ||
		attempt.Definition.Role != string(claim.RoleImplementer) || len(attempt.Launches) == 0 {
		return saved, false, nil
	}
	bound := attempt.Launches[len(attempt.Launches)-1]
	if bound.Number != ordinal || bound.Session != session || bound.Retired || bound.EndedAt != nil || bound.ScopeEndedAt != nil ||
		bound.Placement == nil || bound.ReportWriteRoute != report.DurableWriteRoute {
		return saved, false, nil
	}
	id := claim.TaskLaunch{Issue: issue, Task: attempt.TaskKey, Attempt: run, Launch: ordinal}
	saved, err = launches.ReadTaskLaunch(ctx, id, attempt.TeamRun)
	if errors.Is(err, store.ErrTaskCustodyChanged) {
		return saved, false, nil
	}
	if err != nil || saved.Session != session || saved.Claim == "" || saved.ProcessGeneration == 0 || saved.BindingID == "" ||
		saved.EndedAt != nil || saved.ExecutionEndedAt != nil || (bound.BindingID != "" && saved.BindingID != bound.BindingID) {
		return saved, false, err
	}
	return saved, true, nil
}

func (r *outbox) sendNativeReportReturn(ctx context.Context, issue string, notice record.ReturnedReport, markOnConfirmation bool) error {
	if r.supervisor == nil || r.reportSender == nil {
		return fmt.Errorf("report return executor requires a supervisor and Envoy sender")
	}
	launch, current, err := r.nativeReportReturnLaunch(ctx, issue, notice.Run, notice.Launch, notice.Session)
	if err != nil || !current || launch.Claim != notice.Claim {
		return err
	}
	machine, found := r.supervisor.Machine(launch.Claim)
	if !found {
		return wait.Errorf("report return is waiting for the original claim %s", launch.Claim)
	}
	err = machine.SendToHeldSession(ctx, issue, launch.ProcessGeneration, launch.Session, func() error {
		again, current, err := r.nativeReportReturnLaunch(ctx, issue, notice.Run, notice.Launch, notice.Session)
		if err != nil || !current || again.TaskLaunchProof != launch.TaskLaunchProof ||
			again.Claim != launch.Claim || again.ProcessGeneration != launch.ProcessGeneration {
			return err
		}
		checked := record.ReportLaunch{Issue: issue, Run: launch.Attempt, Launch: launch.Launch, Claim: string(launch.Claim),
			Role: string(notice.Role), Session: launch.Session, BindingID: launch.BindingID}
		checked.TaskContext, err = json.Marshal(reportTaskContext{Phase: phase.Implementing, ReportWriteRoute: report.DurableWriteRoute})
		if err != nil {
			return err
		}
		identity := reportIdentityLine(checked, notice.Receipt)
		var marked, paused bool
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select
				exists (select 1 from workflow_report_return_notices where issue = $1 and receipt = $2::uuid),
				exists (select 1 from project_pauses where project = $3 and ended_at is null)`,
				issue, notice.Receipt, r.dispatchProject).Scan(&marked, &paused)
		}); err != nil {
			return err
		}
		if markOnConfirmation && marked {
			return nil
		}
		if paused || r.release != nil && r.release.held() {
			return wait.Errorf("report return %s waits for project %s to resume", notice.Receipt, r.dispatchProject)
		}
		err = r.reportSender(ctx, notify.Message{Target: launch.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
			Text: "Dispatch returned your report: " + notice.Reason + identity, IdempotencyKey: "report-return:" + notice.Receipt, LiveOnly: true})
		if err != nil && !errors.Is(err, notify.ErrRefused) {
			return err
		}
		if err != nil {
			r.log.Warn("the listener refused a report return", "issue", issue, "receipt", notice.Receipt, "error", err)
		}
		if !markOnConfirmation {
			return nil
		}
		return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.KeepReportReturn(ctx, tx, issue, notice.Receipt)
			return err
		})
	})
	if errors.Is(err, supervise.ErrMachineBusy) {
		return wait.Errorf("the report return waits for the machine of %s: %w", notice.Claim, err)
	}
	return err
}
