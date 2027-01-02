package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestWorkerEventOutboxPublishesOnWorkerSubject(t *testing.T) {
	t.Parallel()
	publisher := &outboxPublisher{}
	runner := &outbox{project: "legion", notices: publisher}
	payload := record.WorkerEvent{Project: "LEGION", Run: stateTestRun, At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Events: []workerevent.Event{{Kind: "end", Issue: "LEGION-1", Role: "implementer", Session: "session-1"}}}
	row, err := record.NewOutboxRow("LEGION", payload, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row.ID, row.CreatedAt = 42, time.UnixMicro(1797665400123456).UTC()
	if err := runner.run(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	sent := publisher.publishes()
	if len(sent) != 1 || sent[0].topic != "notifications.legion.legion.worker" || sent[0].key != "legion-outbox:42:1797665400123456" || !reflect.DeepEqual(sent[0].payload, payload) {
		t.Fatalf("worker publishes = %#v, want the event on the worker subject with the row's id and created_at", sent)
	}
}

func TestWorkerEventsGolden(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	identity := workerevent.Event{Issue: "LEGION-1", Role: "implementer", Session: "session-1"}
	launch := identity
	launch.Kind, launch.Model, launch.Release, launch.Start = "launch", "@default", "v1", "fresh"
	resume := launch
	resume.Start, resume.Resumes, resume.Image = "resume", "session-1", "worker:v1"
	prompt := identity
	prompt.Kind, prompt.Delivery, prompt.Send, prompt.Reason = "prompt", "delivery-1", "delivery-1.send-1", "implementing phase task"
	result := identity
	result.Kind, result.Delivery, result.Send, result.Outcome = "prompt_result", "delivery-1", "delivery-1.send-1", "sent"
	timedOut := identity
	timedOut.Kind, timedOut.Delivery, timedOut.Send, timedOut.Outcome = "prompt_result", "delivery-2", "delivery-2.send-1", "timeout"
	confirmed := identity
	confirmed.Kind, confirmed.Delivery, confirmed.Send = "prompt_confirmed", "delivery-2", "delivery-2.send-1"
	refused := identity
	refused.Kind, refused.Delivery, refused.Send, refused.Reason = "prompt_refused", "delivery-1", "delivery-1.send-1", "agent_busy"
	release := identity
	release.Kind, release.Pod = "release", "pod-1"
	end := identity
	end.Kind = "end"
	notice := workerevent.Event{Kind: "notice", Issue: "LEGION-1", Role: "architect", Session: "session-2",
		Notice: "phase-finished", Reason: "phase finished", TextSHA256: strings.Repeat("a", 64)}
	sendBack := workerevent.Event{Kind: "send_back", Issue: "LEGION-1", Role: "tester", From: "testing",
		To: "implementing", Reason: "tester_failed", TextSHA256: strings.Repeat("b", 64)}
	tick := workerevent.Event{Kind: "tick", StateSeq: 42}
	payload := record.WorkerEvent{Project: "LEGION", Run: stateTestRun, At: at,
		Events: []workerevent.Event{launch, prompt, result, refused, timedOut, confirmed, release, end, resume, notice, sendBack, tick}}
	row, err := record.NewOutboxRow("LEGION", payload, at)
	if err != nil {
		t.Fatal(err)
	}
	testgolden.Check(t, apifixture.Path("worker-events.json"), row.Payload, *updateStateFixtures,
		"go test ./internal/daemon -run '^TestWorkerEventsGolden$' -update")
}

func TestWorkerEventQueuesOnTheProjectsOutbox(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	w := &workflowRuntime{records: r.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	ctx := context.Background()
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.queueWorkerEvent(ctx, tx, workerevent.Event{Kind: "end", Issue: "LEGION-1", Role: "implementer", Session: "session-1"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var row record.OutboxRow
	if err := r.pool.QueryRow(ctx, `select id, kind, issue, payload from outbox where kind = 'worker_event'`).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.run(ctx, row); err != nil {
		t.Fatal(err)
	}
	sent := r.publisher.publishes()
	if len(sent) != 1 || sent[0].topic != "notifications.legion.legion.worker" {
		t.Fatalf("worker messages = %#v", sent)
	}
}

func TestAWorkerEventOfAnotherProjectsIssueNamesThatProject(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	w := &workflowRuntime{records: r.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	ctx := context.Background()
	events := []workerevent.Event{
		{Kind: workerevent.Launch, Issue: "OTHER-5", Role: "implementer", Session: "session-5", Model: "@default", Release: "v1", Start: workerevent.StartFresh},
		{Kind: workerevent.Prompt, Issue: "OTHER-5", Role: "implementer", Session: "session-5", Delivery: "delivery-5", Send: "delivery-5.a", Reason: "operator task"},
		{Kind: workerevent.Launch, Issue: "LEGION-1", Role: "implementer", Session: "session-1", Model: "@default", Release: "v1", Start: workerevent.StartFresh},
	}
	for _, event := range events {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return w.queueWorkerEvent(ctx, tx, event)
		}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := r.pool.Query(ctx, `select issue, payload->>'project', payload->'events'->0->>'issue', payload->'events'->0->>'kind'
		from outbox where kind = 'worker_event' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var lane, project, issue, kind string
		if err := rows.Scan(&lane, &project, &issue, &kind); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s lane, project %s: %s %s", lane, project, kind, issue))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"LEGION lane, project OTHER: launch OTHER-5",
		"LEGION lane, project OTHER: prompt OTHER-5",
		"LEGION lane, project LEGION: launch LEGION-1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("worker rows = %q, want %q", got, want)
	}
}

func TestAWorkerEventTheListenerRefusesDoesNotHoldTheLane(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	w := &workflowRuntime{records: r.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	ctx := context.Background()
	queue := func(session string) {
		t.Helper()
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return w.queueWorkerEvent(ctx, tx, workerevent.Event{Kind: workerevent.End, Issue: "LEGION-1", Role: "implementer", Session: session})
		}); err != nil {
			t.Fatal(err)
		}
	}
	drain := func() {
		t.Helper()
		if drained, _ := r.runner.drain(pg.ForConcurrentWorker(ctx), "LEGION", []record.OutboxKind{record.OutboxKindWorkerEvent}); !drained {
			t.Fatalf("the worker lane did not drain; log:\n%s", r.logged.String())
		}
	}
	r.publisher.refuseWith(fmt.Errorf("publish notice to %s: listener returned 413 Request Entity Too Large: %w", notify.WorkerTopic("legion"),
		notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "bus: the message is too large: nats: maximum payload exceeded"}))
	queue("refused-session")
	drain()
	r.publisher.refuseWith(nil)
	queue("next-session")
	drain()
	var left int
	if err := r.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'worker_event'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("worker rows left = %d (%v), want none: the refused row finished and the next one sent", left, err)
	}
	sent := r.publisher.publishes()
	last, ok := sent[len(sent)-1].payload.(record.WorkerEvent)
	if !ok || last.Events[0].Session != "next-session" {
		t.Fatalf("the last worker publish = %#v, want the next session's end", sent[len(sent)-1])
	}
	if refused := strings.Count(r.logged.String(), "outbox worker event refused by the listener and dropped"); refused != 1 {
		t.Fatalf("logged %d refusals of a worker event, want one; log:\n%s", refused, r.logged.String())
	}
}

func TestAWorkerEventWhoseCommitReplyWasLostIsQueuedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newStateRig(t)
	proxied, fault := testdb.CommitFaults(t, r.pool.Config().ConnString())
	st, err := store.Open(ctx, proxied)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(testpg.Project)
	w := &workflowRuntime{pool: st.Pool(), records: r.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	end := workerevent.Event{ID: "end:session-1", Kind: workerevent.End, Issue: "LEGION-1", Role: "implementer", Session: "session-1"}
	queue := func() error {
		return store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error { return w.queueWorkerEvent(ctx, tx, end) })
	}
	fired := fault.Cut("insert into outbox", testdb.CutAfterCommitRefusing)
	err = queue()
	testdb.Met(t, fired)
	if !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the first write = %v, want its commit's outcome unknown", err)
	}
	fault.Refuse(false)
	if err := queue(); err != nil {
		t.Fatal(err)
	}
	var rows int
	var ids string
	if err := r.pool.QueryRow(ctx, `select count(*), coalesce(string_agg(id::text, ',' order by id), '') from outbox
		where kind = 'worker_event' and payload->'events'->0->>'session' = $1`, end.Session).Scan(&rows, &ids); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("the event is queued in outbox rows %s, want one row: its commit landed before its reply was lost", ids)
	}
}

func TestTheWorkerLanesTickForgetsWorkerEventIDsAWeekOld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newStateRig(t)
	w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	if _, err := r.pool.Exec(ctx, `insert into worker_event_ids (id, written_at) values
		('prompt_result:old', now() - interval '8 days'), ('prompt_result:recent', now() - interval '6 days')`); err != nil {
		t.Fatal(err)
	}
	if err := w.queueWorkerTick(ctx); err != nil {
		t.Fatal(err)
	}
	var kept string
	if err := r.pool.QueryRow(ctx, `select coalesce(string_agg(id, ',' order by id), '') from worker_event_ids`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != "prompt_result:recent" {
		t.Fatalf("worker event ids kept after the tick = %q, want only the one under a week old", kept)
	}
}
