package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCancelDowngradeReconcilesALostSuccessorRetirementReply(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		lostReplies int
		hold        bool
		returned    bool
	}{
		{"retirement reply lost", 1, false, false},
		{"first cancel also loses the reply", 2, false, false},
		{"the original worker is manually held", 1, true, false},
		{"a returned successor never gave out its task", 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkCancelDowngradeReconcilesLostRetirement(t, tc.lostReplies, tc.hold, false, tc.returned)
		})
	}
}

func TestCancelDowngradeProtectsAResumedSuccessor(t *testing.T) {
	t.Parallel()
	checkCancelDowngradeReconcilesLostRetirement(t, 1, true, true, false)
}

func checkCancelDowngradeReconcilesLostRetirement(t *testing.T, lostReplies int, hold, resumeDuringCancel, returned bool) {
	t.Helper()
	ctx := t.Context()
	rig, w, client, original, _ := newFreshSessionReportRig(t, false)
	client.receipt.Status = report.Returned
	client.receipt.Reason = "The selected head was not delivered."
	worker := rig.machine.Claim()
	remote := &lostSuccessorRetirement{
		interruptedReissueProducer: &interruptedReissueProducer{
			reissuedReportDispatch: &reissuedReportDispatch{
				freshSessionReportDispatch: client, ordinal: markReissueRunReportable(t, rig, original),
			}, loseSuccessorReply: true,
		}, lostReplies: lostReplies,
	}
	w.dispatch = remote
	rig.runner.reissueRunReport = w.reissueRunReport
	prepareAfterReportReturn(t, rig, w, original, client.receipt)
	if err := w.cancelReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	workReissueRows(t, rig)
	number := original.Launch + 1
	if c := rig.machine.Claim(); c.Generation != worker.Generation || c.Session != worker.Session || remote.number != number {
		t.Fatalf("the interrupted bind should leave the original process current: claim=%+v, attempted=%d", c, remote.number)
	}
	id := remote.binding.BindingID
	if id == "" {
		t.Fatal("the interrupted bind did not reach Dispatch")
	}
	if returned {
		remote.returnedSuccessor = &report.Receipt{
			ID: "28f8bf62-09bf-4943-9445-64dc5ef99a89", Issue: original.Issue, Run: original.Run,
			Launch: number, Session: original.Session, Status: report.Returned, Reason: "Dispatch returned the prospective report.",
		}
	}
	if err := w.cancelReportDowngrade(ctx); err != nil || remote.retiredSuccessor != 0 || remote.successorDeletes != 0 {
		t.Fatalf("cancel with admission already open touched the prospective binding: err=%v, retired=%d, writes=%d",
			err, remote.retiredSuccessor, remote.successorDeletes)
	}
	if err := w.prepareReportDowngrade(ctx); !errors.Is(err, errLostRetirementReply) || remote.retiredSuccessor != number {
		t.Fatalf("the second prepare did not lose the reply after retirement: err=%v, retired=%d", err, remote.retiredSuccessor)
	}
	if hold {
		path := "/legion/v1/operator/claims/" + string(rig.implementer) + "/stop"
		if answer := rig.operator(http.MethodPost, path, struct{}{}); answer.Code != http.StatusOK {
			t.Fatalf("stopping the original worker answered %d: %s", answer.Code, answer.Body)
		}
		if c := rig.machine.Claim(); !c.HoldsStoppedReportSession() || c.Generation != original.Launch || c.Session != original.Session {
			t.Fatalf("fixture lost the original held worker: %+v", c)
		}
	}
	readBack := func() (closed, verified bool) {
		t.Helper()
		var attempted, given bool
		if err := rig.pool.QueryRow(ctx, `select bind_started, given is not null, retired and downgrade_verified
			from workflow_report_launches where issue=$1 and run=$2 and launch=$3 and binding_id=$4`,
			original.Issue, original.Run, number, id).Scan(&attempted, &given, &verified); err != nil || !attempted || given {
			t.Fatalf("missing exact ungiven successor: attempted=%t given=%t error=%v", attempted, given, err)
		}
		var err error
		closed, err = store.ReadOnly(ctx, rig.pool, "read the durable downgrade latch", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return record.ReportDowngradeStarted(ctx, tx, w.dispatchProject)
		})
		if err != nil {
			t.Fatal(err)
		}
		return closed, verified
	}
	if closed, verified := readBack(); !closed || verified {
		t.Fatalf("lost reply should leave durable admission closed and the successor unverified: closed=%t verified=%t", closed, verified)
	}
	if resumeDuringCancel {
		waiting, continueCancel := make(chan string, 1), make(chan struct{})
		continueVerification := sync.OnceFunc(func() { close(continueCancel) })
		t.Cleanup(continueVerification)
		w.issueLocks.Waiting = func(issue string) {
			waiting <- issue
			<-continueCancel
		}
		unlock := sync.OnceFunc(w.issueLocks.Lock(original.Issue))
		t.Cleanup(unlock)
		result := make(chan error, 1)
		go func() { result <- w.cancelReportDowngrade(ctx) }()
		select {
		case issue := <-waiting:
			if issue != original.Issue {
				t.Fatalf("cancel locked a different issue: %s", issue)
			}
		case <-testwait.Context(t).Done():
			t.Fatal("cancel did not select the abandoned successor and wait for the issue lock")
		}
		unlock()
		path := "/legion/v1/operator/claims/" + string(rig.implementer) + "/retry"
		before := roleStartRows(t, rig.pool, original.Issue, claim.RoleImplementer)
		if answer := rig.operator(http.MethodPost, path, struct{}{}); answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
			t.Fatalf("resuming the original held worker answered %d: %s", answer.Code, answer.Body)
		}
		after := roleStartRows(t, rig.pool, original.Issue, claim.RoleImplementer)
		if len(after) != len(before)+1 {
			t.Fatalf("the manual retry added %d implementer starts, want exactly one", len(after)-len(before))
		}
		if err := rig.runner.execute(ctx, after[len(before)].row); err != nil {
			t.Fatalf("execute the manual retry before cancellation takes the issue lock: %v", err)
		}
		testwait.Returns(t, "the manual resume to write the successor's generation", rig.machine.Wait)
		if c := rig.machine.Claim(); c.Generation != number || c.Session != original.Session {
			t.Fatalf("the manually resumed worker did not take the candidate generation: %+v", c)
		}
		continueVerification()
		select {
		case err := <-result:
			if err == nil {
				t.Error("cancel reopened after the selected successor became current")
			}
		case <-testwait.Context(t).Done():
			t.Fatal("cancel did not finish after the current generation changed")
		}
		if err := w.cancelReportDowngrade(ctx); err == nil {
			t.Error("retry reopened admission for a now-current successor with uncertain retirement")
		}
		if closed, verified := readBack(); !closed || verified || remote.successorDeletes != 1 {
			t.Fatalf("cancel treated the current successor as an abandoned binding: closed=%t verified=%t writes=%d",
				closed, verified, remote.successorDeletes)
		}
		return
	}
	if lostReplies > 1 {
		if err := w.cancelReportDowngrade(ctx); !errors.Is(err, errLostRetirementReply) {
			t.Fatalf("cancel must refuse to reopen while the exact retirement acknowledgement is still lost: %v", err)
		}
		if closed, verified := readBack(); !closed || verified {
			t.Fatalf("refused cancel changed durable state: closed=%t verified=%t", closed, verified)
		}
		if end, admitted := w.reportAdmission.begin(); admitted {
			end()
			t.Fatal("the refused cancel reopened in-memory admission")
		}
	}
	if returned {
		if err := w.cancelReportDowngrade(ctx); err == nil || !strings.Contains(err.Error(), "owed a report return notice") {
			t.Fatalf("cancellation with an unsettled successor return = %v, want the exact return to be held", err)
		}
		if closed, verified := readBack(); !closed || verified {
			t.Fatalf("cancellation released admission before settling the return: closed=%t verified=%t", closed, verified)
		}
		rows, err := store.ReadOnly(ctx, rig.pool, "read the exact successor's return", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
			return rig.records.DueRows(ctx, tx, "LEGION", original.Issue, []record.OutboxKind{record.OutboxKindReportReturn}, time.Now())
		})
		if err != nil || len(rows) != 1 {
			t.Fatalf("found %d pending successor notices: %v", len(rows), err)
		}
		rig.runner.reportSender = func(_ context.Context, msg notify.Message) error {
			t.Errorf("the original worker cannot receive a notice for its ungiven successor: %+v", msg)
			return nil
		}
		err = rig.runner.execute(ctx, rows[0])
		if !errors.Is(err, errReportReturnUndelivered) || !permanentRefusal(rows[0], err) {
			t.Fatalf("the ungiven successor's notice = %v, want terminal non-delivery", err)
		}
		var logs bytes.Buffer
		rig.runner.log = slog.New(slog.NewJSONHandler(&logs, nil))
		if err := rig.runner.runRow(ctx, rows[0]); err != nil {
			t.Fatalf("record non-delivery of the successor's notice: %v", err)
		}
		if left := outboxRowsOfKind(t, rig.pool, original.Issue, record.OutboxKindReportReturn); left != 0 ||
			!strings.Contains(logs.String(), "undelivered") || !strings.Contains(logs.String(), remote.returnedSuccessor.ID) {
			t.Fatalf("non-delivery left %d rows or did not record the exact receipt: %s", left, logs.String())
		}
		lostReplies++
	}
	if err := w.cancelReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	if closed, verified := readBack(); closed || !verified || remote.successorDeletes != lostReplies+1 {
		t.Errorf("cancel reopened without reconciling the exact successor: closed=%t verified=%t retirement calls=%d", closed, verified, remote.successorDeletes)
	}
	workReissueRows(t, rig)
	if hold {
		if c := rig.machine.Claim(); !c.HoldsStoppedReportSession() || c.Generation != original.Launch ||
			len(resumesOf(rig.rt, rig.implementer)) != 0 || outboxRowsOfKind(t, rig.pool, original.Issue, record.OutboxKindReportRead) != 1 {
			t.Fatalf("cancel displaced the held worker or discarded its queued reissue: %+v", c)
		}
		return
	}
	if c := rig.machine.Claim(); c.Generation != number+1 || c.Session != worker.Session || remote.number != number+1 ||
		remote.retiredBindReplays != 0 || len(resumesOf(rig.rt, rig.implementer)) != 1 {
		t.Fatalf("reissue did not replace the original worker with one acknowledged later binding: generation=%d, session=%s, bound=%d, retired bind replays=%d",
			c.Generation, c.Session, remote.number, remote.retiredBindReplays)
	}
}

func TestCancelDowngradeLeavesGivenCurrentWorkAlone(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{report.Accepted, report.Applied, "no report"} {
		t.Run(disposition, func(t *testing.T) {
			ctx := t.Context()
			rig, w, client, launch, _ := newFreshSessionReportRig(t, false)
			current := rig.machine.Claim()
			if disposition == "no report" {
				client.receipt = report.Receipt{}
			} else {
				client.receipt.Status = disposition
			}
			before := client.receipt
			remote := &unavailableGivenRetirement{freshSessionReportDispatch: client, launch: launch}
			w.dispatch = remote
			if err := w.prepareReportDowngrade(ctx); !errors.Is(err, errGivenRetirementUnavailable) || remote.calls != 1 {
				t.Fatalf("the given binding's retirement should fail before Dispatch changes it: calls=%d, err=%v", remote.calls, err)
			}
			if err := w.cancelReportDowngrade(ctx); err != nil {
				t.Fatal(err)
			}
			var retired bool
			if err := rig.pool.QueryRow(ctx, `select retired from workflow_report_launches where issue=$1 and run=$2 and launch=$3 and binding_id=$4`,
				launch.Issue, launch.Run, launch.Launch, launch.BindingID).Scan(&retired); err != nil || retired || remote.calls != 1 || remote.retired || !reflect.DeepEqual(client.receipt, before) {
				t.Fatalf("cancel changed given current work: retired=%t, retirement calls=%d, receipt=%+v, err=%v", retired, remote.calls, client.receipt, err)
			}
			if c := rig.machine.Claim(); c.Session != current.Session || c.Generation != current.Generation || outboxRowsOfKind(t, rig.pool, launch.Issue, record.OutboxKindReportRead) != 0 {
				t.Fatalf("cancel displaced or reissued the untouched current worker: %+v", c)
			}
		})
	}
}

var errLostRetirementReply = errors.New("Dispatch committed the exact successor retirement but lost the reply")

type lostSuccessorRetirement struct {
	*interruptedReissueProducer
	lostReplies        int
	successorDeletes   int
	retiredBinding     report.Binding
	retiredBindReplays int
	returnedSuccessor  *report.Receipt
}

func (d *lostSuccessorRetirement) BindReportLaunch(ctx context.Context, issue, run string, launch uint64, binding report.Binding) error {
	if launch != d.retiredSuccessor {
		return d.interruptedReissueProducer.BindReportLaunch(ctx, issue, run, launch, binding)
	}
	if issue != d.launch.Issue || run != d.launch.Run || binding != d.retiredBinding {
		return errors.New("the retired binding only acknowledges an exact replay")
	}
	d.retiredBindReplays++
	return nil
}

func (d *lostSuccessorRetirement) RetireReportLaunchForDowngrade(ctx context.Context, issue, run string, launch uint64, obsolete string) (report.Retirement, error) {
	if issue != d.launch.Issue || run != d.launch.Run || obsolete != "" {
		return report.Retirement{}, fmt.Errorf("retirement did not name exact work: %s %s/%d obsolete=%q", issue, run, launch, obsolete)
	}
	if launch == d.launch.Launch {
		return d.interruptedReissueProducer.RetireReportLaunchForDowngrade(ctx, issue, run, launch, obsolete)
	}
	if launch != d.retiredSuccessor {
		d.retiredBinding = d.binding
		if answer, err := d.interruptedReissueProducer.RetireReportLaunchForDowngrade(ctx, issue, run, launch, obsolete); err != nil || !answer.Retired {
			return answer, err
		}
	}
	d.successorDeletes++
	if d.lostReplies > 0 {
		d.lostReplies--
		return report.Retirement{}, errLostRetirementReply
	}
	return report.Retirement{Retired: true, ReturnChecked: true, ReturnedReceipt: d.returnedSuccessor}, nil
}

var errGivenRetirementUnavailable = errors.New("the request did not reach Dispatch")

type unavailableGivenRetirement struct {
	*freshSessionReportDispatch
	launch record.ReportLaunch
	calls  int
}

func (d *unavailableGivenRetirement) RetireReportLaunchForDowngrade(_ context.Context, issue, run string, launch uint64, obsolete string) (report.Retirement, error) {
	if issue != d.launch.Issue || run != d.launch.Run || launch != d.launch.Launch || obsolete != "" {
		return report.Retirement{}, errors.New("retirement reached a different binding")
	}
	d.calls++
	return report.Retirement{}, errGivenRetirementUnavailable
}
