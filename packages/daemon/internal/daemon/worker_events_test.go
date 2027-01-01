package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/apifixture"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testgolden"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workerevent"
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

func TestAClaimWriteAndItsOwedWorkerEventsCommitTogether(t *testing.T) {
	t.Parallel()
	result := workerevent.Event{Kind: workerevent.PromptResult, Issue: "LEGION-1", Role: "implementer", Session: "session-1",
		Delivery: "delivery-1", Send: "delivery-1.send-1", Outcome: "sent"}
	for i, tc := range []struct {
		name     string
		run      string
		writeErr error
		want     string
	}{
		{name: "both are written", run: stateTestRun, want: "write 1, events 1"},
		{name: "an event the outbox refuses undoes the claim write", want: "write 0, events 0"},
		{name: "a failed claim write queues no event", run: stateTestRun, writeErr: errors.New("the claim write failed"), want: "write 0, events 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := newStateRig(t)
			w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: "LEGION", stateRun: tc.run}
			table := fmt.Sprintf("claim_write_probe_%d", i)
			write := func(ctx context.Context) error {
				return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, "create table "+table+" (id int)"); err != nil {
						return err
					}
					return tc.writeErr
				})
			}
			err := w.writeWithWorkerEvents(ctx, []workerevent.Event{result}, write)
			var written, events int
			if err := r.pool.QueryRow(ctx, `select count(*) from pg_tables where tablename = $1`, table).Scan(&written); err != nil {
				t.Fatal(err)
			}
			if err := r.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'worker_event'`).Scan(&events); err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("write %d, events %d", written, events); got != tc.want || (err == nil) != (written == 1) {
				t.Fatalf("after the joined write (error %v) the store holds %s, want %s", err, got, tc.want)
			}
		})
	}
}

func taskThatHoldsADecision(t *testing.T, st *store.Store, issue string) (architect supervise.Claim, confirm func(context.Context) error, owed func() int) {
	t.Helper()
	ctx, at := context.Background(), time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	recorded := podIssueRecord()
	recorded.Key, recorded.Tree = issue, issue
	putOutboxIssue(t, st.Pool(), record.NewStore(), recorded)
	answer := record.DecisionMark{Issue: issue, Ref: "dispatch://" + issue + "/ask/1", At: at, Decision: record.DecisionAskAnswered, Actor: "user:alice"}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().AddParkedDecision(ctx, tx, answer.Parked())
	}); err != nil {
		t.Fatalf("keep the person's answer: %v", err)
	}
	kept, err := json.Marshal(record.KeptDecisions{Decisions: []record.DecisionMark{answer}})
	if err != nil {
		t.Fatal(err)
	}
	architect = supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateReady, Session: "ses-architect"}
	task := supervise.Delivery{ID: "outbox:1", Task: "a person answered", Generation: 1, QueuedAt: at, Kept: kept}
	if _, err := st.PutClaimAndDelivery(ctx, architect, task); err != nil {
		t.Fatalf("queue the architect's task: %v", err)
	}
	task.DeliveredAt, task.ConfirmedAt = at, at
	return architect, func(ctx context.Context) error { return st.PutDelivery(ctx, architect.Token, task) }, func() int {
		var decisions int
		if err := st.Pool().QueryRow(ctx, "select count(*) from parked_decisions where issue = $1", issue).Scan(&decisions); err != nil {
			t.Fatal(err)
		}
		return decisions
	}
}

func TestATaskThatHoldsADecisionIsWrittenWithTheWorkerEventsItsClaimOwes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newStateRig(t)
	st := outboxTreeStore(t, r.pool)
	_, confirm, owed := taskThatHoldsADecision(t, st, "LEGION-301")
	w := &workflowRuntime{pool: st.Pool(), records: r.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	result := workerevent.Event{Kind: workerevent.PromptResult, Issue: "LEGION-301", Role: "architect", Session: "ses-architect",
		Delivery: "outbox:1", Send: "outbox:1.send-1", Outcome: "sent"}
	if err := w.writeWithWorkerEvents(ctx, []workerevent.Event{result}, confirm); err != nil {
		t.Fatalf("write the confirmation with the owed event: %v", err)
	}
	var events int
	if err := r.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'worker_event'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 || owed() != 0 {
		t.Fatalf("the store holds %d worker events and still owes %d decisions, want the event and nothing owed", events, owed())
	}
}

func TestAResultWhoseCommitReplyWasLostIsQueuedOnce(t *testing.T) {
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
	result := workerevent.Event{ID: "prompt_result:delivery-1.send-1", Kind: workerevent.PromptResult, Issue: "LEGION-1", Role: "implementer",
		Session: "session-1", Delivery: "delivery-1", Send: "delivery-1.send-1", Outcome: "sent"}
	fired := fault.Cut("insert into outbox", testdb.CutAfterCommitRefusing)
	err = w.enqueueWorkerEvent(ctx, result)
	testdb.Met(t, fired)
	if !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the first write = %v, want its commit's outcome unknown", err)
	}
	fault.Refuse(false)
	if err := w.writeWithWorkerEvents(ctx, []workerevent.Event{result}, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := w.enqueueWorkerEvent(ctx, result); err != nil {
		t.Fatal(err)
	}
	var rows int
	var ids string
	if err := r.pool.QueryRow(ctx, `select count(*), coalesce(string_agg(id::text, ',' order by id), '') from outbox
		where kind = 'worker_event' and payload->'events'->0->>'send' = $1`, result.Send).Scan(&rows, &ids); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("the result is queued in outbox rows %s, want one row: its commit landed before its reply was lost", ids)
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

func TestTheWorkerLanesTickWritesTheMachinesOwedWorkerEvents(t *testing.T) {
	t.Parallel()
	ticks, wrote := make(chan time.Time), make(chan struct{}, 1)
	w := &workflowRuntime{dispatchProject: "LEGION", log: quietLogger(), workerTicks: ticks,
		owedWorkerEvents: func(context.Context) { wrote <- struct{}{} }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.tickWorkerLane(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	ticks <- time.Now()
	testwait.ReceiveWithin(t, testwait.Bounded(t, 30*time.Second, time.Second), "the owed worker events written on the tick",
		"the tick did not ask the machines to write their owed worker events", wrote)
}

func TestTheWorkerEventIDLedgerOutlivesEveryOwedResult(t *testing.T) {
	t.Parallel()
	if workerEventIDsKept <= supervise.MaxOwedWorkerEventAge {
		t.Fatalf("worker_event_ids keeps an id %s, no longer than a machine keeps an owed result (%s): a retry could queue a result twice",
			workerEventIDsKept, supervise.MaxOwedWorkerEventAge)
	}
}

func TestAWakesStartReachesTheMachineWithTheWakeAsItsReason(t *testing.T) {
	t.Parallel()
	waited := time.Now().UTC().Add(-time.Hour)
	rig := newIdleRigOf(t, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.AwaitingChildren, Generation: 1,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1, ChildrenWaitedAt: &waited,
		ChildrenWait: &record.ChildrenWait{Start: phase.Implementing, Task: "implement it", Since: waited,
			Reason: "the admission pass stopped the implementer's implementing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"}})
	enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree,
		Role: claim.RoleImplementer, Generation: 1, Task: "the checks of head1 failed", WakeKind: pods.WakeChecks, WakeDetail: "head1 failed build"},
		time.Now().UTC()))
	rig.runRow(t, string(record.OutboxKindSupervise), "start")
	if pending := rig.machine.Claim().Pending; pending == nil || pending.Reason != "wake checks: head1 failed build" {
		t.Fatalf("the implementer's task = %+v, want it to carry the wake's kind and detail as its reason", pending)
	}
}

func TestAMoveBackIsTakenOnceByThePromptOfTheStartItRaised(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	w := &workflowRuntime{records: r.records, dispatchProject: "LEGION", stateRun: stateTestRun}
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1",
		Project: "LEGION", Title: "a send-back", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "A1", LastDispatchSeq: 1, HandedOver: true}
	const entry = 4
	write := func(what string, body func(context.Context, pgx.Tx) error) {
		t.Helper()
		if err := store.Transact(ctx, r.pool, body); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	write("seed the issue and its move back", func(ctx context.Context, tx pgx.Tx) error {
		seeded, err := seedIssueAt(ctx, tx, r.records, issue, phase.Implementing)
		if err != nil {
			return err
		}
		if err := record.RememberSendBack(ctx, tx, seeded, "", claim.RoleTester, phase.Testing, phase.Implementing, "tester_failed"); err != nil {
			return err
		}
		return record.BindSendBack(ctx, tx, seeded, "", claim.RoleImplementer, phase.Implementing, entry)
	})
	prompt := func(send string, delivery supervise.Delivery) workerevent.Event {
		return workerevent.Event{Kind: workerevent.Prompt, Issue: issue.Key, Role: string(claim.RoleImplementer), Session: "session-1",
			Delivery: delivery.ID, Send: send, Reason: "implementer start"}
	}
	const text = "Implement again: the tester failed the head."
	other := supervise.Delivery{ID: "delivery-3", Generation: 1, PhaseAssignment: true, PhaseAssignmentEntry: entry - 1}
	write("prompt a delivery of another entry", func(ctx context.Context, tx pgx.Tx) error {
		return w.queueWorkerPrompt(ctx, tx, prompt("delivery-3.a", other), other, text)
	})
	started := supervise.Delivery{ID: "delivery-4", Generation: 1, PhaseAssignment: true, PhaseAssignmentEntry: entry}
	for _, send := range []string{"delivery-4.a", "delivery-4.b"} {
		write("prompt "+send, func(ctx context.Context, tx pgx.Tx) error {
			return w.queueWorkerPrompt(ctx, tx, prompt(send, started), started, text)
		})
	}
	rows, err := r.pool.Query(ctx, `select payload from outbox where kind = 'worker_event' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []workerevent.Event
	for rows.Next() {
		var message record.WorkerEvent
		if err := rows.Scan(&message); err != nil {
			t.Fatal(err)
		}
		got = append(got, message.Events...)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, event := range got {
		kinds = append(kinds, event.Kind+" "+event.Send)
	}
	if want := []string{"prompt delivery-3.a", "prompt delivery-4.a", "send_back ", "prompt delivery-4.b"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("worker lane = %q, want %q: one send_back, after the first prompt of the entry the move was bound to", kinds, want)
	}
	back := got[2]
	want := workerevent.Event{Kind: workerevent.SendBack, Issue: issue.Key, Role: string(claim.RoleTester), From: string(phase.Testing),
		To: string(phase.Implementing), Reason: "tester_failed", TextSHA256: workerevent.TextDigest(text)}
	if back != want {
		t.Fatalf("send_back = %+v, want %+v", back, want)
	}
}
