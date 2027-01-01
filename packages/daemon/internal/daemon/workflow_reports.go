package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runreport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type workflowReportWake struct{ w *workflowRuntime }

func (h workflowReportWake) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	return h.w.reportWake(ctx, tx, fact)
}

type reportTaskIdentity struct {
	Issue        string `json:"issue,omitempty"`
	Run          string `json:"run"`
	Launch       uint64 `json:"launch"`
	BindingID    string `json:"binding_id"`
	AfterReceipt string `json:"after_receipt,omitempty"`
	reportTaskContext
}

type reportTaskContext struct {
	Phase            phase.Phase        `json:"phase"`
	Branch           string             `json:"branch,omitempty"`
	PullRequest      *reportTaskRequest `json:"pull_request,omitempty"`
	ReportWriteRoute string             `json:"report_write_route,omitempty"`
}

type reportTaskRequest struct {
	State string `json:"state"`
	Head  string `json:"head,omitempty"`
}

func reportLaunch(c supervise.Claim, run record.Run) record.ReportLaunch {
	return record.ReportLaunch{Issue: c.Issue, Run: run.Kept.ID, Launch: c.Generation, Claim: string(c.Token),
		Role: string(c.Role), Session: c.Session, BindingID: uuid.NewString()}
}

func reportCapable(c supervise.Claim) bool {
	return c.PluginContract >= api.DaemonAPIDispatchRunReports() && c.Session != "" && c.Issue != "" && c.Generation > 0
}

func (w *workflowRuntime) prepareReport(c supervise.Claim) {
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok || !reportCapable(c) {
		return
	}
	go func() {
		ctx := pg.Worker(w.life, pg.ClassSupervise)
		var run record.Run
		var found bool
		err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := w.records.Issue(ctx, tx, c.Issue)
			if err == nil && issue != nil {
				run, found, err = w.records.RunOfClaim(ctx, tx, c.Issue, issue.Generation, c.Token)
			}
			return err
		})
		if err == nil && found && run.Mark == record.RunOpen && run.Kept.Reportable {
			err = w.registerReportLaunch(ctx, client, c, run)
		}
		if err != nil && ctx.Err() == nil && !dispatch.Missing(err) {
			w.log.Warn("could not prepare report binding", "issue", c.Issue, "claim", c.Token, "error", err)
		}
	}()
}

func (w *workflowRuntime) registerReportLaunch(ctx context.Context, client dispatch.RunReports, c supervise.Claim, run record.Run) error {
	var launch record.ReportLaunch
	var prepare bool
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launch, prepare, err = record.PrepareReportLaunch(ctx, tx, reportLaunch(c, run))
		return err
	})
	if err != nil || !prepare {
		return err
	}
	if err := w.dispatch.PutStep(ctx, c.Issue, run.Kept.ID, report.StepWrite{StepRun: stepRunOf(run.Kept)}); err != nil {
		return err
	}
	if err := client.BindReportLaunch(ctx, launch.Issue, launch.Run, launch.Launch,
		report.Binding{Session: launch.Session, Start: run.Ref.Starts(), BindingID: launch.BindingID}); err != nil {
		return err
	}
	var ready bool
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ready, err = record.AcknowledgeReportLaunch(ctx, tx, launch)
		return err
	})
	if err == nil && ready {
		w.log.Info("report binding ready", "issue", launch.Issue, "run", launch.Run, "launch", launch.Launch, "session", launch.Session)
	}
	return err
}

func (w *workflowRuntime) reportTaskText(ctx context.Context, c supervise.Claim, d supervise.Delivery) string {
	if _, ok := w.dispatch.(dispatch.RunReports); !ok || !reportCapable(c) || d.NewsOnly || d.PlanTask == "" || d.RetroRun != 0 || d.CheckLook.Look > 0 {
		return ""
	}
	entry := cmp.Or(d.Entry, d.PhaseAssignmentEntry)
	if entry == 0 {
		return ""
	}
	var run record.Run
	var pull *record.PullRequest
	var found bool
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, found, err = w.records.RunOfEntry(ctx, tx, c.Issue, d.Generation, c.Token, cmp.Or(d.Role, c.Role), entry)
		if err == nil && found && run.Kept.Reportable && run.Mark == record.RunOpen {
			pull, err = w.records.PullRequestRowOfRun(ctx, tx, run.Ref)
		}
		return err
	})
	if err != nil || !found || !run.Kept.Reportable || run.Mark != record.RunOpen {
		return ""
	}
	launch := reportLaunch(c, run)
	metadata := reportTaskContext{Phase: d.Phase, Branch: d.BranchOf(c.Issue)}
	if pull != nil {
		metadata.PullRequest = &reportTaskRequest{State: string(pull.State), Head: pull.HeadSHA}
	}
	launch.TaskContext, _ = json.Marshal(metadata)
	var given bool
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launch, given, err = record.ChooseReportLaunch(ctx, tx, launch)
		return err
	})
	if err != nil || !given {
		return ""
	}
	return reportIdentityLine(launch, "")
}

func reportIdentityLine(launch record.ReportLaunch, afterReceipt string) string {
	identity := reportTaskIdentity{Run: launch.Run, Launch: launch.Launch, BindingID: launch.BindingID, AfterReceipt: afterReceipt}
	if err := json.Unmarshal(launch.TaskContext, &identity.reportTaskContext); err != nil {
		return ""
	}
	body, _ := json.Marshal(identity)
	return "\n\nTask report identity: " + string(body)
}

func (w *workflowRuntime) reportWake(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	request, ok := fact.(intake.DispatchReport)
	if !ok || !claim.KeyOfProject(w.dispatchProject, request.Issue) {
		return intake.Result{}, nil
	}
	row, err := record.NewOutboxRow(request.Issue, record.RunReportRead{Run: request.Run, Receipt: request.Receipt}, w.clockNow())
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, w.records.Enqueue(ctx, tx, row)
}

func (w *workflowRuntime) recoverReports(ctx context.Context) error {
	if _, ok := w.dispatch.(dispatch.RunReports); !ok {
		return nil
	}
	var launches []record.ReportLaunch
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launches, err = record.ProjectReportLaunches(ctx, tx, w.dispatchProject)
		return err
	}); err != nil {
		return err
	}
	for _, launch := range launches {
		if _, err := w.enqueueOutbox(ctx, launch.Issue, record.RunReportRead{Run: launch.Run, Launch: launch.Launch}); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) retireBoundReports(ctx context.Context, c supervise.Claim) (supervise.ReportRetirement, error) {
	var retired supervise.ReportRetirement
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok || c.Issue == "" || !c.Launched() {
		return retired, nil
	}
	launches, err := store.ReadOnly(ctx, w.pool, "read the report bindings for the claim", func(ctx context.Context, tx pgx.Tx) ([]record.ReportLaunch, error) {
		return record.RelaunchReportLaunches(ctx, tx, string(c.Token), c.Generation)
	})
	if err != nil {
		return retired, err
	}
	for _, launch := range launches {
		if launch.Launch == c.Generation && launch.Session == c.Session {
			retired.WasBound = true
		}
		if launch.Retired {
			continue
		}
		receipt, err := runreport.Retire(ctx, w.pool, client, launch)
		if err != nil {
			return retired, err
		}
		if receipt != nil {
			_, err := w.enqueueOutbox(ctx, launch.Issue, record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Receipt: receipt.ID})
			retired.Waiting = supervise.ReportWait{Run: launch.Run, Generation: launch.Launch, Receipt: receipt.ID}
			return retired, err
		}
	}
	return retired, nil
}

func (w *workflowRuntime) readReportRetryStart(ctx context.Context, c supervise.Claim) (supervise.StartWork, error) {
	return store.ReadOnly(ctx, w.pool, "read the current run for the ended launch", func(ctx context.Context, tx pgx.Tx) (supervise.StartWork, error) {
		run, open, err := currentReportRun(ctx, tx, w.records, c.Issue, c.Token)
		if err != nil || !open {
			return supervise.StartWork{}, err
		}
		at, ok := run.Phase()
		if !ok {
			return supervise.StartWork{}, nil
		}
		return supervise.StartWork{Phase: at, Generation: run.Ref.Generation(), PlanTask: run.Ref.Task().String()}, nil
	})
}

func (w *workflowRuntime) readRunReport(ctx context.Context, issue string, read record.RunReportRead) (err error) {
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return nil
	}
	unlock := w.issueLocks.Lock(issue)
	settled := false
	settledReceipt := ""
	var launch record.ReportLaunch
	defer func() {
		unlock()
		if err == nil && settled {
			err = w.reconsiderReportLaunch(ctx, launch, settledReceipt)
		}
	}()
	var given bool
	err = store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launch, given, err = record.ReadReportLaunch(ctx, tx, read.Run, read.Launch)
		return err
	})
	if err != nil || !given {
		return err
	}
	if launch.Issue != issue {
		return fmt.Errorf("report wake of %s names a run of %s", issue, launch.Issue)
	}
	imported, err := w.importedReportLaunch(ctx, launch)
	if err != nil {
		return err
	}
	if imported && read.Cancel {
		return nil
	}
	if launch.Retired {
		settled = true
		return nil
	}
	if read.Cancel {
		settled = true
		return runreport.Cancel(ctx, w.pool, client, launch)
	}
	var receipt report.Receipt
	if read.Receipt == "" {
		receipt, err = client.RunReport(ctx, issue, read.Run)
	} else {
		receipt, err = client.RunReportReceipt(ctx, issue, read.Run, read.Receipt)
	}
	if dispatch.Missing(err) && !dispatch.NoRoute(err) && read.Receipt == "" {
		return nil
	}
	if err != nil {
		return err
	}
	if !receipt.ForLaunch(issue, launch.Run, launch.Launch, launch.Session) ||
		read.Receipt != "" && read.Receipt != receipt.ID {
		return nil
	}
	if imported {
		switch receipt.Status {
		case report.Historical:
			settled = true
			return nil
		case report.Returned:
			settled, settledReceipt = true, receipt.ID
			return nil
		case report.Accepted, report.Applied:
			acknowledged, err := w.acknowledgeImportedReport(ctx, client, launch, receipt)
			if err != nil {
				return err
			}
			settled = true
			if acknowledged {
				settledReceipt = receipt.ID
			}
			return nil
		default:
			return fmt.Errorf("report %s has unknown state %q", receipt.ID, receipt.Status)
		}
	}
	status, reason := receipt.Status, receipt.Reason
	if status == report.Accepted {
		status, reason, err = w.completeReport(ctx, launch, receipt)
		if err != nil {
			w.log.Warn("report evidence unavailable", "issue", issue, "run", read.Run, "receipt", receipt.ID, "error", err)
			return err
		}
	}
	settled = true
	settledReceipt = receipt.ID
	switch status {
	case report.Applied:
		if receipt.Status != report.Applied {
			if err := client.ApplyRunReport(ctx, issue, receipt.Run, receipt.ID); err != nil {
				return err
			}
		}
		return runreport.MarkRetired(ctx, w.pool, launch)
	case report.Returned:
		if receipt.Status != report.Returned {
			if err := client.ReturnRunReport(ctx, issue, receipt.Run, receipt.ID, reason); err != nil {
				return err
			}
		}
		return w.tellReturnedReport(ctx, launch, receipt.ID, reason)
	case "":
		return runreport.Cancel(ctx, w.pool, client, launch)
	default:
		return fmt.Errorf("report %s has unknown state %q", receipt.ID, status)
	}
}

func (w *workflowRuntime) reconsiderReportLaunch(ctx context.Context, launch record.ReportLaunch, receipt string) error {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return nil
	}
	token := claim.Token(launch.Claim)
	machine, found := r.supervisor.Machine(token)
	if !found {
		return nil
	}
	err := machine.Handle(ctx, supervise.ReportSettled{Claim: token,
		ReportWait: supervise.ReportWait{Run: launch.Run, Generation: launch.Launch, Receipt: receipt},
		Retired:    receipt == ""})
	if supervise.StartLeftAlone(err) || errors.Is(err, supervise.ErrEvicted) {
		return nil
	}
	return err
}

func (w *workflowRuntime) tellReturnedReport(ctx context.Context, launch record.ReportLaunch, receipt, reason string) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, open, err := currentReportRun(ctx, tx, w.records, launch.Issue, claim.Token(launch.Claim))
		if err != nil || !open || run.Kept.ID != launch.Run {
			return err
		}
		added, err := record.KeepReportReturn(ctx, tx, launch.Issue, receipt)
		if err != nil || !added {
			return err
		}
		message := record.ReturnedReport{Role: claim.Role(launch.Role), Claim: claim.Token(launch.Claim), Session: launch.Session,
			Reason: reason, Run: launch.Run, Launch: launch.Launch, Receipt: receipt}
		row, err := record.NewOutboxRow(launch.Issue, message, w.clockNow())
		if err != nil {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	})
}

func (r *outbox) sendReportReturn(ctx context.Context, row record.OutboxRow, notice record.ReturnedReport) error {
	if r.reportSender == nil {
		return fmt.Errorf("report return executor has no Envoy sender")
	}
	if r.supervisor == nil {
		return fmt.Errorf("report return executor has no claim supervisor")
	}
	machine, found := r.supervisor.Machine(notice.Claim)
	if !found {
		return nil
	}
	err := machine.SendReportReturn(ctx, row.Issue, notice.Launch, notice.Session, func() error {
		return r.sendReportReturnToLaunch(ctx, row, notice)
	})
	if errors.Is(err, supervise.ErrMachineBusy) {
		return wait.Errorf("the report return waits for the machine of %s: %w", notice.Claim, err)
	}
	return err
}

func (r *outbox) sendReportReturnToLaunch(ctx context.Context, row record.OutboxRow, notice record.ReturnedReport) error {
	var launch record.ReportLaunch
	current, err := store.ReadOnly(ctx, r.pool, "read the launch owed a report return", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var found bool
		var err error
		launch, found, err = record.ReadReportLaunch(ctx, tx, notice.Run, notice.Launch)
		if err != nil || !found || launch.Retired || launch.Issue != row.Issue || launch.Session != notice.Session ||
			launch.Claim != string(notice.Claim) || launch.Role != string(notice.Role) {
			return false, err
		}
		run, open, err := currentReportRun(ctx, tx, r.records, row.Issue, notice.Claim)
		return open && run.Kept.ID == launch.Run, err
	})
	if err != nil || !current {
		return err
	}
	identity := reportIdentityLine(launch, notice.Receipt)
	if identity == "" {
		return fmt.Errorf("report return for %s has no task identity", notice.Run)
	}
	return r.reportSender(ctx, notify.Message{Target: launch.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
		Text: "Dispatch returned your report: " + notice.Reason + identity, IdempotencyKey: "report-return:" + notice.Receipt, LiveOnly: true})
}

func currentReportRun(ctx context.Context, tx pgx.Tx, records record.Store, issue string, token claim.Token) (record.Run, bool, error) {
	current, err := records.Issue(ctx, tx, issue)
	if err != nil || current == nil {
		return record.Run{}, false, err
	}
	run, known, err := records.RunOfClaim(ctx, tx, issue, current.Generation, token)
	return run, known && run.Mark == record.RunOpen, err
}
