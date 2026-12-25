package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func workerLane(t *testing.T, pool *store.Pool) []workerevent.Event {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where kind = 'worker_event' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []workerevent.Event
	for rows.Next() {
		var message record.WorkerEvent
		if err := rows.Scan(&message); err != nil {
			t.Fatal(err)
		}
		events = append(events, message.Events...)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func eventsOfKind(events []workerevent.Event, kind string) []workerevent.Event {
	var of []workerevent.Event
	for _, event := range events {
		if event.Kind == kind {
			of = append(of, event)
		}
	}
	return of
}

func refuseWorkerNotices(t *testing.T, pool *store.Pool, times int) (heal func()) {
	t.Helper()
	limit := times
	if limit == 0 {
		limit = 1 << 30
	}
	ctx := context.Background()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		create sequence refused_worker_notices;
		create function refuse_worker_notice() returns trigger language plpgsql as $$
		begin
			if nextval('refused_worker_notices') <= %d then
				raise exception 'injected failure: the database refuses the worker lane''s notice row';
			end if;
			return new;
		end $$;
		create trigger refuse_worker_notice before insert on outbox for each row
			when (new.kind = 'worker_event' and new.payload @> '{"events":[{"kind":"notice"}]}')
			execute function refuse_worker_notice();`, limit)); err != nil {
		t.Fatalf("install the refusal of the worker lane's notice rows: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `drop trigger refuse_worker_notice on outbox`); err != nil {
			t.Fatalf("drop the refusal of the worker lane's notice rows: %v", err)
		}
	}
}

func ownerStepCase(t *testing.T) (*endCase, *wireListener, *outbox) {
	t.Helper()
	c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
	listener := &wireListener{}
	runner := ownerRunner(c.pool, c.records, wireNoticePublisher(t, listener), c.sup, c.clock.Now)
	runner.queueWorkerEvent = (&workflowRuntime{records: c.records, dispatchProject: "LEGION", stateRun: stateTestRun}).queueWorkerEvent
	runner.runs = func(lane record.OutboxLane) bool { return lane != record.LaneWorker }
	return c, listener, runner
}

func sentReason(t *testing.T, sent wireEnvelope) string {
	t.Helper()
	var notice record.Notice
	if err := json.Unmarshal([]byte(sent.payload), &notice); err != nil || notice.Reason == "" {
		t.Fatalf("the owner-step sent %s holds no task: %v", sent.payload, err)
	}
	return notice.Reason
}

func acceptedOwnerStep(t *testing.T, c *endCase, listener *wireListener) (wireEnvelope, int64) {
	t.Helper()
	sent := listener.envelopes()
	if len(sent) != 1 {
		t.Fatalf("the listener was sent %d publishes of the owner-step, want one", len(sent))
	}
	if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 1 {
		t.Fatalf("%d owner-step rows after listener acceptance, want one pending a take receipt", rows)
	}
	id, ok := record.NoticeRowOfKey(sent[0].key)
	if !ok {
		t.Fatalf("the owner-step was published without an outbox key: %q", sent[0].key)
	}
	if want := rowKey(t, c.pool, id); sent[0].key != want {
		t.Fatalf("the owner-step was published under %q, want its dated key %q", sent[0].key, want)
	}
	if ended := noticeEndedOf(t, c.pool, c.key, 1); !ended.IsZero() {
		t.Fatalf("listener acceptance ended the owner-step at %s, want no end before the take receipt", ended)
	}
	return sent[0], id
}

func takeOwnerStep(t *testing.T, c *endCase, runner *outbox, sent wireEnvelope) {
	t.Helper()
	reportNoticeTakenBy(t, runner, outboxPublish{topic: sent.topic, key: sent.key},
		runner.supervisedClaim(c.architect).Claim, c.clock.Now())
}

func unrecordedOwnerStepLease(t *testing.T, c *endCase, id int64) time.Time {
	t.Helper()
	if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 1 {
		t.Fatalf("%d owner-step rows while the database refuses the notice, want the row kept", rows)
	}
	if notices := eventsOfKind(workerLane(t, c.pool), workerevent.Notice); len(notices) != 0 {
		t.Fatalf("worker lane holds %+v while the database refuses notices", notices)
	}
	if ended := noticeEndedOf(t, c.pool, c.key, 1); !ended.IsZero() {
		t.Fatalf("the owner-step ended at %s while its audit event was unwritten", ended)
	}
	lease := rowStateOf(t, c.pool, id)
	if lease.leaseToken == "" || lease.leaseUntil == nil || !lease.leaseUntil.After(c.clock.Now()) {
		t.Fatalf("owner-step row %d has lease %q until %v, want a live lease after the audit write failed", id, lease.leaseToken, lease.leaseUntil)
	}
	return *lease.leaseUntil
}

func TestANoticeWhoseRecordFailsIsRecordedOnceAndItsMessageSentOnce(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		name  string
		times int
	}{{"refused once", 1}, {"refused until the database recovers", 0}} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			c, listener, runner := ownerStepCase(t)
			heal := refuseWorkerNotices(t, c.pool, refusal.times)
			enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1), c.at.Add(-time.Minute)))
			runNoticeRuntime(t, runner)
			first, id := acceptedOwnerStep(t, c, listener)
			want := workerevent.Event{Kind: workerevent.Notice, Issue: c.key, Role: string(claim.RoleArchitect), Notice: string(record.OwnerStepNotice),
				Reason: "owner decision required", TextSHA256: workerevent.TextDigest(first.payload)}
			if refusal.times == 0 {
				lease := unrecordedOwnerStepLease(t, c, id)
				takeOwnerStep(t, c, runner, first)
				c.clock.advance(lease.Sub(c.clock.Now()) + time.Second)
				runNoticeRuntime(t, runner)
				lease = unrecordedOwnerStepLease(t, c, id)
				heal()
				c.clock.advance(lease.Sub(c.clock.Now()) + time.Second)
			} else {
				if notices := eventsOfKind(workerLane(t, c.pool), workerevent.Notice); len(notices) != 1 || notices[0] != want {
					t.Fatalf("worker lane notices before the take = %+v, want exactly one %+v", notices, want)
				}
				takeOwnerStep(t, c, runner, first)
			}
			runNoticeRuntime(t, runner)
			if sent := listener.envelopes(); len(sent) != 1 {
				t.Fatalf("the listener was sent %d publishes of the owner-step, want one after the audit repair and take", len(sent))
			}
			if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 0 {
				t.Fatalf("%d owner-step rows left, want the row finished once its notice is recorded", rows)
			}
			notices := eventsOfKind(workerLane(t, c.pool), workerevent.Notice)
			if len(notices) != 1 || notices[0] != want {
				t.Fatalf("worker lane notices = %+v, want exactly one %+v", notices, want)
			}
		})
	}
}

func TestAFreshOutboxRecordsAnAcceptedNoticeOnceWithoutRepublishing(t *testing.T) {
	t.Parallel()
	c, listener, runner := ownerStepCase(t)
	heal := refuseWorkerNotices(t, c.pool, 0)
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1), c.at.Add(-time.Minute)))
	runNoticeRuntime(t, runner)
	first, id := acceptedOwnerStep(t, c, listener)
	lease := unrecordedOwnerStepLease(t, c, id)
	restarted := ownerRunner(c.pool, c.records, runner.notices, c.sup, c.clock.Now)
	restarted.queueWorkerEvent = runner.queueWorkerEvent
	restarted.runs = runner.runs
	takeOwnerStep(t, c, restarted, first)
	runNoticeRuntime(t, restarted)
	if stillLeased := unrecordedOwnerStepLease(t, c, id); !stillLeased.Equal(lease) {
		t.Fatalf("the restarted outbox changed the live lease from %s to %s on the take", lease, stillLeased)
	}
	heal()
	c.clock.advance(lease.Sub(c.clock.Now()) + time.Second)
	runNoticeRuntime(t, restarted)
	if sent := listener.envelopes(); len(sent) != 1 {
		t.Fatalf("the listener was sent %d publishes of the accepted owner-step across restart, want one", len(sent))
	}
	if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 0 {
		t.Fatalf("%d owner-step rows left, want the row finished once its notice is recorded", rows)
	}
	notices := eventsOfKind(workerLane(t, c.pool), workerevent.Notice)
	want := workerevent.Event{Kind: workerevent.Notice, Issue: c.key, Role: string(claim.RoleArchitect), Notice: string(record.OwnerStepNotice),
		Reason: "owner decision required", TextSHA256: workerevent.TextDigest(first.payload)}
	if len(notices) != 1 || notices[0] != want {
		t.Fatalf("worker lane notices = %+v, want exactly one %+v", notices, want)
	}
}

func TestOwnerStepsThatDifferOnlyInTheirInstructionsHaveDifferentDigests(t *testing.T) {
	t.Parallel()
	var sent []wireEnvelope
	var notices []workerevent.Event
	for _, reason := range []string{"Accept LEGION-208 as its spec says.", "Accept LEGION-208 once its benchmark passes."} {
		c, listener, runner := ownerStepCase(t)
		step := ownerStepOf("default", 1)
		step.Reason = reason
		enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, step, c.at.Add(-time.Minute)))
		if err := runner.RunOnce(c.ctx); err != nil {
			t.Fatalf("run the owner-step: %v", err)
		}
		sent = append(sent, listener.envelopes()...)
		notices = append(notices, eventsOfKind(workerLane(t, c.pool), workerevent.Notice)...)
	}
	if len(sent) != 2 || sent[0].message != sent[1].message || sent[0].payload == sent[1].payload {
		t.Fatalf("UNKNOWN: the owner-steps sent %+v are not two payloads under one summary", sent)
	}
	if len(notices) != 2 {
		t.Fatalf("worker lane notices = %+v, want one of each owner-step", notices)
	}
	if notices[0].TextSHA256 == notices[1].TextSHA256 {
		t.Fatalf("two owner-steps whose instructions differ carry one digest %s, want each the digest of what its owner was given", notices[0].TextSHA256)
	}
	for i, notice := range notices {
		if want := workerevent.TextDigest(sent[i].payload); notice.TextSHA256 != want {
			t.Fatalf("notice %d digest = %s, want %s, the digest of the payload the listener was sent", i, notice.TextSHA256, want)
		}
	}
}

func TestTheOwnerStepOfAMoveBackIntoAcceptingRecordsItsSendBackOnce(t *testing.T) {
	t.Parallel()
	t.Run("a move back", func(t *testing.T) {
		t.Parallel()
		c, listener, runner := ownerStepCase(t)
		step := ownerStepOf("default", 1)
		if err := store.Transact(c.ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := c.records.Issue(ctx, tx, c.key)
			if err != nil || issue == nil {
				return fmt.Errorf("read %s: %v", c.key, err)
			}
			if err := record.RememberSendBack(ctx, tx, *issue, "", claim.RoleMerger, phase.Merging, phase.Accepting, "backward"); err != nil {
				return err
			}
			return record.BindOwnerSendBack(ctx, tx, *issue, "", claim.RoleArchitect, *step.OwnerStep)
		}); err != nil {
			t.Fatalf("keep the move back and bind it to the owner-step's run: %v", err)
		}
		for range 2 {
			enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, step, c.at.Add(-time.Minute)))
			if err := runner.RunOnce(c.ctx); err != nil {
				t.Fatalf("run the owner-step: %v", err)
			}
		}
		sent := listener.envelopes()
		if len(sent) != 2 {
			t.Fatalf("the listener was sent %d owner-steps, want two", len(sent))
		}
		lane := workerLane(t, c.pool)
		var kinds []string
		for _, event := range lane {
			kinds = append(kinds, event.Kind)
		}
		if want := []string{"notice", "send_back", "notice"}; fmt.Sprint(kinds) != fmt.Sprint(want) {
			t.Fatalf("worker lane = %v, want %v: one send_back, beside the first owner-step's notice", kinds, want)
		}
		want := workerevent.Event{Kind: workerevent.SendBack, Issue: c.key, Role: string(claim.RoleMerger), From: string(phase.Merging),
			To: string(phase.Accepting), Reason: "backward", TextSHA256: workerevent.TextDigest(sentReason(t, sent[0]))}
		if lane[1] != want {
			t.Fatalf("send_back = %+v, want %+v", lane[1], want)
		}
	})
	t.Run("a forward entry", func(t *testing.T) {
		t.Parallel()
		c, listener, runner := ownerStepCase(t)
		enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1), c.at.Add(-time.Minute)))
		if err := runner.RunOnce(c.ctx); err != nil {
			t.Fatalf("run the owner-step: %v", err)
		}
		if sent := listener.envelopes(); len(sent) != 1 {
			t.Fatalf("the listener was sent %d owner-steps, want one", len(sent))
		}
		lane := workerLane(t, c.pool)
		if len(lane) != 1 || lane[0].Kind != workerevent.Notice {
			t.Fatalf("worker lane = %+v, want the owner-step's notice alone", lane)
		}
	})
}
