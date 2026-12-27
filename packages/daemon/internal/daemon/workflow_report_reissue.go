package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (w *workflowRuntime) reissueRunReport(ctx context.Context, row record.OutboxRow, request record.RunReportRead) error {
	if !w.reportDrain.TryLock() {
		return wait.New("the report reissue waits for the downgrade operation")
	}
	defer w.reportDrain.Unlock()
	end, admitted := w.reportAdmission.begin()
	if !admitted {
		return wait.New("the report reissue waits for binding admission to reopen")
	}
	defer end()
	ctx, unlock := w.issueLocks.LockContext(ctx, row.Issue)
	defer unlock()
	old, err := store.ReadOnly(ctx, w.pool, "read the retired report binding for reissue", func(ctx context.Context, tx pgx.Tx) (record.ReportLaunch, error) {
		launch, _, err := record.ReadReportLaunch(ctx, tx, request.Run, request.Launch)
		return launch, err
	})
	if err != nil || !old.Retired || old.Issue != row.Issue {
		return err
	}
	runner := w.outboxWake.Load()
	if runner == nil || runner.supervisor == nil {
		return wait.New("the report reissue waits for the claim supervisor")
	}
	machine, ok := runner.supervisor.Machine(claim.Token(old.Claim))
	if !ok {
		return nil
	}
	current := machine.Published()
	held := current.HoldsStoppedReportSession()
	if current.Session != old.Session || current.Issue != old.Issue || current.Generation < old.Launch ||
		(current.Gone() && !held) {
		return nil
	}
	run, err := w.reportReissueRun(ctx, old)
	if err != nil || run.Kept.ID == "" {
		return err
	}
	at, ok := run.Phase()
	if !ok {
		return nil
	}
	replacement, err := store.ReadOnly(ctx, w.pool, "find the next report reissue launch", func(ctx context.Context, tx pgx.Tx) (uint64, error) {
		return record.NextReportReissueLaunch(ctx, tx, old)
	})
	if err != nil || current.Generation > replacement {
		return err
	}
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return wait.New("the report reissue waits for Dispatch report binding support")
	}
	reason, protected, err := w.reportReissueReason(ctx, client, old)
	if err != nil || protected {
		return err
	}
	if held {
		return wait.New("the report reissue waits for the held worker to resume")
	}
	if current.Generation < replacement {
		pending, err := store.ReadOnly(ctx, w.pool, "check the original report return before reissue", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return record.ReportReturnPending(ctx, tx, old)
		})
		if err != nil {
			return err
		}
		if pending {
			return wait.New("the report reissue waits for the original return notice")
		}
		start := supervise.StartWork{Phase: at, Generation: run.Ref.Generation(), PlanTask: run.Ref.Task().String()}
		if err := machine.RelaunchForReportReissue(ctx, old.Issue, old.Session, current.Generation, replacement, start, func(ctx context.Context, next supervise.Claim) error {
			return w.prepareReissuedBinding(ctx, client, old, next)
		}); err != nil {
			return err
		}
		return wait.New("the report reissue waits for the same session to register on its replacement launch")
	}
	if !reportCapable(current) {
		if current.State == supervise.StateLaunching || current.State == supervise.StateShimConnected {
			return wait.New("the report reissue waits for the replacement session to register")
		}
		return nil
	}
	if err := w.requireReissuedBinding(ctx, current, run); err != nil {
		return err
	}
	task := run.Entry.Task
	if task == "" {
		task = fmt.Sprintf("Continue your current %s task on %s.", at, old.Issue)
	}
	if reason != "" {
		reason = "Dispatch returned your previous report: " + reason
		task += "\n\n" + reason
	}
	return machine.DeliverReportReissue(ctx, old.Issue, old.Session, current.Generation, supervise.RequestDeliver{
		Claim: current.Token, ID: fmt.Sprintf("outbox:%d", row.ID), Row: row.ID, Task: task, Reason: reason,
		Generation: run.Ref.Generation(), Phase: at, PlanTask: run.Ref.Task().String(), Role: run.Role,
		Entry: run.Entry.Entry, Branch: run.Branch, ResendEntry: true,
	})
}

func (w *workflowRuntime) reportReissueRun(ctx context.Context, old record.ReportLaunch) (record.Run, error) {
	return store.ReadOnly(ctx, w.pool, "verify the report reissue's exact open work", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		issue, err := w.records.Issue(ctx, tx, old.Issue)
		if err != nil || issue == nil || record.OutOfWorkflow(issue.Status) {
			return record.Run{}, err
		}
		run, found, err := w.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, claim.Token(old.Claim))
		if err != nil || !found || run.Kept.ID != old.Run || run.Mark != record.RunOpen || !run.Kept.Reportable {
			return record.Run{}, err
		}
		return run, nil
	})
}

func (w *workflowRuntime) prepareReissuedBinding(ctx context.Context, client dispatch.RunReports, old record.ReportLaunch, next supervise.Claim) error {
	run, err := w.reportReissueRun(ctx, old)
	if err != nil {
		return err
	}
	if run.Kept.ID == "" {
		return supervise.ErrStartLeft
	}
	if err := w.registerReportLaunch(ctx, client, next, run); err != nil {
		return wait.Errorf("prepare the replacement report binding: %v", err)
	}
	return w.requireReissuedBinding(ctx, next, run)
}

func (w *workflowRuntime) requireReissuedBinding(ctx context.Context, worker supervise.Claim, run record.Run) error {
	ready, err := store.ReadOnly(ctx, w.pool, "confirm the replacement report binding", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.ReportLaunchPrepared(ctx, tx, reportLaunch(worker, run))
	})
	if err == nil && !ready {
		return wait.New("the report reissue waits for an acknowledged replacement binding")
	}
	return err
}

func (w *workflowRuntime) reportReissueReason(ctx context.Context, client dispatch.RunReports, old record.ReportLaunch) (reason string, protected bool, err error) {
	receipt, err := client.RunReport(ctx, old.Issue, old.Run)
	var missing *dispatch.Error
	if errors.As(err, &missing) && missing.Status == http.StatusNotFound && missing.Code == "RUN_REPORT_NOT_FOUND" {
		return "", false, nil
	}
	if err != nil {
		return "", false, wait.Errorf("read the original report before reissue: %v", err)
	}
	if receipt.Issue != old.Issue || receipt.Run != old.Run || receipt.ID == "" {
		return "", false, fmt.Errorf("Dispatch did not identify the receipt of report run %s", old.Run)
	}
	if receipt.Status == report.Accepted || receipt.Status == report.Applied {
		return "", true, nil
	}
	if receipt.ForLaunch(old.Issue, old.Run, old.Launch, old.Session) && receipt.Status == report.Returned {
		return receipt.Reason, false, nil
	}
	return "", false, nil
}
