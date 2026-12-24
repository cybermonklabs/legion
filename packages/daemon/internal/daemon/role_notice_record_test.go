package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner := ownerRunner(c.pool, c.records, notify.New(server.URL, ""), c.sup, c.clock.Now)
	runner.queueWorkerEvent = (&workflowRuntime{records: c.records, dispatchProject: "LEGION", stateRun: stateTestRun}).queueWorkerEvent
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

// A row of a logical notice another telling ended sends again only its own kept first publish, the
// same bytes under the same key, and only while what the row knows durably of the listener's
// answer to them says it is unknown (record.OutboxSendState.EndStops). A fresh outbox owes nothing
// in memory, so that send is how it recovers the answer: the listener's answer to it records the
// role notice the listener took once, with the owner-step's send_back, and the row finishes as a
// telling, as the base does with no logical end. A row whose every send the listener refused before
// it stored anything (its 429 sender_rate_limited), a row that never sent and a row its own run
// ended under its lease send nothing after the end, and a row whose answer is still unknown once the
// stream's duplicate window from its first send passed (record.RecoveryWindow) ends with one ERROR
// line and sends nothing more.
func TestARowOfAnEndedNoticeSendsOnlyAKeptPublishWhoseAnswerIsUnknown(t *testing.T) {
	t.Parallel()
	type endedRow struct {
		c        *endCase
		listener *wireListener
		runner   *outbox
		id       int64
		topic    string
	}
	start := func(t *testing.T, answers map[int]wireAnswer, receiptTimeoutAt int) endedRow {
		t.Helper()
		c, listener, runner := ownerStepCase(t)
		listener.mu.Lock()
		listener.answers, listener.receiptTimeoutAt = answers, receiptTimeoutAt
		listener.mu.Unlock()
		step := ownerStepOf("default", 1, 0)
		keepMoveBack(t, c, *step.OwnerStep)
		id := enqueueNoticeRow(t, c.pool, c.records, c.key, step, c.at.Add(-time.Minute))
		return endedRow{c: c, listener: listener, runner: runner, id: id, topic: notify.RoleTopicPrefix + string(c.architect)}
	}
	run := func(t *testing.T, s endedRow, runner *outbox) {
		t.Helper()
		if err := runner.RunOnce(s.c.ctx); err != nil {
			t.Fatalf("run the owner-step: %v", err)
		}
	}
	later := func(s endedRow) { s.c.clock.advance(outboxLease + time.Second) }
	fresh := func(s endedRow) *outbox {
		restarted := ownerRunner(s.c.pool, s.c.records, s.runner.notices, s.c.sup, s.c.clock.Now)
		restarted.queueWorkerEvent = s.runner.queueWorkerEvent
		return restarted
	}
	logged := func(runner *outbox) *syncBuffer {
		logs := &syncBuffer{}
		runner.log = slog.New(slog.NewTextHandler(logs, nil))
		return logs
	}
	published := func(s endedRow) []wireEnvelope {
		var sent []wireEnvelope
		for _, envelope := range s.listener.envelopes() {
			if envelope.topic == s.topic {
				sent = append(sent, envelope)
			}
		}
		return sent
	}
	owed := func(t *testing.T, s endedRow, id int64) {
		t.Helper()
		if rows := outboxRowsOfKind(t, s.c.pool, s.c.key, record.OutboxKindNotice); rows != 1 || !owesNotice(s.runner, id) {
			t.Fatalf("setup: %d owner-step rows, notice owed %t, while the database refuses the notice; want the row kept and its notice owed",
				rows, owesNotice(s.runner, id))
		}
	}
	sentAgain := func(t *testing.T, sent []wireEnvelope, times int) {
		t.Helper()
		if len(sent) != times {
			t.Fatalf("the listener was sent %d publishes of the owner-step, want %d, each the first one's again", len(sent), times)
		}
		for i, again := range sent[1:] {
			if again.topic != sent[0].topic || again.key != sent[0].key || again.message != sent[0].message || again.payload != sent[0].payload {
				t.Fatalf("publish %d of the owner-step = %+v, want the first publish %+v again: the same summary and bytes under the same key",
					i+2, again, sent[0])
			}
		}
	}
	told := func(t *testing.T, s endedRow, sent wireEnvelope, holder string) {
		t.Helper()
		if copies := s.listener.takenCopies(s.topic); copies != 1 {
			t.Fatalf("the listener took %d copies of the owner-step, want one: a send after the end is the stored message again", copies)
		}
		if rows := outboxRowsOfKind(t, s.c.pool, s.c.key, record.OutboxKindNotice); rows != 0 {
			t.Fatalf("%d owner-step rows left, want the row finished as a telling", rows)
		}
		want := []workerevent.Event{
			{Kind: workerevent.Notice, Issue: s.c.key, Role: string(claim.RoleArchitect), Session: holder, Notice: string(record.OwnerStepNotice),
				Reason: "owner decision required", TextSHA256: workerevent.TextDigest(sent.payload)},
			{Kind: workerevent.SendBack, Issue: s.c.key, Role: string(claim.RoleMerger), From: string(phase.Merging),
				To: string(phase.Accepting), Reason: "backward", TextSHA256: workerevent.TextDigest(sentReason(t, sent))},
		}
		if lane := workerLane(t, s.c.pool); !slices.Equal(lane, want) {
			t.Fatalf("worker lane = %+v, want %+v: the answer to the send after the end records the notice the listener took once", lane, want)
		}
		if ended, now := noticeEndedOf(t, s.c.pool, s.c.key, 1), s.c.clock.Now(); !ended.Equal(now) {
			t.Fatalf("the owner-step's run records the end of its notice at %s, want %s, the telling's finish", ended, now)
		}
	}
	untold := func(t *testing.T, s endedRow, logs *syncBuffer) {
		t.Helper()
		if lane := workerLane(t, s.c.pool); len(eventsOfKind(lane, workerevent.Notice)) != 0 || len(eventsOfKind(lane, workerevent.SendBack)) != 0 {
			t.Fatalf("worker lane = %+v, want no notice and no send_back: the listener took nothing", lane)
		}
		if rows := outboxRowsOfKind(t, s.c.pool, s.c.key, record.OutboxKindNotice); rows != 0 {
			t.Fatalf("%d owner-step rows left, want the row ended", rows)
		}
		if ended, now := noticeEndedOf(t, s.c.pool, s.c.key, 1), s.c.clock.Now(); !ended.Equal(now) {
			t.Fatalf("the owner-step's run records the end of its notice at %s, want %s, the row's finish", ended, now)
		}
		if !strings.Contains(logs.String(), "its logical notice already ended") {
			t.Fatalf("log %q, want the row ended on the end of its logical notice (finishEndedNotice)", logs.String())
		}
	}
	toldMark := func(t *testing.T, s endedRow) record.OwnerTold {
		t.Helper()
		var launch int64
		var session string
		if err := s.c.pool.QueryRow(s.c.ctx, `select coalesce(owner_told_launch, 0), coalesce(owner_told_session, '') from step_starts
			where issue = $1 and kind = 'step' and place = 5 and starts = 1`, s.c.key).Scan(&launch, &session); err != nil {
			t.Fatalf("read whom the owner-step of %s reached: %v", s.c.key, err)
		}
		return record.OwnerTold{Launch: uint64(launch), Session: session}
	}
	t.Run("fresh_outbox_after_the_end", func(t *testing.T) {
		t.Parallel()
		s := start(t, nil, 0)
		heal := refuseWorkerNotices(t, s.c.pool, 0)
		run(t, s, s.runner)
		owed(t, s, s.id)
		heal()
		endTelling(t, s.c, s.id)
		later(s)
		run(t, s, fresh(s))
		sent := published(s)
		sameEnvelopeAgain(t, "the owner-step", sent)
		told(t, s, sent[0], "")
		if mark := toldMark(t, s); mark != (record.OwnerTold{Launch: 1, Session: "ses-owner"}) {
			t.Fatalf("the owner-step's told mark = %+v, want the claim's launch and session", mark)
		}
	})
	t.Run("the_resend_reaches_a_holder", func(t *testing.T) {
		t.Parallel()
		s := start(t, map[int]wireAnswer{2: {status: http.StatusOK, holder: "ses-holder"}}, 0)
		heal := refuseWorkerNotices(t, s.c.pool, 0)
		run(t, s, s.runner)
		owed(t, s, s.id)
		heal()
		endTelling(t, s.c, s.id)
		later(s)
		restarted := fresh(s)
		logs := logged(restarted)
		run(t, s, restarted)
		sent := published(s)
		sameEnvelopeAgain(t, "the owner-step", sent)
		told(t, s, sent[0], "ses-holder")
		if mark := toldMark(t, s); mark != (record.OwnerTold{Session: "ses-holder"}) {
			t.Fatalf("the owner-step's told mark = %+v, want the holder the listener named for the send after the end", mark)
		}
		for _, line := range []string{"finished without publishing", "its logical notice already ended", ownerStepStaleLine} {
			if strings.Contains(logs.String(), line) {
				t.Fatalf("log %q holds %q, want the row finished as the telling its answer names", logs.String(), line)
			}
		}
	})
	t.Run("a_row_kept_by_an_earlier_build", func(t *testing.T) {
		t.Parallel()
		s := start(t, nil, 0)
		heal := refuseWorkerNotices(t, s.c.pool, 0)
		run(t, s, s.runner)
		owed(t, s, s.id)
		if _, err := s.c.pool.Exec(s.c.ctx, `update outbox set first_publish = jsonb_build_object('message', first_publish->'message',
			'payload', first_publish->'payload', 'dedupe_key', first_publish->'dedupe_key') where id = $1`, s.id); err != nil {
			t.Fatalf("keep the first publish of row %d as a build before the answer kept it: %v", s.id, err)
		}
		heal()
		endTelling(t, s.c, s.id)
		later(s)
		run(t, s, fresh(s))
		sent := published(s)
		sameEnvelopeAgain(t, "the owner-step", sent)
		told(t, s, sent[0], "")
		if mark := toldMark(t, s); mark != (record.OwnerTold{Launch: 1, Session: "ses-owner"}) {
			t.Fatalf("the owner-step's told mark = %+v, want the claim's launch and session", mark)
		}
	})
	t.Run("maybe_stored_then_429", func(t *testing.T) {
		t.Parallel()
		s := start(t, map[int]wireAnswer{1: {status: http.StatusServiceUnavailable}, 2: {status: http.StatusTooManyRequests}}, 0)
		run(t, s, s.runner)
		later(s)
		run(t, s, s.runner)
		if sent := published(s); len(sent) != 2 {
			t.Fatalf("setup: the listener was sent %d publishes of the owner-step, want the one it answered maybe_stored and the one it answered 429", len(sent))
		}
		endTelling(t, s.c, s.id)
		later(s)
		run(t, s, s.runner)
		sent := published(s)
		sentAgain(t, sent, 3)
		told(t, s, sent[0], "")
	})
	t.Run("a_resend_lost_after_a_429", func(t *testing.T) {
		t.Parallel()
		s := start(t, map[int]wireAnswer{1: {status: http.StatusTooManyRequests}}, 0)
		heal := refuseWorkerNotices(t, s.c.pool, 0)
		run(t, s, s.runner)
		later(s)
		run(t, s, s.runner)
		owed(t, s, s.id)
		heal()
		endTelling(t, s.c, s.id)
		later(s)
		run(t, s, fresh(s))
		sent := published(s)
		sentAgain(t, sent, 3)
		told(t, s, sent[0], "")
	})
	t.Run("not_stored_sends_nothing", func(t *testing.T) {
		t.Parallel()
		s := start(t, map[int]wireAnswer{1: {status: http.StatusTooManyRequests}}, 0)
		logs := logged(s.runner)
		run(t, s, s.runner)
		endTelling(t, s.c, s.id)
		later(s)
		run(t, s, s.runner)
		if sent := published(s); len(sent) != 1 {
			t.Fatalf("the listener was sent %d publishes of the owner-step, want only the one it answered 429 before it stored anything", len(sent))
		}
		untold(t, s, logs)
	})
	t.Run("no_first_publish_sends_nothing", func(t *testing.T) {
		t.Parallel()
		s := start(t, nil, 0)
		logs := logged(s.runner)
		endTelling(t, s.c, s.id)
		run(t, s, s.runner)
		if sent := published(s); len(sent) != 0 {
			t.Fatalf("the listener was sent %+v, want nothing: the row never sent before its notice ended", sent)
		}
		untold(t, s, logs)
	})
	t.Run("a_copy_sent_before_the_end", func(t *testing.T) {
		t.Parallel()
		s := start(t, nil, 1)
		heal := refuseWorkerNotices(t, s.c.pool, 0)
		run(t, s, s.runner)
		var copied int64
		if err := s.c.pool.QueryRow(s.c.ctx, `select id from outbox where kind = 'notice' and (payload->>'resend_of')::bigint = $1`, s.id).Scan(&copied); err != nil {
			t.Fatalf("setup: read the copy the receipt_timeout of row %d queued: %v", s.id, err)
		}
		later(s)
		run(t, s, s.runner)
		if sent := published(s); len(sent) != 2 {
			t.Fatalf("setup: the listener was sent %d publishes of the owner-step, want the source's it did not confirm and its copy's", len(sent))
		}
		owed(t, s, copied)
		heal()
		endTelling(t, s.c, s.id)
		later(s)
		run(t, s, fresh(s))
		sent := published(s)
		if len(sent) < 2 {
			t.Fatalf("the listener was sent %d publishes of the owner-step, want the source's, its copy's and the copy's again", len(sent))
		}
		sameEnvelopeAgain(t, "the copy", sent[1:])
		told(t, s, sent[1], "")
	})
	t.Run("an_unknown_row_ends_at_its_recovery_window", func(t *testing.T) {
		t.Parallel()
		s := start(t, map[int]wireAnswer{2: {status: http.StatusServiceUnavailable}}, 0)
		heal := refuseWorkerNotices(t, s.c.pool, 0)
		firstSent := s.c.clock.Now()
		run(t, s, s.runner)
		owed(t, s, s.id)
		heal()
		endTelling(t, s.c, s.id)
		later(s)
		restarted := fresh(s)
		logs := logged(restarted)
		run(t, s, restarted)
		if sent := published(s); len(sent) != 2 {
			t.Fatalf("setup: the listener was sent %d publishes of the owner-step, want the first and the one after the end it answered maybe_stored", len(sent))
		}
		s.c.clock.advance(firstSent.Add(record.RecoveryWindow + time.Second).Sub(s.c.clock.Now()))
		run(t, s, restarted)
		if sent := published(s); len(sent) != 2 {
			t.Fatalf("the listener was sent %d publishes of the owner-step, want no further one once the stream's window from the first send passed", len(sent))
		}
		if lane := workerLane(t, s.c.pool); len(eventsOfKind(lane, workerevent.Notice)) != 0 || len(eventsOfKind(lane, workerevent.SendBack)) != 0 {
			t.Fatalf("worker lane = %+v, want no notice and no send_back: no answer was recovered", lane)
		}
		if rows := outboxRowsOfKind(t, s.c.pool, s.c.key, record.OutboxKindNotice); rows != 0 {
			t.Fatalf("%d owner-step rows left, want the row ended", rows)
		}
		if ended, now := noticeEndedOf(t, s.c.pool, s.c.key, 1), s.c.clock.Now(); !ended.Equal(now) {
			t.Fatalf("the owner-step's run records the end of its notice at %s, want %s, the row's finish", ended, now)
		}
		if lines := strings.Count(logs.String(), noticeAnswerLostLine); lines != 1 {
			t.Fatalf("log %q holds %d lines saying the answer was not recovered within the stream's window, want one", logs.String(), lines)
		}
		if lines := strings.Count(logs.String(), `level=ERROR msg="`+noticeAnswerLostLine+`"`); lines != 1 {
			t.Fatalf("log %q holds %d ERROR lines saying the answer was not recovered within the stream's window, want its one line at ERROR", logs.String(), lines)
		}
	})
	t.Run("own_leased_end_with_an_owed_notice", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, true)
		holding, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaimOn(t, holding, "LEGION-1", supervise.StateWorking, "ses_arch")
		stopped, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaimOn(t, stopped, "LEGION-1", supervise.StateSuspended, "")
		listener := &wireListener{}
		server := httptest.NewServer(listener)
		t.Cleanup(server.Close)
		clock := &heldClock{at: time.Now().UTC().Truncate(time.Second)}
		runner := ownerRunner(pool, records, notify.New(server.URL, ""), holding, clock.Now)
		runner.queueWorkerEvent = (&workflowRuntime{records: records, dispatchProject: "LEGION", stateRun: stateTestRun}).queueWorkerEvent
		heal := refuseWorkerNotices(t, pool, 0)
		kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: "The daemon did not delete the pod of LEGION-1 (pod pod-a)."}
		id := enqueueNoticeRow(t, pool, records, "LEGION-1", kept, clock.Now().Add(-time.Minute))
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the notice: %v", err)
		}
		if rows := outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindNotice); rows != 1 || !owesNotice(runner, id) {
			t.Fatalf("setup: %d notice rows, notice owed %t, while the database refuses the notice; want the row kept and its notice owed",
				rows, owesNotice(runner, id))
		}
		heal()
		lost := false
		runner.failFinish = func(record.OutboxRow) error {
			if lost {
				return nil
			}
			lost = true
			return errors.New("the daemon stopped before the end's finish committed")
		}
		runner.supervisor = stopped
		clock.advance(outboxLease + time.Second)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the notice once its architect stopped with its finished tree: %v", err)
		}
		if !lost || outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindNotice) != 1 {
			t.Fatalf("setup: the end's finish failed %t, want it failed and the row kept for its next run", lost)
		}
		clock.advance(outboxLease + time.Second)
		restarted := ownerRunner(pool, records, runner.notices, stopped, clock.Now)
		restarted.queueWorkerEvent = runner.queueWorkerEvent
		if err := restarted.runRow(ctx, record.OutboxRow{ID: id, Kind: record.OutboxKindNotice, Issue: "LEGION-1"}); err != nil {
			t.Fatalf("run the notice from a fresh outbox: %v", err)
		}
		var sent []wireEnvelope
		for _, envelope := range listener.envelopes() {
			if envelope.topic == architectTopic(t, "LEGION-1") {
				sent = append(sent, envelope)
			}
		}
		if len(sent) != 1 {
			t.Fatalf("the listener was sent %d publishes of the notice, want the one it took: the run that ended the row under its lease holds its answer", len(sent))
		}
		notices := eventsOfKind(workerLane(t, pool), workerevent.Notice)
		if len(notices) != 1 || notices[0].Notice != string(record.WorkspaceKeptNotice) || notices[0].TextSHA256 != workerevent.TextDigest(sent[0].payload) {
			t.Fatalf("worker lane notices = %+v, want exactly the one the listener took: the row's own end under its lease records it", notices)
		}
		var copies int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice' and payload->>'kind' = 'workspace-kept'`).Scan(&copies); err != nil {
			t.Fatalf("count the controller's copies: %v", err)
		}
		if copies != 1 {
			t.Fatalf("%d controller copies of the notice, want one", copies)
		}
		if rows := outboxRowsOfKind(t, pool, "LEGION-1", record.OutboxKindNotice); rows != 0 {
			t.Fatalf("%d notice rows left, want the row ended", rows)
		}
	})
}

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
