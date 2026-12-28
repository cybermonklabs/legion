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
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type noReaderReholdRig struct {
	pool    *store.Pool
	records record.Store
	runner  *outbox
	clock   time.Time
	notice  record.Notice
	row     int64
}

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
		t.Fatalf("record the read of pod-a = %t, %v; want its architect's notice queued", told, err)
	}
	rig.row = rig.observed(t).Architect.OutboxID
	if err := rig.pool.QueryRow(ctx, `select max(next_at) from outbox where issue = 'LEGION-1'`).Scan(&rig.clock); err != nil {
		t.Fatalf("read when the architect's row is due: %v", err)
	}
	rig.clock = rig.clock.UTC()
	return rig
}

func (rig *noReaderReholdRig) observed(t *testing.T) store.NoReaderObservation {
	t.Helper()
	return noReaderObservation(t, rig.pool)
}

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

func (rig *noReaderReholdRig) wantOutcome(t *testing.T, when, outcome string, delivered time.Time) {
	t.Helper()
	got, at := rig.architectOutcome(t)
	if got != outcome || (at == nil) != delivered.IsZero() || (at != nil && !at.Equal(delivered)) {
		t.Fatalf("%s: architect_outcome = %q, architect_delivered_at = %v; want %q, delivered at %v", when, got, at, outcome, delivered)
	}
}

func (rig *noReaderReholdRig) report(t *testing.T, event string, resends int) []byte {
	t.Helper()
	published := rig.notice
	published.Resends = resends
	return laneReport{event, "delivery_failed", architectTopic(t, "LEGION-1"), "workspace-no-reader on LEGION-1", published,
		record.OutboxKey(rig.row), "ses_arch"}.envelope(t)
}

func (rig *noReaderReholdRig) copyOf(resends int) record.Notice {
	copied := rig.notice
	copied.Resends, copied.ResendOf = resends, rig.row
	return copied
}

func (rig *noReaderReholdRig) copies(t *testing.T) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox
		where kind = 'notice' and (payload->>'resend_of')::bigint = $1`, rig.row).Scan(&n); err != nil {
		t.Fatalf("count the copies of the architect's notice: %v", err)
	}
	return n
}

func (rig *noReaderReholdRig) stopArchitect(t *testing.T) {
	t.Helper()
	stopped, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, stopped, "LEGION-1", supervise.StateQueued, "ses_arch")
	rig.runner.supervisor = stopped
}

func TestAReholdOfANoticeOfAPodNoPathCanReadRecordsHowItEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const retainedOutcome = "retained by Envoy for its architect's next holder"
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
		publisher := &holderPublisher{keeps: true}
		rig := newNoReaderReholdRig(t, true, publisher)
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the architect's row: %v", err)
		}
		rig.wantOutcome(t, "after the publish", store.NoReaderDelivered, rig.clock)
		rig.stopArchitect(t)
		publisher.setAbsent(architectTopic(t, "LEGION-1"))
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 {
			t.Fatalf("first publications = %+v, want the live architect's one notice", delivered)
		}
		first := delivered[0]
		report := laneReport{"evt-failed", "delivery_failed", first.topic,
			"workspace-no-reader on LEGION-1", rig.notice, first.key, "ses_arch"}
		for _, event := range []string{"evt-failed", "evt-again"} {
			report.eventID = event
			if err := rig.runner.rehold(ctx, report.envelope(t)); err != nil {
				t.Fatalf("rehold: %v", err)
			}
		}
		if copies := rig.copies(t); copies != 1 {
			t.Fatalf("copies after duplicate reports = %d, want one", copies)
		}
		rig.wantOutcome(t, "while the copy waits", "", time.Time{})
		rig.clock = rig.clock.Add(noticeReholdDelays[0])
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the copy: %v", err)
		}
		want := rig.notice
		want.Resends = 1
		requireOneKeptNoReaderNotice(t, publisher, first.key, want, 1)
		noCopy(t, rig)
		rig.wantOutcome(t, "after Envoy keeps the copy, before a holder takes it", retainedOutcome, time.Time{})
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
		publisher := &holderPublisher{keeps: true}
		rig := newNoReaderReholdRig(t, true, publisher)
		rig.stopArchitect(t)
		publisher.setAbsent(architectTopic(t, "LEGION-1"))
		row := mustOutboxRow(t, "LEGION-1", rig.notice, rig.clock)
		row.ID = rig.row
		if err := rig.pool.QueryRow(ctx, `select created_at from outbox where id = $1`, rig.row).Scan(&row.CreatedAt); err != nil {
			t.Fatalf("read the created_at of row %d: %v", rig.row, err)
		}
		if err := rig.runner.noticeAnswered(ctx, row, rig.notice, treeSnapshot{}, mustClaimToken(t, "LEGION-1", claim.RoleArchitect),
			rig.notice.PublishKey(row), confirmedAnswer(notify.ReasonReceiptTimeout, "ses_arch")); err != nil {
			t.Fatalf("answer the publish: %v", err)
		}
		if copies := rig.copies(t); copies != 1 {
			t.Fatalf("copies after the receipt timeout = %d, want one", copies)
		}
		rig.wantOutcome(t, "while the copy waits", "", time.Time{})
	})

	t.Run("the_first_send_when_the_architect_already_stopped", func(t *testing.T) {
		publisher := &holderPublisher{keeps: true}
		rig := newNoReaderReholdRig(t, true, publisher)
		rig.stopArchitect(t)
		publisher.setAbsent(architectTopic(t, "LEGION-1"))
		var createdAt time.Time
		if err := rig.pool.QueryRow(ctx, `select created_at from outbox where id = $1`, rig.row).Scan(&createdAt); err != nil {
			t.Fatalf("read the original workspace notice: %v", err)
		}
		if err := rig.runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the original workspace notice: %v", err)
		}
		requireOneKeptNoReaderNotice(t, publisher, record.OutboxPublishKey(rig.row, createdAt), rig.notice, 0)
		noCopy(t, rig)
		rig.wantOutcome(t, "after Envoy keeps the notice, before a holder takes it", retainedOutcome, time.Time{})
	})
}

func requireOneKeptNoReaderNotice(t *testing.T, publisher *holderPublisher, key string, want record.Notice, wantLive int) {
	t.Helper()
	_, delivered := publisher.snapshot()
	kept := publisher.keptCopies()
	if len(delivered) != wantLive || len(kept) != 1 {
		t.Fatalf("live publications = %+v, retained = %+v; want %d live and one retained", delivered, kept, wantLive)
	}
	requireRetainedNoticePayload(t, kept[0], architectTopic(t, "LEGION-1"), key, want)
}
