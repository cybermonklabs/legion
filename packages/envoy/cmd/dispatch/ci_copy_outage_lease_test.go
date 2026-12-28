//go:build multiprocess

package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheServerRetriesOnlyTheLostAnswerAfterTheReceiptClaimLeaseLapses(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: this test runs envoy-dispatch on a database of its own there", storetest.DatabaseURLEnv)
	}
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	r := newOutageRig(t)
	r.env["DISPATCH_SIGNING_KEY"] = multiprocessSigningKey
	r.auditLossFinish()
	control := r.object("C", contracts.GithubCheckRun, 81001, "", "success")
	cut := r.object("lost answer", contracts.GithubCheckRun, 81006, "", "success")
	other := r.object("answered", contracts.GithubCheckRun, 81007, "", "failure")
	retained := r.object("R", contracts.GithubCheckRun, 81004, "", "success")
	first := r.boot()
	r.send(control, true)
	r.awaitCopiesApplied("the control's delivery")
	r.awaitRow(control, false)
	gap := r.outage(first, []outageObject{cut, other}, &retained, func() {
		r.send(cut, true)
		r.send(other, true)
	})
	cutReceipt := gap.lost[0]
	if cutReceipt.ObjectID != uint64(cut.id) {
		t.Fatalf("the first lost receipt is for object %d, want %d", cutReceipt.ObjectID, cut.id)
	}

	// The longer repair deadline leaves room to boot a peer while this read is held open.
	r.down = false
	r.env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "20s"
	r.env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	entered := make(chan context.Context, 1)
	resume := r.github.armRead(cut.name(), func(ctx context.Context) error {
		entered <- ctx
		return nil
	}, true)
	claimant := r.launch("the boot that takes the first claim")
	read := testwait.Receive(t, "the first repair's read of the lost-answer object", entered)
	r.requireLossReady(gap.first, gap.last)
	// Move only observed_at across the 72-hour coverage window. The broker and receipt
	// coverage still run on their own clocks, so a quiet scan can actually attempt to finish.
	r.changeLeaseFixture(`update ci_loss_recovery set observed_at = observed_at - interval '73 hours'
		where stream_epoch=$1 and first_seq=$2 and last_seq=$3`, cutReceipt.RawEpoch, int64(gap.first), int64(gap.last))

	r.env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "2s"
	peer := r.launchWithGitHub("the overlapping repair boot", r.github.openBoot())
	// A disconnected advisory-lock session can let the peer take over while the former
	// holder is still in GitHub. Disconnect only that session in this test's database.
	var released bool
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select pg_terminate_backend(pid)
		from pg_locks where locktype='advisory' and granted and objsubid=2
			and database=(select oid from pg_database where datname=current_database())
			and classid=$1::oid and objid=hashtext($2)::oid`, duty.LeaseNamespace, outageReconcileLease).Scan(&released); err != nil || !released {
		t.Fatalf("disconnect the first repair's advisory-lock session: released %t, error %v", released, err)
	}
	r.awaitReads([]outageObject{cut, other})
	r.awaitRow(other, true)
	line := r.awaitLeaseScan(peer, gap, 0, "scanned=1 ", "finished=false")
	if read.Err() != nil || r.github.readBoot(cut.name()) != 2 || r.github.readBoot(other.name()) != 3 {
		t.Fatalf("the peer must finish its scan while the first read is live (error %v):\n%s", read.Err(), r.github.summary())
	}
	r.phase("boot 3 scanned the same range while boot 2 was still reading: " + line)
	resume()
	line = testwait.Until(t, "the first repair to log the dropped answer", func() (string, bool) {
		line := outageLeaseLog(claimant, "receipt remains unread", cut.id)
		return line, line != ""
	})
	if !strings.Contains(line, "unexpected EOF") {
		t.Fatalf("the first repair did not report the truncated response: %s", line)
	}
	r.phase("boot 2 lost the answer: " + strings.TrimSpace(line))
	claimant.Terminate(t)
	claimant.WaitExit(t, "SIGTERM")

	// Age the stored timestamp as the lease integration tests do. Keep the process's
	// real 30-minute lease, claim boundary, and earliest possible answer timestamp.
	age := func(minutes int) {
		r.changeLeaseFixture(`update ci_receipt_debts set claimed_at=clock_timestamp()-$5::integer*interval '1 minute'
			where raw_stream=$1 and stream_epoch=$2 and raw_seq=$3 and delivery_guid=$4
				and raw_seq>answered_through and lease_through=claimed_through and claimed_at<'infinity'`,
			cievidence.CopiesStream, cutReceipt.RawEpoch, int64(cutReceipt.RawSequence), cutReceipt.DeliveryGUID, minutes)
	}
	age(29)
	before := len(r.leaseScans(peer, gap))
	r.awaitLeaseScan(peer, gap, before, "scanned=0 ", "finished=false")
	// The first scan may belong to a pass that checked expiry before the update.
	// This process runs its passes serially, so the next pass checks the aged row.
	r.awaitLeaseScan(peer, gap, len(r.leaseScans(peer, gap)), "scanned=0 ", "finished=false")
	r.requireLossReady(gap.first, gap.last)
	r.requireReceiptLease(cutReceipt, false)
	r.requireReceiptLease(gap.lost[1], true)
	r.requireReads([]outageObject{cut, other}, []outageObject{control, retained})
	r.phase("after two empty scans at 29 minutes, the range is ready, the first lease is live, and each missed object has one GitHub read")

	before = len(r.leaseScans(peer, gap))
	age(31)
	reads := testwait.Until(t, "the lapsed claim's second read or three scans of its range", func() (map[string]int, bool) {
		reads := r.github.repairReads()
		return reads, reads[cut.name()] >= 2 || len(r.leaseScans(peer, gap)) >= before+3
	})
	want := map[string]int{cut.name(): 2, other.name(): 1}
	if !maps.Equal(reads, want) {
		t.Fatalf("after the claim lapses the GitHub request log has %v, want %v; peer scans: %v", reads, want, r.leaseScans(peer, gap))
	}
	line = r.awaitLeaseScan(peer, gap, before, "finished=true")
	r.awaitRow(cut, true)
	r.requireSettled(gap.lost, outageObject{})
	r.requireReceiptLease(cutReceipt, true)
	var phase string
	var finishes, unpaid, live int
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select phase,
			(select count(*) from outage_test.loss_finishes where range_id=l.id),
			(select coalesce(sum(unpaid),0) from outage_test.loss_finishes),
			(select coalesce(sum(live),0) from outage_test.loss_finishes)
		from ci_loss_recovery l where l.stream_epoch=$1 and l.first_seq=$2 and l.last_seq=$3`, cutReceipt.RawEpoch, int64(gap.first), int64(gap.last)).
		Scan(&phase, &finishes, &unpaid, &live); err != nil || phase != "finished" || finishes != 1 || unpaid != 0 || live != 0 {
		t.Fatalf("the range is %q, with %d finish transitions, %d unpaid receipts and %d live leases at those transitions (%v); want finished once after both answers and lease ends", phase, finishes, unpaid, live, err)
	}
	if released := outageLeaseLog(peer, "released a lapsed claim", cut.id); released == "" {
		t.Fatal("the overlapping repair boot never logged release of the lapsed claim")
	} else {
		r.phase(strings.TrimSpace(released))
	}
	r.phase("after the second read, both receipt leases ended and the range finished: " + line)
	peer.Terminate(t)
	peer.WaitExit(t, "SIGTERM")
	r.stopped()
	r.github.close()
	if got := r.github.repairReads(); !maps.Equal(got, want) {
		t.Errorf("after Dispatch stops, the GitHub request log has %v, want %v", got, want)
	}
	if reads := r.github.otherReads(); len(reads) != 0 {
		t.Errorf("CI reads outside receipt repair: %v", reads)
	}
	t.Logf("the fake GitHub's requests by boot, User-Agent and target:\n%s", r.github.summary())
}

func outageLeaseLog(process *dispatchProcess, message string, object int64) string {
	lines := process.Output.Lines(`msg="dispatch ci loss recovery: ` + message + `"`)
	key := fmt.Sprintf("object_id=%d ", object)
	for line := range strings.Lines(lines) {
		if strings.Contains(line, key) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func (r *outageRig) changeLeaseFixture(query string, args ...any) {
	r.t.Helper()
	changed, err := r.database.Pool.Exec(testwait.Context(r.t), query, args...)
	if err != nil || changed.RowsAffected() != 1 {
		r.t.Fatalf("advance the lease scenario's database clock on one row: %s (%v)", changed, err)
	}
}

func (r *outageRig) requireReceiptLease(receipt contracts.GitHubCIReceipt, answered bool) {
	r.t.Helper()
	var settled, live, ended bool
	if err := r.database.Pool.QueryRow(testwait.Context(r.t), `select answered_through>=raw_seq,
		coalesce(lease_through=claimed_through and claimed_through>=raw_seq and claimed_at<'infinity'
			and claimed_at>clock_timestamp()-interval '30 minutes',false), coalesce(claimed_at='infinity',false)
		from ci_receipt_debts where raw_stream=$1 and stream_epoch=$2 and raw_seq=$3 and delivery_guid=$4`,
		cievidence.CopiesStream, receipt.RawEpoch, int64(receipt.RawSequence), receipt.DeliveryGUID).
		Scan(&settled, &live, &ended); err != nil || settled != answered || live == answered || ended != answered {
		r.t.Fatalf("receipt %s is answered=%t live=%t ended=%t (%v), want answered=%t live=%t ended=%t",
			receipt.DeliveryGUID, settled, live, ended, err, answered, !answered, answered)
	}
}

func (r *outageRig) auditLossFinish() {
	r.t.Helper()
	for _, statement := range []string{
		`create table outage_test.loss_finishes (range_id bigint, unpaid bigint, live bigint)`,
		`create function outage_test.loss_finished() returns trigger language plpgsql as $$
		begin
			insert into outage_test.loss_finishes (range_id, unpaid, live)
			select new.id, count(*) filter (where raw_seq>answered_through),
				count(*) filter (where claimed_through>=raw_seq and lease_through=claimed_through
					and claimed_at<'infinity' and claimed_at>clock_timestamp()-interval '30 minutes')
			from ci_receipt_debts where raw_stream='ENVOY_CI_COPIES' and stream_epoch=new.stream_epoch
				and raw_seq between new.first_seq and new.last_seq;
			return new;
		end $$`,
		`create trigger outage_loss_finished after update of phase on ci_loss_recovery
			for each row when (new.phase='finished' and old.phase<>'finished') execute function outage_test.loss_finished()`,
	} {
		if _, err := r.database.Pool.Exec(testwait.Context(r.t), statement); err != nil {
			r.t.Fatalf("record each transition to a finished loss range: %v", err)
		}
	}
}

func (r *outageRig) leaseScans(process *dispatchProcess, gap outageGap) []string {
	key := fmt.Sprintf("first_seq=%d last_seq=%d ", gap.first, gap.last)
	var scans []string
	for _, line := range r.scans(process) {
		if strings.Contains(line, key) {
			scans = append(scans, strings.TrimSpace(line))
		}
	}
	return scans
}

func (r *outageRig) awaitLeaseScan(process *dispatchProcess, gap outageGap, before int, want ...string) string {
	r.t.Helper()
	return testwait.Until(r.t, fmt.Sprintf("a scan of range %d to %d containing %v", gap.first, gap.last, want), func() (string, bool) {
		scans := r.leaseScans(process, gap)
		for _, scan := range scans[before:] {
			matches := true
			for _, field := range want {
				matches = matches && strings.Contains(scan, field)
			}
			if matches {
				return scan, true
			}
		}
		return strings.Join(scans, "\n"), false
	})
}
