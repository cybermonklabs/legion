package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// workerLane is every event the worker lane holds queued, in the order of its rows.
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

// eventsOfKind is the events of kind among events, in their order.
func eventsOfKind(events []workerevent.Event, kind string) []workerevent.Event {
	var of []workerevent.Event
	for _, event := range events {
		if event.Kind == kind {
			of = append(of, event)
		}
	}
	return of
}

// refuseWorkerNotices makes the database refuse the insert of each worker_event row that carries a
// notice, failing the transaction that writes it, for the first times inserts (every insert where
// times is 0) until heal drops the refusal. The count is a sequence, which a failed transaction
// does not roll back.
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

// ownerStepCase is an owner-step delivery of LEGION-208's acceptance (newEndCase) through a
// listener on the wire, with the outbox recording each notice the listener takes on the worker
// lane of LEGION.
func ownerStepCase(t *testing.T) (*endCase, *wireListener, *outbox) {
	t.Helper()
	c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
	listener := &wireListener{}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner := ownerRunner(c.pool, c.records, notify.New(server.URL, ""), c.sup, c.clock.Now)
	runner.queueWorkerEvent = (&workflowRuntime{records: c.records, dispatchProject: "LEGION", stateRun: stateTestRun}).queueWorkerEvent
	return c, listener, runner
}

// sentReason is the Reason of the owner-step the listener was sent: the task the owner is told.
func sentReason(t *testing.T, sent wireEnvelope) string {
	t.Helper()
	var notice record.Notice
	if err := json.Unmarshal([]byte(sent.payload), &notice); err != nil || notice.Reason == "" {
		t.Fatalf("the owner-step sent %s holds no task: %v", sent.payload, err)
	}
	return notice.Reason
}

// The listener takes an owner-step, and the write that records its notice on the worker lane
// fails. The row, the durable source of the message, is not finished while the notice is
// unrecorded, and within one run of the daemon the notice is recorded once, with no second
// publish of the message.
//
// Where the database refuses the notice's row once, the row's finish writes the notice the
// listener took beside its delete, in the same run. Where it refuses it until it recovers, the
// finish fails with it and the row stays queued; once the database recovers and the row's lease
// lapses, the same outbox's next run of the row records the notice and finishes, and sends
// nothing: the listener took the message's bytes already, and a kept message sent again can reach
// its holder twice. (A fresh outbox, as after a restart, knows none of that:
// TestAFreshOutboxSendsTheFirstPublishAgainAndRecordsTheNoticeOnce.)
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
			enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1, 0), c.at.Add(-time.Minute)))
			if err := runner.RunOnce(c.ctx); err != nil {
				t.Fatalf("run the owner-step: %v", err)
			}
			if sent := listener.envelopes(); len(sent) != 1 {
				t.Fatalf("the listener was sent %d publishes of the owner-step, want one", len(sent))
			}
			if refusal.times == 0 {
				if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 1 {
					t.Fatalf("%d owner-step rows while the database refuses the notice, want the row kept: its finish would leave the notice the listener took unrecorded for good", rows)
				}
				if notices := eventsOfKind(workerLane(t, c.pool), workerevent.Notice); len(notices) != 0 {
					t.Fatalf("worker lane holds %+v while the database refuses notices", notices)
				}
				heal()
				c.clock.advance(outboxLease + time.Second)
				if err := runner.RunOnce(c.ctx); err != nil {
					t.Fatalf("run the owner-step again once the database recovered: %v", err)
				}
			}
			sent := listener.envelopes()
			if len(sent) != 1 {
				t.Fatalf("the listener was sent %d publishes of the owner-step, want one: the run that records the owed notice sends nothing", len(sent))
			}
			if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 0 {
				t.Fatalf("%d owner-step rows left, want the row finished once its notice is recorded", rows)
			}
			notices := eventsOfKind(workerLane(t, c.pool), workerevent.Notice)
			want := workerevent.Event{Kind: workerevent.Notice, Issue: c.key, Role: string(claim.RoleArchitect), Notice: string(record.OwnerStepNotice),
				Reason: "owner decision required", TextSHA256: workerevent.TextDigest(sent[0].payload)}
			if len(notices) != 1 || notices[0] != want {
				t.Fatalf("worker lane notices = %+v, want exactly one %+v", notices, want)
			}
		})
	}
}

// The listener takes an owner-step, the database refuses the record of its notice until it
// recovers, and the daemon restarts before then: the outbox that recovers is a fresh one, which
// holds no notice owed (outbox.owed lives in the process). The row was kept, so its next run sends
// its first publish again, the same summary, payload and dedupe key the listener took, which the
// listener answers as the message it stored, as the outbox does for any row whose finish failed;
// and that answer records the notice, once: the worker lane holds exactly one notice of the
// owner-step in the end, not none and not two.
func TestAFreshOutboxSendsTheFirstPublishAgainAndRecordsTheNoticeOnce(t *testing.T) {
	t.Parallel()
	c, listener, runner := ownerStepCase(t)
	heal := refuseWorkerNotices(t, c.pool, 0)
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1, 0), c.at.Add(-time.Minute)))
	if err := runner.RunOnce(c.ctx); err != nil {
		t.Fatalf("run the owner-step: %v", err)
	}
	if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 1 {
		t.Fatalf("%d owner-step rows while the database refuses the notice, want the row kept", rows)
	}
	if notices := eventsOfKind(workerLane(t, c.pool), workerevent.Notice); len(notices) != 0 {
		t.Fatalf("worker lane holds %+v while the database refuses notices", notices)
	}
	heal()
	c.clock.advance(outboxLease + time.Second)
	restarted := ownerRunner(c.pool, c.records, runner.notices, c.sup, c.clock.Now)
	restarted.queueWorkerEvent = runner.queueWorkerEvent
	if err := restarted.RunOnce(c.ctx); err != nil {
		t.Fatalf("run the owner-step again from a fresh outbox once the database recovered: %v", err)
	}
	sent := listener.envelopes()
	sameEnvelopeAgain(t, "the owner-step", sent)
	if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 0 {
		t.Fatalf("%d owner-step rows left, want the row finished once its notice is recorded", rows)
	}
	notices := eventsOfKind(workerLane(t, c.pool), workerevent.Notice)
	want := workerevent.Event{Kind: workerevent.Notice, Issue: c.key, Role: string(claim.RoleArchitect), Notice: string(record.OwnerStepNotice),
		Reason: "owner decision required", TextSHA256: workerevent.TextDigest(sent[0].payload)}
	if len(notices) != 1 || notices[0] != want {
		t.Fatalf("worker lane notices = %+v, want exactly one %+v", notices, want)
	}
}

// An owner-step's summary names only its kind and its issue; its instructions are its Reason, in
// the structured payload the owner is given. Two owner-steps of one run that differ only in their
// instructions are sent under one summary, and the notices recorded for them carry different
// digests, each of the payload the listener was sent.
func TestOwnerStepsThatDifferOnlyInTheirInstructionsHaveDifferentDigests(t *testing.T) {
	t.Parallel()
	var sent []wireEnvelope
	var notices []workerevent.Event
	for _, reason := range []string{"Accept LEGION-208 as its spec says.", "Accept LEGION-208 once its benchmark passes."} {
		c, listener, runner := ownerStepCase(t)
		step := ownerStepOf("default", 1, 0)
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

// A move back into the owner's acceptance is bound to the owner-step that tells the acceptance's
// run (record.BindOwnerSendBack), and the listener's acceptance of that owner-step records it as
// one send_back beside the notice: the role that sent the work back, both phases and the trigger,
// hashed over the task the owner-step sent. A second owner-step of the run records its notice and
// no second send_back, and an owner-step of a run no move was bound to, a forward entry's, records
// none.
func TestTheOwnerStepOfAMoveBackIntoAcceptingRecordsItsSendBackOnce(t *testing.T) {
	t.Parallel()
	t.Run("a move back", func(t *testing.T) {
		t.Parallel()
		c, listener, runner := ownerStepCase(t)
		step := ownerStepOf("default", 1, 0)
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
		enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1, 0), c.at.Add(-time.Minute)))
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
