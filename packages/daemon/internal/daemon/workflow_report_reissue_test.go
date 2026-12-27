package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCancellingReportDowngradeReissuesTheStillOpenTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, w, client, old, _ := newFreshSessionReportRig(t, false, func(rig *freshSessionRig, w *workflowRuntime) {
		rig.sup.deps.ReportTaskText = w.reportTaskText
		rig.sup.deps.TaskText = w.taskText
	})
	ordinal := markReissueRunReportable(t, rig, old)
	original := rig.machine.Claim()
	if original.State != supervise.StateIdle || original.Session != old.Session || original.Generation != old.Launch || original.Locator == nil {
		t.Fatalf("the original reportable worker is not idle and live: %+v", original)
	}
	client.receipt.Status = report.Returned
	client.receipt.Reason = "The selected head was not delivered."
	producer := &reissuedReportDispatch{freshSessionReportDispatch: client, ordinal: ordinal}
	w.dispatch = producer
	rig.runner.reissueRunReport = w.reissueRunReport
	prepareAfterReportReturn(t, rig, w, old, client.receipt)
	if !client.retired {
		t.Fatal("the downgrade left the original producer binding open")
	}
	candidates, err := store.ReadOnly(ctx, rig.pool, "inspect the reissue selection", func(ctx context.Context, tx pgx.Tx) ([]record.ReportLaunch, error) {
		return record.ReportDowngradeReissues(ctx, tx, w.dispatchProject)
	})
	if err != nil || len(candidates) != 1 || candidates[0].BindingID != old.BindingID {
		t.Fatalf("cancel should have one candidate, got %+v: %v", candidates, err)
	}
	for range 2 {
		if err := w.cancelReportDowngrade(ctx); err != nil {
			t.Fatalf("cancel downgrade: %v", err)
		}
	}
	var stale *dispatch.Error
	oldReport := report.Submission{Launch: old.Launch, BindingID: old.BindingID, Session: old.Session,
		AfterReceipt: client.receipt.ID, Facts: client.receipt.Facts}
	if _, err := producer.SubmitRunReport(ctx, old.Issue, old.Run, oldReport); !errors.As(err, &stale) || stale.Status != http.StatusConflict {
		t.Fatalf("the original prompt remained usable after cancellation: %v", err)
	}
	reopened := &workflowRuntime{pool: w.pool, records: w.records, dispatch: w.dispatch, dispatchProject: w.dispatchProject, issueLocks: w.issueLocks, log: w.log}
	reopened.outboxWake.Store(rig.runner)
	if err := reopened.restoreReportAdmission(ctx); err != nil {
		t.Fatal(err)
	}
	rig.runner.reissueRunReport = reopened.reissueRunReport
	workReissueRows(t, rig)
	current := rig.machine.Claim()
	resumes := resumesOf(rig.rt, rig.implementer)
	if current.Generation != original.Generation+1 || len(resumes) != 1 || resumes[0].Spec.ResumeSessionID != original.Session {
		t.Fatalf("the retired binding %s should be replaced by one resume of %s at generation %d; got generation %d and resumes %+v",
			old.BindingID, original.Session, original.Generation+1, current.Generation, resumes)
	}
	before := len(rig.conn.Prompts())
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: rig.implementer, Generation: current.Generation},
		supervise.RequestRegister{Claim: rig.implementer, Generation: current.Generation, Session: original.Session, SessionFile: original.SessionFile,
			PluginContract: api.DaemonAPIDispatchRunReports()},
		supervise.RequestReady{Claim: rig.implementer, Generation: current.Generation, Session: original.Session},
	} {
		rig.must(ev)
	}
	testwait.Returns(t, "the replacement process's first message", rig.machine.Wait)
	if pending := rig.machine.Claim().Pending; pending != nil && pending.Relaunch() {
		rig.must(supervise.StreamTurnStart{Claim: rig.implementer})
		rig.must(supervise.StreamTurnEnd{Claim: rig.implementer})
		rig.must(supervise.StreamPromptResult{Claim: rig.implementer, DeliveryID: pending.ID, AgentInvoked: true})
		testwait.Returns(t, "the replacement process's first turn", rig.machine.Wait)
	}
	workReissueRows(t, rig)
	if err := reopened.cancelReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	workReissueRows(t, rig)
	var identity reportTaskIdentity
	delivered := 0
	for _, prompt := range rig.conn.Prompts()[before:] {
		_, raw, found := strings.Cut(prompt.Message, "\n\nTask report identity: ")
		if !found {
			continue
		}
		if err := json.Unmarshal([]byte(raw), &identity); err != nil || !strings.Contains(prompt.Message, client.receipt.Reason) {
			t.Fatalf("replacement does not carry the report return and its new identity: %q, %v", prompt.Message, err)
		}
		delivered++
	}
	if delivered != 1 || identity.Run != old.Run || identity.Launch != current.Generation || identity.BindingID == old.BindingID || identity.BindingID == "" || identity.AfterReceipt != "" {
		t.Fatalf("delivered %d replacement identities, got %+v; want one new launch on the same run; prompts: %+v", delivered, identity, rig.conn.Prompts())
	}
	if receipt, err := producer.SubmitRunReport(ctx, old.Issue, identity.Run, report.Submission{Launch: identity.Launch, BindingID: identity.BindingID,
		Session: original.Session, Facts: client.receipt.Facts}); err != nil || !receipt.ForLaunch(old.Issue, old.Run, identity.Launch, original.Session) {
		t.Fatalf("submit the delivered report identity: %+v, %v", receipt, err)
	}
	if _, err := producer.SubmitRunReport(ctx, old.Issue, old.Run, oldReport); !errors.As(err, &stale) || stale.Status != http.StatusConflict {
		t.Fatalf("a replacement reopened the retired prompt: %v", err)
	}
	kept, err := store.ReadOnly(ctx, rig.pool, "read the old exact launch", func(ctx context.Context, tx pgx.Tx) (struct {
		launch record.ReportLaunch
		found  bool
	}, error) {
		launch, found, err := record.ReadReportLaunch(ctx, tx, old.Run, old.Launch)
		return struct {
			launch record.ReportLaunch
			found  bool
		}{launch, found}, err
	})
	if err != nil || !kept.found || !kept.launch.Retired || kept.launch.BindingID != old.BindingID {
		t.Fatalf("the exact predecessor did not stay retired: %+v, %v", kept, err)
	}
}

func TestCancellingReportDowngradeLeavesDisplacedAndAcceptedWorkAlone(t *testing.T) {
	t.Parallel()
	for _, accepted := range []bool{false, true} {
		t.Run(fmt.Sprintf("current acceptance=%t", accepted), func(t *testing.T) {
			ctx := t.Context()
			rig, w, client, launch, _ := newFreshSessionReportRig(t, false)
			markReissueRunReportable(t, rig, launch)
			original := rig.machine.Claim()
			if accepted {
				client.readErr = errors.New("the accepted receipt is temporarily unreadable")
				if err := w.prepareReportDowngrade(ctx); err == nil {
					t.Fatal("the drain should hold the unresolved accepted receipt")
				}
			} else {
				client.receipt.Status, client.receipt.Reason = report.Returned, "The selected head was not delivered."
				prepareAfterReportReturn(t, rig, w, launch, client.receipt)
				if _, err := rig.pool.Exec(ctx, `update issues set generation=generation+1 where key=$1`, launch.Issue); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.cancelReportDowngrade(ctx); err != nil {
				t.Fatal(err)
			}
			workReissueRows(t, rig)
			if current := rig.machine.Claim(); current.Generation != original.Generation || current.Session != original.Session || len(resumesOf(rig.rt, rig.implementer)) != 0 {
				t.Fatalf("cancel changed a claim which owns displaced or unresolved work: %+v", current)
			}
			if accepted && (client.retired || client.receipt.Status != report.Accepted) {
				t.Fatalf("cancel changed an accepted receipt: %+v", client.receipt)
			}
		})
	}
}

func TestCancellingReportDowngradeQueuesReissueWithoutAWorkflow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, w, client, launch, _ := newFreshSessionReportRig(t, false)
	markReissueRunReportable(t, rig, launch)
	client.receipt.Status, client.receipt.Reason = report.Returned, "The selected head was not delivered."
	prepareAfterReportReturn(t, rig, w, launch, client.receipt)
	control := &workflowRuntime{pool: rig.pool, dispatchProject: rig.issue.Project, log: quietLogger()}
	if err := control.cancelReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ReadOnly(ctx, rig.pool, "read the replacement queued while workflow is disabled", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
		return rig.records.DueRows(ctx, tx, rig.issue.Project, launch.Issue, []record.OutboxKind{record.OutboxKindReportRead}, time.Now())
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected one persisted report reissue, got %d: %v", len(rows), err)
	}
	payload, err := record.DecodeOutboxPayload(rows[0])
	if err != nil || payload != (record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Reissue: true}) {
		t.Fatalf("wrong queued reissue: %+v, %v", payload, err)
	}
}

func markReissueRunReportable(t *testing.T, rig *freshSessionRig, launch record.ReportLaunch) int64 {
	t.Helper()
	var ordinal int64
	err := rig.pool.QueryRow(t.Context(), `update step_starts set record=jsonb_set(record,'{reportable}','true')
		where issue=$1 and record->>'id'=$2 and run='open' returning starts`, launch.Issue, launch.Run).Scan(&ordinal)
	if err != nil {
		t.Fatalf("mark the fixture's exact run reportable: %v", err)
	}
	return ordinal
}

func workReissueRows(t *testing.T, rig *freshSessionRig) {
	t.Helper()
	if _, err := rig.pool.Exec(t.Context(), `update outbox set next_at=now()-interval '1 second' where issue=$1 and kind='report_read'`, rig.issue.Key); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ReadOnly(t.Context(), rig.pool, "read queued report reissues", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
		return rig.records.DueRows(ctx, tx, "LEGION", rig.issue.Key, []record.OutboxKind{record.OutboxKindReportRead}, time.Now().Add(time.Hour))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := rig.runner.runRow(t.Context(), row); err != nil {
			t.Logf("run report row %d: %v", row.ID, err)
		}
		var last string
		if err := rig.pool.QueryRow(t.Context(), `select last_error from outbox where id=$1`, row.ID).Scan(&last); err == nil && last != "" {
			t.Logf("report row %d kept: %s", row.ID, last)
		}
	}
	testwait.Returns(t, "the decisions after cancelling downgrade", rig.machine.Wait)
}

type reissuedReportDispatch struct {
	*freshSessionReportDispatch
	binding report.Binding
	number  uint64
	ordinal int64
}

func (d *reissuedReportDispatch) PutStep(_ context.Context, issue, run string, _ dispatch.StepWrite) error {
	if issue != d.launch.Issue || run == "" {
		return fmt.Errorf("unexpected step projection %s/%s", issue, run)
	}
	return nil
}

func (d *reissuedReportDispatch) BindReportLaunch(_ context.Context, issue, run string, number uint64, binding report.Binding) error {
	if !d.retired || issue != d.launch.Issue || run != d.launch.Run || number <= d.launch.Launch || binding.Session != d.launch.Session ||
		binding.BindingID == "" || binding.BindingID == d.launch.BindingID || binding.Start != d.ordinal {
		return fmt.Errorf("invalid replacement binding for %s/%s/%d: %+v", issue, run, number, binding)
	}
	if d.number != 0 && (number != d.number || binding != d.binding) {
		return errors.New("the durable reissue attempted two different successor bindings")
	}
	d.number, d.binding = number, binding
	return nil
}

func (d *reissuedReportDispatch) SubmitRunReport(_ context.Context, issue, run string, input report.Submission) (report.Receipt, error) {
	if issue != d.launch.Issue || run != d.launch.Run || input.Launch != d.number || input.Session != d.binding.Session || input.BindingID != d.binding.BindingID || input.AfterReceipt != "" {
		return report.Receipt{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT", Message: "the report binding is not current"}
	}
	return report.Receipt{ID: "a3f7bc24-5470-4e67-ac74-4f1a95c0af95", Issue: issue, Run: run, Launch: input.Launch, Session: input.Session, Status: report.Accepted}, nil
}
