package daemon

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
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

// A claim the daemon of LEGION runs of another project's issue (an operator's spawn of OTHER-5)
// publishes its launch and its prompt under that issue's project, OTHER, and its own issue's
// events under LEGION: the event store's public view keys on the message's project, so a message
// named LEGION would show a private project's issue, sessions and prompts to every reader of a
// public LEGION. Every row stays on LEGION's worker lane, which publishes a project's rows in order.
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

// A worker row the listener refuses however often it is sent ends with one ERROR line naming the
// refusal, and the project's next worker row goes out: the lane runs a project's worker rows in
// their order (record's outboxInOrder), so a refused row left to retry would hold every later
// event behind it for ever. The listener refuses the message itself (a 413 past the max payload),
// or the message bus stream refuses it (409 stream_refused: a sealed stream, a message past its
// maxima), which it does until an operator changes the stream.
func TestAWorkerEventTheListenerRefusesDoesNotHoldTheLane(t *testing.T) {
	t.Parallel()
	topic := notify.WorkerTopic("legion")
	for _, refusal := range []struct {
		name string
		err  error
	}{
		{"the listener refuses the message itself", fmt.Errorf("publish notice to %s: listener returned 413 Request Entity Too Large: %w", topic,
			notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "bus: the message is too large: nats: maximum payload exceeded"})},
		{"the message bus stream refuses the message", fmt.Errorf("publish notice to %s: listener returned 409 Conflict: %w", topic,
			notify.ErrStreamRefused{Message: streamRefusal})},
	} {
		t.Run(refusal.name, func(t *testing.T) {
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
			r.publisher.refuseWith(refusal.err)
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
			lines := loggedLines(t, r.logged.String(), `"level":"ERROR"`)
			if len(lines) != 1 || lines[0]["msg"] != "outbox worker event refused by the listener and dropped" ||
				!strings.Contains(fmt.Sprint(lines[0]["error"]), refusal.err.Error()) {
				t.Fatalf("ERROR lines = %v, want one, the worker event's refusal naming %v; log:\n%s", lines, refusal.err, r.logged.String())
			}
		})
	}
}

// A start a wake queued reaches the claim's machine with the wake's kind and detail as its
// delivery's reason (wakeReason), which the worker lane's prompt event names. The implementer holds
// no task, as it holds none while its issue waits on its children.
func TestAWakesStartReachesTheMachineWithTheWakeAsItsReason(t *testing.T) {
	t.Parallel()
	rig := newIdleRigIn(t, phase.AwaitingChildren)
	enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree,
		Role: claim.RoleImplementer, Generation: 1, Task: "the checks of head1 failed", WakeKind: pods.WakeChecks, WakeDetail: "head1 failed build"},
		time.Now().UTC()))
	rig.runRow(t, string(record.OutboxKindSupervise), "start")
	if pending := rig.machine.Claim().Pending; pending == nil || pending.Reason != "wake checks: head1 failed build" {
		t.Fatalf("the implementer's task = %+v, want it to carry the wake's kind and detail as its reason", pending)
	}
}

// A move back is taken by the prompt of the start it raised, once: the tester's fail kept on the
// implementer's task and bound to the entry its start raised is the send_back of the first prompt
// of that entry's delivery, hashed over the prompt's text, and a second send of the delivery
// records only its prompt. The delivery of a claim's own role names no role
// (supervise.Delivery.Role), so the prompt's role is the role the move was bound to; a delivery of
// another entry takes nothing.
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
