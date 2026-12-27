package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runreport"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type workflowReportWake struct{ w *workflowRuntime }

func (h workflowReportWake) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	return h.w.reportWake(ctx, tx, fact)
}

type reportTaskIdentity struct {
	Run          string `json:"run"`
	Launch       uint64 `json:"launch"`
	BindingID    string `json:"binding_id"`
	AfterReceipt string `json:"after_receipt,omitempty"`
	reportTaskContext
}

type reportTaskContext struct {
	Phase       phase.Phase        `json:"phase"`
	Branch      string             `json:"branch,omitempty"`
	PullRequest *reportTaskRequest `json:"pull_request,omitempty"`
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
	end, admitted := w.reportAdmission.begin()
	if !admitted {
		return nil
	}
	defer end()
	var launch record.ReportLaunch
	var starts []record.Run
	var prepare bool
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launch, prepare, err = record.PrepareReportLaunch(ctx, tx, reportLaunch(c, run))
		if err != nil || !prepare {
			return err
		}
		starts, err = record.ReportStarts(ctx, tx, run.Ref)
		return err
	})
	if err != nil || !prepare {
		return err
	}
	found := false
	for _, projected := range starts {
		if projected.Kept.ID == "" {
			return fmt.Errorf("report slot of %s has a durable start %d without a projected run ID", c.Issue, projected.Ref.Starts())
		}
		start := stepWriteOf(projected.Kept)
		start.StartOrdinal = projected.Ref.Starts()
		if err := w.dispatch.PutStep(ctx, c.Issue, projected.Kept.ID, start); err != nil {
			return err
		}
		found = found || projected.Ref == run.Ref && projected.Kept.ID == launch.Run
	}
	if !found {
		return fmt.Errorf("report slot of %s does not hold started run %s", c.Issue, launch.Run)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.StartReportBind(ctx, tx, launch)
	}); err != nil {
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
	end, admitted := w.reportAdmission.begin()
	if !admitted {
		return ""
	}
	defer end()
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

func (w *workflowRuntime) checkBoundReports(ctx context.Context, c supervise.Claim) (supervise.ReportWait, error) {
	checked, err := w.boundReportCustody(ctx, c, readAcceptedReport)
	return checked.Waiting, err
}

func readAcceptedReport(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch) (*report.Receipt, error) {
	receipt, err := client.RunReport(ctx, launch.Issue, launch.Run)
	if dispatch.Missing(err) && !dispatch.NoRoute(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if receipt.Status == report.Accepted && receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
		return &receipt, nil
	}
	return nil, nil
}

func (w *workflowRuntime) retireBoundReports(ctx context.Context, c supervise.Claim) (supervise.ReportRetirement, error) {
	if c.Issue == "" || !c.Launched() {
		return supervise.ReportRetirement{}, nil
	}
	unlock, locked := w.issueLocks.TryLock(ctx, c.Issue)
	if !locked {
		return supervise.ReportRetirement{}, wait.New("the report launch waits for its issue's decision to finish")
	}
	defer unlock()
	return w.boundReportCustody(ctx, c, func(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch) (*report.Receipt, error) {
		if launch.Launch == c.Generation && launch.Session == c.Session {
			if err := w.recoverCurrentReportReturn(ctx, client, launch); err != nil {
				return nil, err
			}
		}
		receipt, err := runreport.Retire(ctx, client, launch)
		if err != nil || receipt != nil && receipt.Status == report.Accepted {
			return receipt, err
		}
		if err := w.keepReportReturn(ctx, launch, receipt); err != nil {
			return nil, err
		}
		return nil, runreport.MarkRetired(ctx, w.pool, launch)
	})
}

func (w *workflowRuntime) recoverCurrentReportReturn(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch) error {
	receipt, err := client.RunReport(ctx, launch.Issue, launch.Run)
	if err != nil && (!dispatch.Missing(err) || dispatch.NoRoute(err)) {
		return err
	}
	if err == nil && receipt.Status == report.Returned && receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
		return w.keepReportReturn(ctx, launch, &receipt)
	}
	return w.keepReportReturn(ctx, launch, nil)
}

func (w *workflowRuntime) keepReportReturn(ctx context.Context, launch record.ReportLaunch, receipt *report.Receipt) error {
	if receipt != nil {
		if err := w.tellReturnedReport(ctx, launch, receipt.ID, receipt.Reason); err != nil {
			return err
		}
	}
	pending, err := store.ReadOnly(ctx, w.pool, "read the report return before releasing the launch", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.ReportReturnPending(ctx, tx, launch)
	})
	if err != nil {
		return err
	}
	if pending {
		return wait.New("the original session is still owed a report return notice")
	}
	return nil
}

func (w *workflowRuntime) boundReportCustody(ctx context.Context, c supervise.Claim,
	check func(context.Context, dispatch.RunReports, record.ReportLaunch) (*report.Receipt, error)) (supervise.ReportRetirement, error) {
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
		receipt, err := check(ctx, client, launch)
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
	if launch.Retired {
		settled = true
		return nil
	}
	if read.Cancel {
		settled = true
		return w.cancelReportLaunch(ctx, client, launch)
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
	settled = true
	settledReceipt = receipt.ID
	err = w.settleRunReport(ctx, client, launch, receipt)
	if errors.Is(err, errNoReportDisposition) {
		return w.cancelReportLaunch(ctx, client, launch)
	}
	return err
}

var errNoReportDisposition = errors.New("the report's original launch is no longer current")

func (w *workflowRuntime) settleRunReport(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch, receipt report.Receipt) error {
	issue := launch.Issue
	status, reason := receipt.Status, receipt.Reason
	if status == report.Accepted {
		var err error
		status, reason, err = w.completeReport(ctx, launch, receipt)
		if err != nil {
			w.log.Warn("report evidence unavailable", "issue", issue, "run", launch.Run, "receipt", receipt.ID, "error", err)
			return err
		}
	}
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
		return errNoReportDisposition
	default:
		return fmt.Errorf("report %s has unknown state %q", receipt.ID, status)
	}
}

func (w *workflowRuntime) cancelReportLaunch(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch) error {
	end, admitted := w.reportAdmission.begin()
	if !admitted {
		return runreport.ErrCancellationHeldForDowngrade
	}
	defer end()
	return runreport.Cancel(ctx, w.pool, client, launch)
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
	if receipt == "" || strings.TrimSpace(reason) == "" {
		return errors.New("Dispatch did not identify a returned receipt and its reason")
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, open, err := currentReportRun(ctx, tx, w.records, launch.Issue, claim.Token(launch.Claim))
		if err != nil || !open || run.Kept.ID != launch.Run {
			return err
		}
		added, err := w.records.MarkProcessed(ctx, tx, "report-return", receipt)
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

var errReportReturnUndelivered = errors.New("the report return notice was not delivered")

func (r *outbox) sendReportReturn(ctx context.Context, row record.OutboxRow, notice record.ReturnedReport) error {
	if r.reportSender == nil {
		return fmt.Errorf("report return executor has no Envoy sender")
	}
	if r.supervisor == nil {
		return fmt.Errorf("report return executor has no claim supervisor")
	}
	machine, found := r.supervisor.Machine(notice.Claim)
	expires := row.CreatedAt.Add(sessiontiming.KnownSessionRetention)
	retryRecipient := func(cause error) error {
		if r.now().Before(expires) {
			return wait.Errorf("the report return waits for its original session %s: %v", notice.Session, cause)
		}
		return fmt.Errorf("%w: the original session %s was unavailable until expiry: %v", errReportReturnUndelivered, notice.Session, cause)
	}
	if found {
		ran, err := machine.SendReportReturn(ctx, row.Issue, notice.Launch, notice.Session, func(retained bool) error {
			err := r.sendReportReturnToLaunch(ctx, row, notice)
			if retained && errors.Is(err, notify.ErrRefused) {
				return retryRecipient(err)
			}
			return err
		})
		if errors.Is(err, supervise.ErrMachineBusy) {
			return wait.Errorf("the report return waits for the machine of %s: %w", notice.Claim, err)
		}
		if ran || err != nil {
			return err
		}
	}
	stored, exists, err := r.supervisor.deps.Store.ReadClaim(ctx, notice.Claim)
	if err != nil {
		return err
	}
	if !exists || stored.Over || stored.Issue != row.Issue || stored.Generation != notice.Launch || stored.Session != notice.Session {
		return fmt.Errorf("%w: the original launch no longer holds the claim", errReportReturnUndelivered)
	}
	return retryRecipient(errors.New("the supervisor has not confirmed the original launch's custody"))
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
	if err != nil {
		return err
	}
	if !current {
		return fmt.Errorf("%w: the original binding no longer runs the task", errReportReturnUndelivered)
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
