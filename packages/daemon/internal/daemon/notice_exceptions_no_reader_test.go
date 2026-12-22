package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// noReaderReholdRig is LEGION-1's pod pod-a, recorded as a read that no path can make with its
// architect's notice queued, as the workspace check records it (store.IdleReleaseDecline.NoReader), and a
// runner over it at the rig's clock whose architect claim works on session ses_arch.
type noReaderReholdRig struct {
	pool    *store.Pool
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
		supervisor: sup, project: "legion", now: func() time.Time { return rig.clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return rig.clock }}
	st, err := testpg.OpenStore(ctx, rig.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	reason := "The daemon keeps the pod pod-a of LEGION-1. No path of the pod can read its workspace."
	rig.notice = record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason}
	architect := mustOutboxRow(t, "LEGION-1", rig.notice, rig.clock)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", "LEGION-1", store.IdleReleaseDecline{At: rig.clock, Role: claim.RoleArchitect,
		Reason: pods.DeclineWorkspaceNoReader, PodUID: "pod-a", NoReader: &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
			Evidence:  []string{"architect: the shim refused workspace-work in a response frame"},
			Architect: store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload}}}); err != nil || !told {
		t.Fatalf("record the read of pod-a = %t, %v; want its notice queued", told, err)
	}
	rig.row = rig.observed(t).Architect.OutboxID
	// The store queues the row due at its own moment (now()), which is after the clock was
	// read, so the runner's clock starts there and the row is due at its first run.
	if err := rig.pool.QueryRow(ctx, `select max(next_at) from outbox where issue = 'LEGION-1'`).Scan(&rig.clock); err != nil {
		t.Fatalf("read when the row is due: %v", err)
	}
	rig.clock = rig.clock.UTC()
	return rig
}

// earlierControllerCopy queues the controller's copy of the notice of pod-a as an earlier release
// queued it beside the architect's row: a controller_notice row of kind workspace-no-reader, due at
// the rig's clock, that the record of the read names. It answers the row's id.
func (rig *noReaderReholdRig) earlierControllerCopy(t *testing.T) int64 {
	t.Helper()
	copied := mustOutboxRow(t, "LEGION-1", record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: rig.notice.Reason}, rig.clock)
	var id int64
	if err := rig.pool.QueryRow(context.Background(), `with copied as (
			insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-1', $2, 0, $3, '', '') returning id)
		update workspace_no_reader_observations set controller_outbox_id = (select id from copied)
		where issue = 'LEGION-1' and pod_uid = 'pod-a' returning controller_outbox_id`,
		string(copied.Kind), string(copied.Payload), rig.clock).Scan(&id); err != nil {
		t.Fatalf("queue the controller's copy as an earlier release did: %v", err)
	}
	return id
}

func TestTheNoReaderNoticeEndThatTakesTheFactLockCountsAsFacts(t *testing.T) {
	t.Parallel()
	rig := newNoReaderReholdRig(t, false, nil)
	before := rig.pool.PG().ClassCounts()
	ctx := pg.Track(context.Background(), pg.ClassOutbox)
	if err := rig.runner.noReaderRecordEnded(ctx, "LEGION-1", rig.row, rig.notice, store.NoReaderArchitect, "", "not delivered"); err != nil {
		t.Fatal(err)
	}
	after := rig.pool.PG().ClassCounts()
	facts := after[pg.ClassFacts].Wait.Count - before[pg.ClassFacts].Wait.Count
	outbox := after[pg.ClassOutbox].Wait.Count - before[pg.ClassOutbox].Wait.Count
	if facts != 1 || outbox != 0 {
		t.Fatalf("notice end acquisitions: facts=%d outbox=%d, want 1 and 0", facts, outbox)
	}
	rig.wantOutcome(t, "notice end", "not delivered", time.Time{})
}

// observed is the one record of the read of pod-a, as the routes read it (noReaderObservation).
func (rig *noReaderReholdRig) observed(t *testing.T) store.NoReaderObservation {
	t.Helper()
	return noReaderObservation(t, rig.pool)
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

// stopArchitect has the architect's claim stopped with its finished tree from now on: the close
// suspended it (stoppedWithTree, over a tree that lingers).
func (rig *noReaderReholdRig) stopArchitect(t *testing.T) {
	t.Helper()
	stopped, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, stopped, "LEGION-1", supervise.StateSuspended, "ses_arch")
	rig.runner.supervisor = stopped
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
//   - a_failed_forward_report_of_the_last_copy: the last copy the schedule allows published and
//     wrote delivered, and the report of its failed forward writes over it that the notice ended
//     undelivered, with no copy;
//   - a_receipt_timeout_of_each_copy: each publish is answered 504 receipt_timeout. Each copy it
//     queues leaves the record with no outcome while it waits, and the answer to the last copy,
//     which queues none, writes that the notice ended undelivered, so the record does not stay with
//     no outcome once the last row is gone;
//   - a_receipt_timeout_to_an_architect_stopped_with_its_finished_tree: the answer of the publish
//     comes once the close has suspended the architect. No copy is queued, and the answer writes
//     that the notice ended undelivered.
//
// An exit that queues no copy and writes no outcome, a delivery that stays on the record while a
// copy waits, or a second report that clears a copy's delivery fails its case.
func TestAReholdOfANoticeOfAPodNoPathCanReadRecordsHowItEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stoppedOutcome := "not delivered: its architect stopped with its finished tree"
	spentOutcome := func(reason string) string {
		return fmt.Sprintf("not delivered: the listener could not forward it (%s), and it was sent again the most times a notice is", reason)
	}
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

		rig.clock = rig.clock.Add(noticeReholdDelays[0])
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
		rig.clock = rig.clock.Add(noticeReholdDelays[0])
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

	t.Run("a_failed_forward_report_of_the_last_copy", func(t *testing.T) {
		rig := newNoReaderReholdRig(t, false, &holderPublisher{})
		last := len(noticeReholdDelays)
		enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, "LEGION-1", rig.copyOf(last), rig.clock))
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the architect's row and its last copy: %v", err)
		}
		rig.wantOutcome(t, "after the last copy's publish", store.NoReaderDelivered, rig.clock)
		if err := rig.runner.rehold(ctx, rig.report(t, "evt-failed", last)); err != nil {
			t.Fatalf("rehold: %v", err)
		}
		noCopy(t, rig)
		rig.wantOutcome(t, "after the report of the last copy", spentOutcome("delivery_failed"), time.Time{})
	})

	t.Run("a_receipt_timeout_of_each_copy", func(t *testing.T) {
		rig := newNoReaderReholdRig(t, false, &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_arch")})
		for resends, delay := range noticeReholdDelays {
			if err := rig.runner.RunOnce(ctx); err != nil {
				t.Fatalf("run copy %d: %v", resends, err)
			}
			if copies := queuedNotices(t, rig.pool); len(copies) != 1 {
				t.Fatalf("after copy %d queued %v, want the next copy alone", resends, copies)
			}
			rig.wantOutcome(t, fmt.Sprintf("while copy %d waits", resends+1), "", time.Time{})
			rig.clock = rig.clock.Add(delay)
		}
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the last copy: %v", err)
		}
		noCopy(t, rig)
		rig.wantOutcome(t, "after the answer to the last copy", spentOutcome(notify.ReasonReceiptTimeout), time.Time{})
	})

	t.Run("a_receipt_timeout_to_an_architect_stopped_with_its_finished_tree", func(t *testing.T) {
		rig := newNoReaderReholdRig(t, true, &outboxPublisher{})
		rig.stopArchitect(t)
		row := mustOutboxRow(t, "LEGION-1", rig.notice, rig.clock)
		row.ID = rig.row
		if err := rig.runner.noticeAnswered(ctx, row, rig.notice, treeSnapshot{}, mustClaimToken(t, "LEGION-1", claim.RoleArchitect),
			confirmedAnswer(notify.ReasonReceiptTimeout, "ses_arch")); err != nil {
			t.Fatalf("answer the publish: %v", err)
		}
		noCopy(t, rig)
		rig.wantOutcome(t, "after the answer", stoppedOutcome, time.Time{})
	})
}
