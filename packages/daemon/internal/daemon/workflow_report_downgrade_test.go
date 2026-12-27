package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReportDowngradeRetiresTheExactAcceptedAndOutstandingLaunches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	held := downgradeWorker(t)
	pool, records, _, pending := reportLaunchFixture(t, held)
	normal := anotherDowngradeLaunch(pending, 2)
	giveReportLaunch(t, pool, normal)
	lostAcknowledgement := anotherDowngradeLaunch(pending, 3)
	localOnly := anotherDowngradeLaunch(pending, 4)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.PrepareReportLaunch(ctx, tx, lostAcknowledgement); err != nil {
			return err
		}
		if err := record.StartReportBind(ctx, tx, lostAcknowledgement); err != nil {
			return err
		}
		_, _, err := record.ChooseReportLaunch(ctx, tx, localOnly)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	client := &downgradeReports{launches: map[uint64]record.ReportLaunch{1: pending, 2: normal, 3: lostAcknowledgement},
		retired: map[uint64]bool{}, receipt: report.Receipt{ID: "28f8bf62-09bf-4943-9445-64dc5ef99a80", Issue: pending.Issue,
			Run: pending.Run, Session: pending.Session, Launch: pending.Launch, Status: report.Accepted}}
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	settlements := 0
	w.completeReport = func(_ context.Context, launch record.ReportLaunch, receipt report.Receipt) (string, string, error) {
		if launch.BindingID != pending.BindingID || receipt.ID != client.receipt.ID || receipt.Session != pending.Session {
			return "", "", fmt.Errorf("recovery received launch %s and receipt %+v", launch.BindingID, receipt)
		}
		settlements++
		return report.Applied, "", nil
	}
	outage := errors.New("receipt read unavailable")
	client.readErr = outage
	if err := w.prepareReportDowngrade(ctx); !errors.Is(err, outage) || client.receipt.Status != report.Accepted || client.retired[1] {
		t.Fatalf("failed read: error %v, disposition %s, launch retired %t", err, client.receipt.Status, client.retired[1])
	}
	client.readErr = nil
	client.retireErr = errors.New("retirement unavailable")
	if err := w.prepareReportDowngrade(ctx); !errors.Is(err, client.retireErr) || client.retired[2] {
		t.Fatalf("failed retirement: error %v, launch retired %t", err, client.retired[2])
	}
	client.retireErr = nil
	for range 2 {
		if err := w.prepareReportDowngrade(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if settlements != 1 || client.receipt.Status != report.Applied || client.acceptedCancels != 0 || len(client.retired) != 3 {
		t.Fatalf("settlements %d, disposition %s, cancellations of accepted work %d, Dispatch retirements %v", settlements, client.receipt.Status, client.acceptedCancels, client.retired)
	}
	var outstanding int
	if err := pool.QueryRow(ctx, `select count(*) from workflow_report_launches where issue=$1 and not retired`, held.Issue).Scan(&outstanding); err != nil || outstanding != 0 {
		t.Fatalf("outstanding local launches %d: %v", outstanding, err)
	}
}

func TestReportDowngradeWaitsForTheInFlightBindAndSurvivesRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	held := downgradeWorker(t)
	pool, records, run := reportRunFixture(t, held.Issue, held.Role)
	entered, release := make(chan struct{}), make(chan struct{})
	client := &downgradeReports{launches: map[uint64]record.ReportLaunch{}, retired: map[uint64]bool{}, bindEntered: entered, bindRelease: release}
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	binding := make(chan error, 1)
	go func() { binding <- w.registerReportLaunch(ctx, client, held, run) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the real registration never reached the Dispatch bind")
	}
	resumed := false
	t.Cleanup(func() {
		if !resumed {
			close(release)
		}
	})
	drain := make(chan error, 1)
	go func() { drain <- w.prepareReportDowngrade(ctx) }()
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		closed, err := store.ReadOnly(deadline, pool, "read the downgrade mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return record.ReportDowngradeStarted(ctx, tx, "LEGION")
		})
		if err != nil {
			t.Fatal(err)
		}
		if closed {
			break
		}
		select {
		case <-deadline.Done():
			t.Fatal("the daemon waited for the bind before closing admission")
		case <-time.After(time.Millisecond):
		}
	}
	competing := held
	competing.Generation++
	if err := w.registerReportLaunch(ctx, client, competing, run); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-drain:
		t.Fatalf("the drain finished with a bind in flight: %v", err)
	default:
	}
	close(release)
	resumed = true
	if err := <-binding; err != nil {
		t.Fatal(err)
	}
	if err := <-drain; err != nil {
		t.Fatal(err)
	}
	boot := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	if err := boot.restoreReportAdmission(ctx); err != nil {
		t.Fatal(err)
	}
	if err := boot.registerReportLaunch(ctx, client, competing, run); err != nil {
		t.Fatal(err)
	}
	if len(client.launches) != 1 || !client.retired[held.Generation] {
		t.Fatalf("Dispatch launches %v and retirements %v; expected only the existing in-flight binding, retired", client.launches, client.retired)
	}
	for range 2 {
		if err := boot.cancelReportDowngrade(ctx); err != nil {
			t.Fatal(err)
		}
	}
	restarted := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	if err := restarted.restoreReportAdmission(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.registerReportLaunch(ctx, client, competing, run); err != nil {
		t.Fatal(err)
	}
	if len(client.launches) != 2 || !client.retired[held.Generation] || client.retired[competing.Generation] {
		t.Fatalf("reopen must admit the new launch without reopening the retired one: launches %v, retirement %v", client.launches, client.retired)
	}
}

func TestReportDowngradeSettlesAnEvidenceRefusalForTheOriginalSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, w, client, launch, reads := newFreshSessionReportRig(t, false)
	accepted := client.receipt
	var notices []notify.Message
	rig.runner.reportSender = func(_ context.Context, msg notify.Message) error {
		notices = append(notices, msg)
		return nil
	}
	if err := w.prepareReportDowngrade(ctx); err == nil || !strings.Contains(err.Error(), "return notice") {
		t.Fatalf("the downgrade should wait for the original session's notice: %v", err)
	}
	if client.receipt.Status != report.Returned || client.receipt.ID != accepted.ID || client.receipt.Session != launch.Session ||
		client.retired || len(client.cancelled) != 0 || reads.Load() != 1 {
		t.Fatalf("receipt %+v, retired %t, cancellations %v, evidence reads %d", client.receipt, client.retired, client.cancelled, reads.Load())
	}
	rows, err := store.ReadOnly(ctx, rig.pool, "read the report return notice", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
		return rig.records.DueRows(ctx, tx, "LEGION", launch.Issue, []record.OutboxKind{record.OutboxKindReportReturn}, time.Now())
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected one notification for the original receipt, found %d: %v", len(rows), err)
	}
	if err := rig.runner.runRow(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || notices[0].Target != launch.Session || notices[0].IdempotencyKey != "report-return:"+accepted.ID ||
		!strings.Contains(notices[0].Text, "no open pull request") {
		t.Fatalf("the return notice was not delivered to the original session: %+v", notices)
	}
	if err := w.prepareReportDowngrade(ctx); err != nil || !client.retired {
		t.Fatalf("downgrade after the return notice: %v, Dispatch retired %t", err, client.retired)
	}
}

func prepareAfterReportReturn(t *testing.T, rig *freshSessionRig, w *workflowRuntime, launch record.ReportLaunch, receipt report.Receipt) {
	t.Helper()
	ctx := t.Context()
	if err := w.prepareReportDowngrade(ctx); err == nil || !strings.Contains(err.Error(), "return notice") {
		t.Fatalf("downgrade before acknowledging the original return = %v, want a pending notice", err)
	}
	wantFreshStopReturn(t, rig, launch, receipt, nil, false, false)
	if err := w.prepareReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestReportDowngradeRecoversAReturnWithoutALocalNotice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, w, client, launch, evidenceReads := newFreshSessionReportRig(t, false)
	const reason = "Return was committed before the daemon received its answer."
	receipt := client.receipt
	if err := client.ReturnRunReport(ctx, launch.Issue, launch.Run, receipt.ID, reason); err != nil {
		t.Fatal(err)
	}
	if got := outboxRowsOfKind(t, rig.pool, launch.Issue, record.OutboxKindReportReturn); got != 0 {
		t.Fatalf("the lost reply left %d local notices, want none", got)
	}
	if err := w.prepareReportDowngrade(ctx); err == nil || !strings.Contains(err.Error(), "return notice") {
		t.Fatalf("downgrade after the lost reply = %v, want it held by the recovered exact notice", err)
	}
	if err := w.prepareReportDowngrade(ctx); err == nil || !strings.Contains(err.Error(), "return notice") {
		t.Fatalf("downgrade retry before acknowledgement = %v, want the same hold", err)
	}
	wantFreshStopReturn(t, rig, launch, client.receipt, nil, false, false)
	if err := w.prepareReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	if evidenceReads.Load() != 0 || len(resumesOf(rig.rt, rig.implementer)) != 0 || len(rig.rt.CallsOf("Spawn")) != 1 ||
		outboxRowsOfKind(t, rig.pool, launch.Issue, record.OutboxKindReportReturn) != 0 {
		t.Fatalf("the recovered return repeated work: evidence reads %d, runtime calls %v", evidenceReads.Load(), rig.rt.Methods())
	}
}

func TestReportDowngradeRefusesAnAcceptedReceiptOnAnAlreadyRetiredRemoteLaunch(t *testing.T) {
	t.Parallel()
	held := downgradeWorker(t)
	pool, records, _, launch := reportLaunchFixture(t, held)
	client := &downgradeReports{launches: map[uint64]record.ReportLaunch{1: launch}, retired: map[uint64]bool{1: true},
		receipt: report.Receipt{ID: "28f8bf62-09bf-4943-9445-64dc5ef99a80", Issue: launch.Issue, Run: launch.Run,
			Session: launch.Session, Launch: launch.Launch, Status: report.Accepted}}
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	if err := w.prepareReportDowngrade(t.Context()); err == nil || !strings.Contains(err.Error(), client.receipt.ID) {
		t.Fatalf("the completed retirement hid the accepted receipt: %v", err)
	}
	if client.receipt.Status != report.Accepted || client.acceptedCancels != 0 {
		t.Fatalf("a refusal changed the receipt: %+v; accepted cancellations %d", client.receipt, client.acceptedCancels)
	}
}

func TestReportDowngradeSealsAnAttemptedBindThatNeverReachedDispatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	held := downgradeWorker(t)
	pool, records, run := reportRunFixture(t, held.Issue, held.Role)
	launch := reportLaunch(held, run)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.PrepareReportLaunch(ctx, tx, launch); err != nil {
			return err
		}
		return record.StartReportBind(ctx, tx, launch)
	}); err != nil {
		t.Fatal(err)
	}
	launchURL := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d", launch.Issue, launch.Run, launch.Launch)
	reportURL := fmt.Sprintf("/api/v2/issues/%s/runs/%s/report", launch.Issue, launch.Run)
	var supportsSeal atomic.Bool
	producer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == launchURL && r.URL.Query().Get("downgrade") == "true":
			if !supportsSeal.Load() {
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprint(w, `{"retired":true}`)
		case r.Method == http.MethodDelete && r.URL.Path == launchURL, r.Method == http.MethodGet && r.URL.Path == reportURL:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"code":"RUN_REPORT_NOT_FOUND","error":"no matching report or launch"}`)
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(producer.Close)
	client := dispatch.New(producer.URL, 0, nil)
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	if err := w.prepareReportDowngrade(ctx); err == nil || !strings.Contains(err.Error(), "did not confirm retirement") {
		t.Fatalf("an ordinary successful reply should not certify a seal: %v", err)
	}
	supportsSeal.Store(true)
	if err := w.prepareReportDowngrade(ctx); err != nil {
		t.Fatalf("the exact absent launch should be sealed instead of holding the rollback: %v", err)
	}
	var retired bool
	if err := pool.QueryRow(ctx, `select retired from workflow_report_launches where binding_id=$1`, launch.BindingID).Scan(&retired); err != nil || !retired {
		t.Fatalf("the binding must be recorded retired after Dispatch confirms the seal: retired %t, %v", retired, err)
	}
}

func TestReportDowngradeReconsidersTheWorkerWaitingForItsReceipt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, w, initial, launch, _ := newFreshSessionReportRig(t, true)
	client := &downgradeReports{launches: map[uint64]record.ReportLaunch{launch.Launch: launch},
		retired: map[uint64]bool{}, receipt: initial.receipt}
	w.dispatch = client
	w.completeReport = func(_ context.Context, held record.ReportLaunch, receipt report.Receipt) (string, string, error) {
		if held.Session != launch.Session || receipt.ID != initial.receipt.ID {
			return "", "", fmt.Errorf("wrong original session or receipt: %+v, %s", held, receipt.ID)
		}
		return report.Applied, "", nil
	}
	if err := rig.machine.Handle(ctx, supervise.RequestAskedRetry{Claim: rig.implementer, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("resume into the exact report retirement wait: %v", err)
	}
	testwait.Returns(t, "the launch waiting for the receipt", rig.machine.Wait)
	if got := len(resumesOf(rig.rt, rig.implementer)); got != 0 {
		t.Fatalf("the fixture did not hold the relaunch while the receipt was accepted: %d resumes", got)
	}
	if err := w.prepareReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the report settlement reconsidered the waiting launch", rig.machine.Wait)
	if got := len(resumesOf(rig.rt, rig.implementer)); got != 1 || client.receipt.Status != report.Applied {
		t.Fatalf("after exact retirement: %d resumes, receipt %+v; expected reconsideration of the same launch", got, client.receipt)
	}
}

func TestReportDowngradeWayBackRefusesUnverifiedLaunches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records, _, launch := reportLaunchFixture(t, downgradeWorker(t))
	wayBack, err := migrations.WayBack(20261224210017)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, wayBack, pgx.QueryExecModeSimpleProtocol); err == nil || !strings.Contains(err.Error(), "report bindings still need verification") {
		t.Fatalf("the rollback SQL did not refuse unverified bindings: %v", err)
	}
	if _, err := conn.Exec(ctx, "rollback"); err != nil {
		t.Fatal(err)
	}
	client := &downgradeReports{launches: map[uint64]record.ReportLaunch{1: launch}, retired: map[uint64]bool{}}
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	if err := w.prepareReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, wayBack, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("the rollback SQL refused the verified drain: %v", err)
	}
	var removed bool
	if err := conn.QueryRow(ctx, `select to_regclass('workflow_report_launches') is null`).Scan(&removed); err != nil || !removed {
		t.Fatalf("the downgrade did not remove the newer table: removed %t, %v", removed, err)
	}
}

func downgradeWorker(t *testing.T) supervise.Claim {
	t.Helper()
	return supervise.Claim{Issue: "LEGION-209", Role: claim.RoleImplementer,
		Token: mustClaimToken(t, "LEGION-209", claim.RoleImplementer), Session: "ses-original", Generation: 1}
}

func anotherDowngradeLaunch(launch record.ReportLaunch, number uint64) record.ReportLaunch {
	launch.Launch = number
	launch.Session = fmt.Sprintf("ses-worker-%d", number)
	launch.BindingID = fmt.Sprintf("c0999661-9c6b-425e-9edd-21c4a1a2d00%d", number)
	return launch
}

type downgradeReports struct {
	dispatch.Client
	dispatch.RunReports
	launches                 map[uint64]record.ReportLaunch
	retired                  map[uint64]bool
	receipt                  report.Receipt
	readErr, retireErr       error
	acceptedCancels          int
	bindEntered, bindRelease chan struct{}
}

func (*downgradeReports) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}

func (d *downgradeReports) BindReportLaunch(ctx context.Context, issue, run string, number uint64, binding report.Binding) error {
	if number == 1 && d.bindEntered != nil {
		close(d.bindEntered)
		select {
		case <-d.bindRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	d.launches[number] = record.ReportLaunch{Issue: issue, Run: run, Launch: number, Session: binding.Session, BindingID: binding.BindingID}
	return nil
}

func (d *downgradeReports) RunReport(_ context.Context, issue, run string) (report.Receipt, error) {
	if d.readErr != nil {
		return report.Receipt{}, d.readErr
	}
	if d.receipt.ID == "" || issue != d.receipt.Issue || run != d.receipt.Run {
		return report.Receipt{}, &dispatch.Error{Status: 404, Code: "RUN_REPORT_NOT_FOUND"}
	}
	return d.receipt, nil
}

func (d *downgradeReports) RunReportReceipt(ctx context.Context, issue, run, id string) (report.Receipt, error) {
	if id != d.receipt.ID {
		return report.Receipt{}, fmt.Errorf("read wrong receipt %s", id)
	}
	return d.RunReport(ctx, issue, run)
}

func (d *downgradeReports) RetireReportLaunch(_ context.Context, issue, run string, number uint64) (report.Retirement, error) {
	if number == 2 && d.retireErr != nil {
		return report.Retirement{}, d.retireErr
	}
	launch, found := d.launches[number]
	if !found {
		return report.Retirement{}, &dispatch.Error{Status: 404, Code: "RUN_REPORT_NOT_FOUND"}
	}
	if launch.Issue != issue || launch.Run != run {
		return report.Retirement{}, fmt.Errorf("unexpected retirement for %s/%s/%d", issue, run, number)
	}
	if !d.retired[number] && d.receipt.ForLaunch(issue, run, number, launch.Session) && d.receipt.Status != report.Returned {
		return report.Retirement{Receipt: &d.receipt}, nil
	}
	d.retired[number] = true
	return report.Retirement{}, nil
}

func (d *downgradeReports) RetireReportLaunchForDowngrade(ctx context.Context, issue, run string, number uint64, _ string) (report.Retirement, error) {
	answer, err := d.RetireReportLaunch(ctx, issue, run, number)
	if err != nil {
		return report.Retirement{}, err
	}
	if receipt := answer.Receipt; receipt != nil && receipt.Status == report.Accepted {
		return answer, nil
	}
	d.retired[number] = true
	return report.Retirement{Retired: true}, nil
}

func (d *freshSessionReportDispatch) RetireReportLaunchForDowngrade(ctx context.Context, issue, run string, number uint64, _ string) (report.Retirement, error) {
	answer, err := d.RetireReportLaunch(ctx, issue, run, number)
	if err == nil && (answer.Receipt == nil || answer.Receipt.Status == report.Applied) {
		return report.Retirement{Retired: true}, nil
	}
	return answer, err
}

func (d *downgradeReports) ApplyRunReport(_ context.Context, issue, run, id string) error {
	if issue != d.receipt.Issue || run != d.receipt.Run || id != d.receipt.ID || d.receipt.Status != report.Accepted {
		return fmt.Errorf("apply wrong or settled report %s/%s/%s", issue, run, id)
	}
	d.receipt.Status = report.Applied
	return nil
}

func (d *downgradeReports) CancelReportLaunch(_ context.Context, issue, run string, number uint64) error {
	if d.receipt.Status == report.Accepted {
		d.acceptedCancels++
		return fmt.Errorf("cancel reached accepted work")
	}
	if launch := d.launches[number]; launch.Issue != issue || launch.Run != run {
		return fmt.Errorf("cancel reached another launch")
	}
	d.retired[number] = true
	return nil
}

func TestReportDowngradeReturnsAnAcceptedReceiptTheRealCompleterFindsObsolete(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, workflow, initial, launch, evidenceReads := newFreshSessionReportRig(t, false)
	accepted := initial.receipt
	if tag, err := rig.pool.Exec(ctx, `update issues set generation=generation+1 where key=$1`, launch.Issue); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("advance past the accepted report's generation: %v", err)
	}
	runPath := fmt.Sprintf("/api/v2/issues/%s/runs/%s", launch.Issue, launch.Run)
	launchPath := fmt.Sprintf("%s/launches/%d", runPath, launch.Launch)
	var returned atomic.Bool
	var terminalReceiptReads atomic.Int32
	dispatchFixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == launchPath && r.URL.Query().Get("downgrade") == "true":
			switch proof := r.URL.Query().Get("obsolete_receipt"); proof {
			case accepted.ID:
				returned.Store(true)
			case "":
			default:
				t.Errorf("attempted to terminate a different receipt: %s", proof)
				w.WriteHeader(http.StatusConflict)
				return
			}
			if returned.Load() {
				_ = json.NewEncoder(w).Encode(map[string]bool{"retired": true})
			} else {
				_ = json.NewEncoder(w).Encode(report.Retirement{Receipt: &accepted})
			}
		case r.Method == http.MethodGet && (r.URL.Path == runPath+"/report" || r.URL.Path == runPath+"/reports/"+accepted.ID):
			receipt := accepted
			if returned.Load() {
				receipt.Status, receipt.Reason = report.Returned, "The report's original launch no longer runs this step."
				if r.URL.Path == runPath+"/reports/"+accepted.ID {
					terminalReceiptReads.Add(1)
				}
			}
			_ = json.NewEncoder(w).Encode(receipt)
		default:
			t.Errorf("settling obsolete work attempted %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(dispatchFixture.Close)
	workflow.dispatch = dispatch.New(dispatchFixture.URL, 0, nil)
	if err := workflow.prepareReportDowngrade(ctx); err != nil {
		t.Fatalf("the obsolete receipt should be returned for the exact retired launch: %v", err)
	}
	if !returned.Load() || terminalReceiptReads.Load() != 1 || evidenceReads.Load() != 0 {
		t.Fatalf("receipt returned = %t, exact terminal reads = %d, evidence reads = %d; want to confirm the exact return without evaluating obsolete work",
			returned.Load(), terminalReceiptReads.Load(), evidenceReads.Load())
	}
}

func TestReportDowngradeSealsTheExactAttemptAfterADefiniteBindRefusal(t *testing.T) {
	t.Parallel()
	for _, refusalCode := range []string{"RUN_REPORT_CONFLICT", "ISSUE_CLOSED"} {
		t.Run(refusalCode, func(t *testing.T) {
			ctx := t.Context()
			held := downgradeWorker(t)
			pool, records, run := reportRunFixture(t, held.Issue, held.Role)
			prefix := "/api/v2/issues/" + held.Issue
			stepPrefix := "/api/v1/issues/" + held.Issue + "/steps/"
			runPath := prefix + "/runs/" + run.Kept.ID
			launchPath := fmt.Sprintf("%s/launches/%d", runPath, held.Generation)
			var sealed atomic.Int32
			producer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, stepPrefix):
					_ = json.NewEncoder(w).Encode(map[string]any{})
				case r.Method == http.MethodPut && r.URL.Path == launchPath:
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": refusalCode, "error": "Dispatch refused this exact bind"})
				case r.Method == http.MethodDelete && r.URL.Path == launchPath && r.URL.Query().Get("downgrade") == "true":
					sealed.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]bool{"retired": true})
				case r.Method == http.MethodGet && r.URL.Path == runPath+"/report":
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": "RUN_REPORT_NOT_FOUND", "error": "no report"})
				default:
					t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(producer.Close)
			client := dispatch.New(producer.URL, 0, nil)
			w := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
			var refusal *dispatch.Error
			if err := w.registerReportLaunch(ctx, client, held, run); !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != refusalCode {
				t.Fatalf("the bind did not receive the definite Dispatch refusal %s: %v", refusalCode, err)
			}
			if err := w.prepareReportDowngrade(ctx); err != nil || sealed.Load() != 1 {
				t.Fatalf("expected one verified seal for %s: seals %d, %v", launchPath, sealed.Load(), err)
			}
		})
	}
}

func TestReportDowngradeControlsVerifyAnEmptyProjectWithoutWorkflow(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	if cfg.DispatchURL != "" {
		t.Fatal("the test daemon unexpectedly has a Dispatch workflow")
	}
	controls := make(chan [2]func(context.Context) error, 1)
	options := fakeRuntime(fake.NewRuntime(), &built{})
	options.reportDowngrade = func(prepare, cancel func(context.Context) error) {
		if prepare != nil {
			controls <- [2]func(context.Context) error{prepare, cancel}
		}
	}
	startDaemon(t, cfg, options)
	select {
	case operations := <-controls:
		for _, op := range operations {
			if err := op(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	default:
		t.Fatal("the running daemon did not register downgrade controls for its empty project")
	}
}
