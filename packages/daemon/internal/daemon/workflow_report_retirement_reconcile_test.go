package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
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
	}{
		{"retirement reply lost", 1, false},
		{"first cancel also loses the reply", 2, false},
		{"the original worker is manually held", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkCancelDowngradeReconcilesLostRetirement(t, tc.lostReplies, tc.hold, false)
		})
	}
}

func TestCancelDowngradeProtectsAResumedSuccessor(t *testing.T) {
	t.Parallel()
	checkCancelDowngradeReconcilesLostRetirement(t, 1, true, true)
}

func checkCancelDowngradeReconcilesLostRetirement(t *testing.T, lostReplies int, hold, resumeDuringCancel bool) {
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
	if err := w.prepareReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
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
	if err := w.cancelReportDowngrade(ctx); err != nil || remote.retiredSuccessor != 0 || remote.successorDeletes != 0 {
		t.Fatalf("cancel with admission already open touched the prospective binding: err=%v, retired=%d, writes=%d",
			err, remote.retiredSuccessor, remote.successorDeletes)
	}
	if err := w.prepareReportDowngrade(ctx); !errors.Is(err, errLostRetirementReply) || remote.retiredSuccessor != number {
		t.Fatalf("the second prepare did not lose the reply after retirement: err=%v, retired=%d", err, remote.retiredSuccessor)
	}
	if hold {
		path := "/legion/v1/operator/claims/" + string(rig.implementer) + "/suspend"
		if answer := rig.operator(http.MethodPost, path, struct{}{}); answer.Code != http.StatusOK {
			t.Fatalf("suspending the original worker answered %d: %s", answer.Code, answer.Body)
		}
		if c := rig.machine.Claim(); !c.HoldsSuspendedSession() || c.Generation != original.Launch || c.Session != original.Session {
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
		waiting := make(chan string, 1)
		w.issueLocks.Waiting = func(issue string) {
			select {
			case waiting <- issue:
			default:
			}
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
		path := "/legion/v1/operator/claims/" + string(rig.implementer) + "/resume"
		if answer := rig.operator(http.MethodPost, path, struct{}{}); answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
			t.Fatalf("resuming the original held worker answered %d: %s", answer.Code, answer.Body)
		}
		testwait.Returns(t, "the manual resume to write the successor's generation", rig.machine.Wait)
		if c := rig.machine.Claim(); c.Generation != number || c.Session != original.Session {
			t.Fatalf("the manually resumed worker did not take the candidate generation: %+v", c)
		}
		unlock()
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
	if err := w.cancelReportDowngrade(ctx); err != nil {
		t.Fatal(err)
	}
	if closed, verified := readBack(); closed || !verified || remote.successorDeletes != lostReplies+1 {
		t.Errorf("cancel reopened without reconciling the exact successor: closed=%t verified=%t retirement calls=%d", closed, verified, remote.successorDeletes)
	}
	workReissueRows(t, rig)
	if hold {
		if c := rig.machine.Claim(); !c.HoldsSuspendedSession() || c.Generation != original.Launch ||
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

func (d *lostSuccessorRetirement) RetireReportLaunchForDowngrade(ctx context.Context, issue, run string, launch uint64, obsolete string) (*report.Receipt, error) {
	if issue != d.launch.Issue || run != d.launch.Run || obsolete != "" {
		return nil, fmt.Errorf("retirement did not name exact work: %s %s/%d obsolete=%q", issue, run, launch, obsolete)
	}
	if launch == d.launch.Launch {
		return d.interruptedReissueProducer.RetireReportLaunchForDowngrade(ctx, issue, run, launch, obsolete)
	}
	if launch != d.retiredSuccessor {
		d.retiredBinding = d.binding
		if receipt, err := d.interruptedReissueProducer.RetireReportLaunchForDowngrade(ctx, issue, run, launch, obsolete); err != nil || receipt != nil {
			return receipt, err
		}
	}
	d.successorDeletes++
	if d.lostReplies > 0 {
		d.lostReplies--
		return nil, errLostRetirementReply
	}
	return nil, nil
}

var errGivenRetirementUnavailable = errors.New("the request did not reach Dispatch")

type unavailableGivenRetirement struct {
	*freshSessionReportDispatch
	launch record.ReportLaunch
	calls  int
}

func (d *unavailableGivenRetirement) RetireReportLaunchForDowngrade(_ context.Context, issue, run string, launch uint64, obsolete string) (*report.Receipt, error) {
	if issue != d.launch.Issue || run != d.launch.Run || launch != d.launch.Launch || obsolete != "" {
		return nil, errors.New("retirement reached a different binding")
	}
	d.calls++
	return nil, errGivenRetirementUnavailable
}
