package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// noReaderReholdRig is LEGION-1's pod pod-a, recorded as a read that no path can make with its two
// notices queued, as the workspace check records it (store.IdleReleaseDecline.NoReader), and a
// runner over it at the rig's clock whose architect claim works on session ses_arch.
type noReaderReholdRig struct {
	pool    *store.Pool
	st      *store.Store
	records record.Store
	runner  *outbox
	clock   time.Time
	// notice is the architect's notice as the store queued it, and row its outbox row, the one the
	// record names.
	notice record.Notice
	row    int64
}

// newNoReaderReholdRig is the rig over publisher, in a tree that lingers where lingers says so.
func newNoReaderReholdRig(t *testing.T, lingers bool, publisher outboxNotices) *noReaderReholdRig {
	t.Helper()
	ctx := context.Background()
	rig := &noReaderReholdRig{pool: isolatedOutboxPool(t), records: record.NewStore(), clock: time.Now().UTC().Truncate(time.Microsecond)}
	noticeTree(t, rig.pool, rig.records, lingers)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_arch")
	rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return rig.clock }}
	st, err := store.Open(ctx, rig.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	rig.st = st
	reason := "The daemon keeps the pod pod-a of LEGION-1. No path of the pod can read its workspace."
	rig.notice = record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason}
	architect := mustOutboxRow(t, "LEGION-1", rig.notice, rig.clock)
	controller := mustOutboxRow(t, "LEGION-1", record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}, rig.clock)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", "LEGION-1", store.IdleReleaseDecline{At: rig.clock, Role: claim.RoleArchitect,
		Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a", NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
			Evidence:   []string{"architect: the shim refused workspace-work in a response frame"},
			Architect:  store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload},
			Controller: store.IdleReleaseRow{Kind: string(controller.Kind), Payload: controller.Payload}}}); err != nil || !told {
		t.Fatalf("record the read of pod-a = %t, %v; want its two notices queued", told, err)
	}
	rig.row = rig.observed(t).Architect.OutboxID
	// The store queues the two rows due at its own moment (now()), which is after the clock was
	// read, so the runner's clock starts there and the rows are due at its first run.
	if err := rig.pool.QueryRow(ctx, `select max(next_at) from outbox where issue = 'LEGION-1'`).Scan(&rig.clock); err != nil {
		t.Fatalf("read when the two rows are due: %v", err)
	}
	rig.clock = rig.clock.UTC()
	return rig
}

// observed is the one record of the read of pod-a, as the routes read it.
func (rig *noReaderReholdRig) observed(t *testing.T) store.NoReaderObservation {
	t.Helper()
	read, err := rig.st.WorkspaceReleaseRecords(context.Background(), "legion", "LEGION-1")
	if err != nil || len(read.Observations) != 1 {
		t.Fatalf("the records of LEGION-1 = %+v, %v; want the one observation of pod-a", read, err)
	}
	return read.Observations[0]
}

// architectOutcome is the architect's end of the record as workspace_no_reader_observations holds
// it: architect_outcome, "" where it is NULL, and architect_delivered_at, nil where it is NULL.
func (rig *noReaderReholdRig) architectOutcome(t *testing.T) (string, *time.Time) {
	t.Helper()
	var outcome *string
	var delivered *time.Time
	if err := rig.pool.QueryRow(context.Background(), `select architect_outcome, architect_delivered_at
		from workspace_no_reader_observations where architect_outbox_id = $1`, rig.row).Scan(&outcome, &delivered); err != nil {
		t.Fatalf("read the architect's end of the record: %v", err)
	}
	if outcome == nil {
		return "", delivered
	}
	return *outcome, delivered
}

// wantOutcome fails the test unless the architect's end of the record is outcome, delivered at
// delivered, or with no moment where delivered is zero.
func (rig *noReaderReholdRig) wantOutcome(t *testing.T, when, outcome string, delivered time.Time) {
	t.Helper()
	got, at := rig.architectOutcome(t)
	if got != outcome || (at == nil) != delivered.IsZero() || (at != nil && !at.Equal(delivered)) {
		t.Fatalf("%s: architect_outcome = %q, architect_delivered_at = %v; want %q, delivered at %v", when, got, at, outcome, delivered)
	}
}

// report is an earlier listener's report that the forward of the architect's notice, as its copy
// resends went out under the key of the row the record names, did not reach ses_arch (rehold).
func (rig *noReaderReholdRig) report(t *testing.T, event string, resends int) []byte {
	t.Helper()
	published := rig.notice
	published.Resends = resends
	return laneReport{event, "delivery_failed", architectTopic(t, "LEGION-1"), "workspace-no-reader on LEGION-1", published,
		record.OutboxKey(rig.row), "ses_arch"}.envelope(t)
}

// copyOf is a copy of the architect's notice, counted as resends copies of the row the record
// names, as reholdNotice queues it.
func (rig *noReaderReholdRig) copyOf(resends int) record.Notice {
	copied := rig.notice
	copied.Resends, copied.ResendOf = resends, rig.row
	return copied
}

// copies is how many copies of the architect's notice are queued: notice rows that copy the row
// the record names (record.Notice.ResendOf).
func (rig *noReaderReholdRig) copies(t *testing.T) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox
		where kind = 'notice' and (payload->>'resend_of')::bigint = $1`, rig.row).Scan(&n); err != nil {
		t.Fatalf("count the copies of the architect's notice: %v", err)
	}
	return n
}

// stopArchitect retires the actual architect claim, as its tree's close does.
func (rig *noReaderReholdRig) stopArchitect(t *testing.T) {
	t.Helper()
	token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
	machine, ok := rig.runner.supervisor.supervisedMachine(token)
	if !ok {
		t.Fatal("the architect claim is not supervised")
	}
	if err := machine.Handle(context.Background(), supervise.RequestTreeClose{Claim: token}); err != nil {
		t.Fatalf("close the architect's tree: %v", err)
	}
	machine.Wait()
	if state := machine.Claim().State; state != supervise.StateRetired {
		t.Fatalf("the closed tree's architect is %s, want retired", state)
	}
}

// The architect's notice of a pod no path can read keeps the store's record of that read true
// through every re-hold (reholdNotice), since the outbox deletes the rows and the record is the
// one word of how the notice ended that stays:
//
//   - a_failed_forward_report_after_the_delivery_queues_a_copy: the publish was answered and wrote
//     delivered, then an earlier listener reports that the forward failed. The copy it queues waits,
//     and the record says no delivery while it waits; the copy publishes and writes delivered at
//     its own moment. A second report of the same publish queues nothing and leaves that delivery;
//   - a_failed_forward_report_to_an_architect_stopped_with_its_finished_tree: the publish wrote
//     delivered, and the close suspended the architect before the report came. No copy is queued,
//     and the report writes over the delivery that the notice ended undelivered;
//   - a_late_report_of_a_publish_whose_copy_was_delivered: a report queued a copy, the copy wrote
//     delivered, and the close then suspended the architect. A second report of the first publish
//     arrives late: it is the same publish, so it writes nothing over the copy's delivery;
//   - a_failed_forward_report_after_many_copies: copies continue past the old limit while the
//     architect's claim stands. Retirement with its finished tree, not a count, makes a later
//     failed-forward report end the notice undelivered;
//   - receipt_timeouts_keep_the_original_until_retirement: repeated 504 receipt_timeout answers
//     retain the original row without a copy or an outcome, until retirement ends it undelivered;
//   - a_receipt_timeout_to_an_architect_stopped_with_its_finished_tree: retirement with a
//     finished tree ends the retained notice undelivered.
//
// An exit that queues no copy and writes no outcome, a delivery that stays on the record while a
// copy waits, or a second report that clears a copy's delivery fails its case.
func TestAReholdOfANoticeOfAPodNoPathCanReadRecordsHowItEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stoppedOutcome := "not delivered: its architect stopped with its finished tree"
	noCopy := func(t *testing.T, rig *noReaderReholdRig) {
		t.Helper()
		if copies := rig.copies(t); copies != 0 {
			t.Fatalf("%d copies of the architect's notice queued, want none", copies)
		}
	}

	t.Run("a_failed_forward_report_after_the_delivery_queues_a_copy", func(t *testing.T) {
		rig := newNoReaderReholdRig(t, false, &holderPublisher{})
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the architect's row: %v", err)
		}
		rig.wantOutcome(t, "after the publish", store.NoReaderDelivered, rig.clock)

		if err := rig.runner.rehold(ctx, rig.report(t, "evt-failed", 0)); err != nil {
			t.Fatalf("rehold: %v", err)
		}
		rig.wantOutcome(t, "while the copy waits", "", time.Time{})
		if waiting := rig.observed(t).Architect; !waiting.Queued {
			t.Fatalf("the architect's record while the copy waits = %+v, want it queued", waiting)
		}

		rig.clock = rig.clock.Add(record.RoleWaitBackoff(0))
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the copy: %v", err)
		}
		rig.wantOutcome(t, "after the copy's publish", store.NoReaderDelivered, rig.clock)
		if done := rig.observed(t).Architect; done.Queued {
			t.Fatalf("the architect's record after the copy's publish = %+v, want no row queued", done)
		}

		if err := rig.runner.rehold(ctx, rig.report(t, "evt-again", 0)); err != nil {
			t.Fatalf("rehold the same publish again: %v", err)
		}
		noCopy(t, rig)
		rig.wantOutcome(t, "after a second report of the first publish", store.NoReaderDelivered, rig.clock)
	})

	t.Run("a_failed_forward_report_to_an_architect_stopped_with_its_finished_tree", func(t *testing.T) {
		rig := newNoReaderReholdRig(t, true, &holderPublisher{})
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the architect's row: %v", err)
		}
		rig.wantOutcome(t, "after the publish", store.NoReaderDelivered, rig.clock)
		rig.stopArchitect(t)
		if err := rig.runner.rehold(ctx, rig.report(t, "evt-failed", 0)); err != nil {
			t.Fatalf("rehold: %v", err)
		}
		noCopy(t, rig)
		rig.wantOutcome(t, "after the report", stoppedOutcome, time.Time{})
	})

	t.Run("a_late_report_of_a_publish_whose_copy_was_delivered", func(t *testing.T) {
		rig := newNoReaderReholdRig(t, true, &holderPublisher{})
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the architect's row: %v", err)
		}
		if err := rig.runner.rehold(ctx, rig.report(t, "evt-failed", 0)); err != nil {
			t.Fatalf("rehold: %v", err)
		}
		rig.clock = rig.clock.Add(record.RoleWaitBackoff(0))
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the copy: %v", err)
		}
		rig.wantOutcome(t, "after the copy's publish", store.NoReaderDelivered, rig.clock)
		rig.stopArchitect(t)
		if err := rig.runner.rehold(ctx, rig.report(t, "evt-late", 0)); err != nil {
			t.Fatalf("rehold the first publish again: %v", err)
		}
		rig.wantOutcome(t, "after a late report of the first publish", store.NoReaderDelivered, rig.clock)
	})

	t.Run("a_failed_forward_report_after_many_copies", func(t *testing.T) {
		rig := newNoReaderReholdRig(t, true, &holderPublisher{})
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the original notice: %v", err)
		}
		const copies = 12
		for resends := range copies {
			if err := rig.runner.rehold(ctx, rig.report(t, fmt.Sprintf("evt-copy-%d", resends), resends)); err != nil {
				t.Fatalf("rehold publish %d: %v", resends, err)
			}
			rig.wantOutcome(t, "while the next copy waits", "", time.Time{})
			held := oneCopyOfNotice(t, rig.pool, rig.row)
			if held.resends != resends+1 {
				t.Fatalf("queued copy %d, want %d", held.resends, resends+1)
			}
			rig.clock = held.due
			if err := rig.runner.RunOnce(ctx); err != nil {
				t.Fatalf("run copy %d: %v", resends+1, err)
			}
			rig.wantOutcome(t, "after the copy's publish", store.NoReaderDelivered, rig.clock)
		}
		rig.stopArchitect(t)
		if err := rig.runner.rehold(ctx, rig.report(t, "evt-after-retirement", copies)); err != nil {
			t.Fatalf("rehold after retirement: %v", err)
		}
		noCopy(t, rig)
		rig.wantOutcome(t, "after retirement and the failed-forward report", stoppedOutcome, time.Time{})
	})

	t.Run("receipt_timeouts_keep_the_original_until_retirement", func(t *testing.T) {
		rig := newNoReaderReholdRig(t, false, &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_arch")})
		for attempt := range 12 {
			if err := rig.runner.RunOnce(ctx); err != nil {
				t.Fatalf("run attempt %d: %v", attempt, err)
			}
			if rows := queuedNotices(t, rig.pool); len(rows) != 1 {
				t.Fatalf("after attempt %d queued %v, want the original alone", attempt, rows)
			}
			noCopy(t, rig)
			rig.wantOutcome(t, "while the original waits", "", time.Time{})
			rig.clock, _, _, _ = rowWait(t, rig.pool, rig.row)
		}
		rig.stopArchitect(t)
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the retained notice after retirement: %v", err)
		}
		noCopy(t, rig)
		ended := "not delivered: its architect " + string(mustClaimToken(t, "LEGION-1", claim.RoleArchitect)) +
			" will not hold its role again: its claim has failed, retired, or is not supervised"
		rig.wantOutcome(t, "after retirement", ended, time.Time{})
		if got := rig.observed(t).Architect; got.Queued {
			t.Fatalf("the retired architect's notice is still queued: %+v", got)
		}
	})

	t.Run("a_receipt_timeout_to_an_architect_stopped_with_its_finished_tree", func(t *testing.T) {
		rig := newNoReaderReholdRig(t, true, &outboxPublisher{})
		row := mustOutboxRow(t, "LEGION-1", rig.notice, rig.clock)
		row.ID = rig.row
		row.LeaseToken = leaseOutboxRow(t, rig.pool, rig.row)
		_, tree, _, err := rig.runner.readNoticeTree(ctx, row, rig.notice)
		if err != nil {
			t.Fatalf("read the tree the publish was routed against: %v", err)
		}
		rig.stopArchitect(t)
		token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
		if err := rig.runner.noticeAnswered(ctx, row, rig.notice, tree, token, supervise.ClaimView{},
			confirmedAnswer(notify.ReasonReceiptTimeout, "ses_arch")); err != nil {
			t.Fatalf("answer the publish after its architect retired: %v", err)
		}
		rig.runner.settle(ctx, row, nil)
		noCopy(t, rig)
		ended := "not delivered: its architect " + string(token) +
			" will not hold its role again: its tree lingers or has closed"
		rig.wantOutcome(t, "after the answer", ended, time.Time{})
		if got := rig.observed(t).Architect; got.Queued {
			t.Fatalf("the notice to the closed tree's architect is still queued: %+v", got)
		}
	})
}
