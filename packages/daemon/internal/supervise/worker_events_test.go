package supervise

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// A task's send intent is on the worker lane before its publish reaches the listener: with the
// publish held at the listener's door, the lane holds the intent alone, naming the issue, the
// role, the session, the delivery, the reason and the send. The listener's receipt is no delivery,
// so it records no result: the send reads unknown. Only the take of the card of the task's own
// message confirms the send, once, under the intent's send, session and delivery: a card of no
// message of the task confirms nothing, and the same card taken again, in its turn or after the
// task settled, confirms nothing more.
func TestATasksIntentIsRecordedBeforeItsPublishAndOnlyItsCardConfirmsIt(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	events := workerFacts(h)
	gate := h.tasks.holdPublishes()
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "the task", ID: "row-1", Generation: 7, Reason: "operator task"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the held publish", gate.entered)
	held := events()
	if len(held) != 1 || held[0].Kind != workerevent.Prompt {
		t.Fatalf("worker events while the publish is held = %+v, want the task's intent alone, recorded before the publish", held)
	}
	intent := held[0]
	if intent.Issue != "LEGION-209" || intent.Role != string(claim.RoleImplementer) || intent.Session != session ||
		intent.Delivery != "row-1" || intent.Reason != "operator task" || intent.Send == "" {
		t.Fatalf("the intent = %+v, want issue LEGION-209, role implementer, session %s, delivery row-1, the operator's reason and a send", intent, session)
	}

	gate.release <- struct{}{}
	h.settle(h.m)
	h.wantPrompts(1)
	if facts := factsOf(events(), intent.Send); !slices.Equal(facts, []string{"prompt:operator task"}) {
		t.Fatalf("facts after the listener stored the task = %v, want the intent alone: a receipt is no delivery", facts)
	}
	if r := sendReading(events(), intent.Send); r != readUnknown {
		t.Fatalf("the stored, untaken send reads %q, want %q", r, readUnknown)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamCardTaken{Claim: h.token, EventID: "event-of-another-message"})
	wantNoConfirmation(t, events(), "row-1", "a card of no message of the task")
	h.take()
	wantTaskUnsettled(h, "row-1", true, "the take of the task's card")
	wantConfirmedOnce(t, events(), intent, "the take of the task's card")
	if r := sendReading(events(), intent.Send); r != readDelivered {
		t.Fatalf("the taken send reads %q, want %q", r, readDelivered)
	}
	card := h.tasks.eventOf("row-1")
	h.must(StreamCardTaken{Claim: h.token, EventID: card})
	wantConfirmedOnce(t, events(), intent, "the same card taken again in its turn")
	h.must(StreamTurnEnd{Claim: h.token})
	wantTaskSettled(h, "row-1", "the end of the turn that took the card")
	h.must(StreamCardTaken{Claim: h.token, EventID: card})
	wantConfirmedOnce(t, events(), intent, "the settled task's card taken once more")
}

// A publish whose answer is lost after the listener stored the task is repeated under the same
// key to the same session, so the repeat is the same logical send: its intent names the first
// one's send, and the lane holds no second send of the task. An answer the publish's own deadline
// cut (context.DeadlineExceeded) records the send's result as timeout, which leaves the send
// unknown, not delivered; an answer lost to any other error records no result. The card of the
// stored message confirms that one send once, whether it is taken before the repeat's answer names
// the message or after.
func TestALostPublishAnswerRepeatsTheSameSendAndItsCardConfirmsItOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		lost      error
		timeout   bool
		cardFirst bool
	}{
		{name: "lost to an error, the card after the repeat", lost: errBoom},
		{name: "lost to an error, the card before the repeat", lost: errBoom, cardFirst: true},
		{name: "cut by the deadline, the card after the repeat", lost: fmt.Errorf("publish the task: %w", context.DeadlineExceeded), timeout: true},
		{name: "cut by the deadline, the card before the repeat", lost: fmt.Errorf("publish the task: %w", context.DeadlineExceeded), timeout: true,
			cardFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := readyHarness(t)
			events := workerFacts(h)
			h.tasks.loseNextStoredAnswer(tc.lost)
			card := publishedTask(h, "row-1")
			intents := laneEvents(events(), workerevent.Prompt, "row-1")
			if len(intents) != 1 {
				t.Fatalf("intents after the lost answer = %+v, want one", intents)
			}
			intent := intents[0]
			want := []string{"prompt:implementer start"}
			if tc.timeout {
				want = append(want, "prompt_result:timeout")
			}
			if facts := factsOf(events(), intent.Send); !slices.Equal(facts, want) {
				t.Fatalf("facts after the lost answer = %v, want %v", facts, want)
			}
			if r := sendReading(events(), intent.Send); r != readUnknown {
				t.Fatalf("the send whose answer was lost reads %q, want %q", r, readUnknown)
			}

			finish := beginUnknownPublishRepeat(h, "row-1")
			take := StreamCardTaken{Claim: h.token, EventID: card}
			if tc.cardFirst {
				if err := h.m.Handle(h.ctx, take); err != nil {
					t.Fatal(err)
				}
				wantTaskUnsettled(h, "row-1", false, "the card before its message's event id was known")
				wantNoConfirmation(t, events(), "row-1", "the card before its message's event id was known")
			}
			finish()
			if sent := h.tasks.all(); len(sent) != 2 || !sent[1].Answer.Duplicate || sent[1].DedupeKey != sent[0].DedupeKey {
				t.Fatalf("publishes %+v, want the take bound to repeat the first publish under its key", sent)
			}
			intents = laneEvents(events(), workerevent.Prompt, "row-1")
			if len(intents) != 2 || intents[1].Send != intent.Send || intents[1].Session != intent.Session {
				t.Fatalf("intents after the repeat = %+v, want the repeat to name the first send %s", intents, intent.Send)
			}
			if !tc.cardFirst {
				wantNoConfirmation(t, events(), "row-1", "the repeat's answer, with no card taken")
				h.must(take)
			}
			wantTaskUnsettled(h, "row-1", true, "the stored card and the repeat's answer")
			wantConfirmedOnce(t, events(), intent, "the stored card and the repeat's answer")
			if r := sendReading(events(), intent.Send); r != readDelivered {
				t.Fatalf("the send whose card was taken reads %q, want %q: %v", r, readDelivered, factsOf(events(), intent.Send))
			}
			h.must(StreamAnswered{Claim: h.token, Generation: h.generation(), Model: "test/model", StopReason: "stop"})
			h.must(StreamTurnEnd{Claim: h.token})
			wantTaskSettled(h, "row-1", "the end of the turn that took the stored card")
			wantConfirmedOnce(t, events(), intent, "the end of the turn that took the stored card")
		})
	}
}

func beginUnknownPublishRepeat(h *harness, delivery string) func() {
	h.t.Helper()
	gate := h.tasks.holdPublishes()
	release := sync.OnceFunc(func() { gate.release <- struct{}{} })
	h.t.Cleanup(release)
	h.clock.Advance(testRPC)
	if got := waitFor(h.t, "the same-key publish after the take bound", gate.entered); got != delivery {
		h.t.Fatalf("repeated delivery %q, want %q", got, delivery)
	}
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		h.t.Fatal(err)
	}
	return func() {
		release()
		h.settle(h.m)
	}
}

// A phase assignment's intent goes to the lane with its send_back, in one write (Deps.WorkerPrompt),
// over the exact text the publish then carries, and before the publish; a task of no phase
// assignment records its intent alone (Deps.WorkerEvent).
func TestAPhaseAssignmentsIntentGoesWithItsSendBackOverThePublishedText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		deliver      RequestDeliver
		reason       string
		withSendBack bool
	}{
		{name: "a phase assignment", deliver: RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "row-1", Phase: phase.Implementing,
			Generation: 7, Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4}, reason: "implementing phase task", withSendBack: true},
		{name: "an operator's task", deliver: RequestDeliver{Claim: testToken, Task: "the task", ID: "row-1", Generation: 7, Reason: "operator task"},
			reason: "operator task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := readyHarness(t)
			type promptWrite struct {
				event     workerevent.Event
				delivery  string
				text      string
				published int
			}
			var mu sync.Mutex
			var alone []workerevent.Event
			var withSendBack []promptWrite
			h.settle(h.m)
			h.m.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
				mu.Lock()
				defer mu.Unlock()
				alone = append(alone, event)
				return nil
			}
			h.m.deps.WorkerPrompt = func(_ context.Context, event workerevent.Event, d Delivery, text string) error {
				published := len(h.tasks.all())
				mu.Lock()
				defer mu.Unlock()
				withSendBack = append(withSendBack, promptWrite{event: event, delivery: d.ID, text: text, published: published})
				return nil
			}

			h.must(tc.deliver)
			sent := h.tasks.all()
			if len(sent) != 1 {
				t.Fatalf("publishes %+v, want the task once", sent)
			}
			mu.Lock()
			defer mu.Unlock()
			intents := laneEvents(alone, workerevent.Prompt, "row-1")
			if !tc.withSendBack {
				if len(withSendBack) != 0 || len(intents) != 1 || intents[0].Reason != tc.reason {
					t.Fatalf("intents alone %+v, with a send_back %+v; want the intent alone, reason %q", intents, withSendBack, tc.reason)
				}
				return
			}
			if len(intents) != 0 || len(withSendBack) != 1 {
				t.Fatalf("intents alone %+v, with a send_back %+v; want the intent with its send_back alone", intents, withSendBack)
			}
			w := withSendBack[0]
			if w.event.Kind != workerevent.Prompt || w.event.Delivery != "row-1" || w.delivery != "row-1" || w.event.Reason != tc.reason || w.event.Send == "" {
				t.Fatalf("the intent written with its send_back = %+v of delivery %s, want row-1's intent, reason %q", w.event, w.delivery, tc.reason)
			}
			if w.text != sent[0].Message {
				t.Fatalf("the send_back was hashed over %q, want the text the publish carried, %q", w.text, sent[0].Message)
			}
			if w.published != 0 {
				t.Fatalf("the intent was written with %d publishes made, want it written before the publish", w.published)
			}
		})
	}
}

// The send a daemon recorded before its restart is the send the restarted daemon confirms: the
// send names the session and the publication key, both of which the claim keeps, so the card the
// shim's backlog replays to the new machine confirms the earlier daemon's send, and the restart
// records no second intent.
func TestAConfirmationAfterARestartNamesTheEarlierDaemonsSend(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	events := workerFacts(h)
	card := publishedTask(h, "row-1")
	intents := laneEvents(events(), workerevent.Prompt, "row-1")
	if len(intents) != 1 {
		t.Fatalf("intents before the restart = %+v, want one", intents)
	}

	h.restart()
	h.connect()
	h.observe(runtime.Alive)
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamCardTaken{Claim: h.token, EventID: card})
	wantTaskUnsettled(h, "row-1", true, "the replayed card")
	wantConfirmedOnce(t, events(), intents[0], "the replayed card")
	if got := laneEvents(events(), workerevent.Prompt, "row-1"); len(got) != 1 {
		t.Fatalf("intents after the restart = %+v, want the earlier daemon's alone: its publication stands", got)
	}
}

func TestATaskCardReadAtShutdownStillSettlesAfterRestart(t *testing.T) {
	t.Parallel()
	for _, working := range []bool{false, true} {
		name := "the card opens the turn"
		if working {
			name = "a turn is already open"
		}
		t.Run(name, func(t *testing.T) {
			h := readyHarness(t)
			events := workerFacts(h)
			appendFact := h.deps.WorkerEvent
			h.m.deps.WorkerEvent = func(ctx context.Context, event workerevent.Event) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				return appendFact(ctx, event)
			}
			card := publishedTask(h, "row-1")
			intents := laneEvents(events(), workerevent.Prompt, "row-1")
			if len(intents) != 1 {
				t.Fatalf("published task intents = %+v, want one", intents)
			}
			if working {
				h.must(StreamTurnStart{Claim: h.token})
			}
			h.stopIn("PutClaim")
			h.shutdown()
			if err := h.m.Handle(h.ctx, StreamCardTaken{Claim: h.token, EventID: card}); err != nil {
				t.Fatalf("the card read before shutdown did not persist its take: %v", err)
			}
			saved := h.store.load(h.token)
			if saved.State != StateWorking || saved.Pending == nil || saved.Pending.EventID != card || saved.Pending.ConfirmedAt.IsZero() {
				t.Fatalf("stored claim after the take = %s, delivery %+v; want the working claim and its confirmed card %q", saved.State, saved.Pending, card)
			}
			wantConfirmedOnce(t, events(), intents[0], "the card read before shutdown")

			h.ctx, h.cancel = context.WithCancel(t.Context())
			t.Cleanup(h.cancel)
			h.restart()
			h.conn.SetStreaming(true)
			h.connect()
			h.observe(runtime.Alive)
			wantTaskUnsettled(h, "row-1", true, "the restarted claim, with no card replay")
			h.must(StreamAnswered{Claim: h.token, StopReason: "stop", Generation: h.generation()})
			h.conn.SetStreaming(false)
			h.must(StreamTurnEnd{Claim: h.token})
			wantTaskSettled(h, "row-1", "the original turn's terminal end after restart")
			h.wantBudgets(Budgets{})
			h.wantPrompts(1)
			wantConfirmedOnce(t, events(), intents[0], "the settled turn after restart")
		})
	}
}

// Every task names why the daemon sends it: the cause its delivery holds, in this order, the
func TestPromptReasonNamesWhyEachTaskIsSent(t *testing.T) {
	implementing := Delivery{Phase: phase.Implementing}
	for _, tc := range []struct {
		name string
		d    Delivery
		role claim.Role
		want string
	}{
		{"a wake's reason", Delivery{Reason: "wake checks: head1 failed build"}, claim.RoleImplementer, "wake checks: head1 failed build"},
		{"a relaunch", Delivery{ID: relaunchTaskID()}, claim.RoleImplementer, "relaunch after process end"},
		{"a retro's wake", Delivery{ID: RetroWakeTaskID("outbox:7")}, claim.RoleArchitect, "retro finding"},
		{"a wait's time", Delivery{WaitID: "wait-3"}, claim.RoleImplementer, "wait due: wait-3"},
		{"a released pod's wake for a wait's time", Delivery{Reason: "wake wait_time: wait-3", WaitID: "wait-3"}, claim.RoleImplementer,
			"wake wait_time: wait-3"},
		{"a wait's task sent again", Delivery{WaitID: "wait-3", Prompted: true}, claim.RoleImplementer, "retry of wait due: wait-3"},
		{"news alone", Delivery{NewsOnly: true, Phase: phase.Implementing}, claim.RoleImplementer, "approved design news"},
		{"a person's answer", Delivery{Resume: []byte(`{}`)}, claim.RoleArchitect, "answer to a person's decision"},
		{"a production check's look", Delivery{CheckLook: CheckLook{Look: 2}}, claim.RoleTester, "production check"},
		{"a retro", Delivery{RetroRun: 3}, claim.RoleImplementer, "retro"},
		{"a phase", implementing, claim.RoleImplementer, "implementing phase task"},
		{"the tree's start of its architect", Delivery{}, claim.RoleArchitect, "architect start"},
		{"a role's start", Delivery{}, claim.RoleImplementer, "implementer start"},
		{"a reason before a phase", Delivery{Reason: "operator task", Phase: phase.Implementing}, claim.RoleImplementer, "operator task"},
		{"a provider-error retry", Delivery{Phase: phase.Implementing, ProviderErrorRetries: 1, Interrupted: true, Prompted: true},
			claim.RoleImplementer, "provider-error retry of implementing phase task"},
		{"an interrupted task", Delivery{Phase: phase.Implementing, Interrupted: true, Prompted: true}, claim.RoleImplementer,
			"interrupted implementing phase task"},
		{"a task sent again", Delivery{Phase: phase.Implementing, Prompted: true}, claim.RoleImplementer, "retry of implementing phase task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.d.promptReason(tc.role); got != tc.want {
				t.Fatalf("promptReason = %q, want %q", got, tc.want)
			}
		})
	}
}

type storedResult struct {
	send     string
	facts    []string
	attempts int
	joined   []int
	ids      []string
}

func storedTimeoutResults(t *testing.T, failures int, failure error, joins bool) (storedResult, *harness) {
	t.Helper()
	h := readyHarness(t)
	var mu sync.Mutex
	var stored []workerevent.Event
	var got storedResult
	h.m.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		mu.Lock()
		defer mu.Unlock()
		switch event.Kind {
		case workerevent.Prompt:
			got.send = event.Send
		case workerevent.PromptResult:
			got.attempts++
			got.ids = append(got.ids, event.ID)
			if got.attempts <= failures {
				return failure
			}
		}
		stored = append(stored, event)
		return nil
	}
	if joins {
		h.m.deps.WorkerEventsWith = func(ctx context.Context, events []workerevent.Event, write func(context.Context) error) error {
			if err := write(ctx); err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			n := h.store.load(h.token).Pending.SendFailures
			for _, event := range events {
				got.ids = append(got.ids, event.ID)
				stored = append(stored, event)
				got.joined = append(got.joined, n)
			}
			return nil
		}
	}
	h.tasks.loseNextStoredAnswer(context.DeadlineExceeded)
	publishedTask(h, "row-1")
	h.must(StreamAnswered{Claim: h.token, Model: "test/model", Generation: h.generation()})
	mu.Lock()
	defer mu.Unlock()
	got.facts = factsOf(stored, got.send)
	return got, h
}

func TestAPublishTimeoutResultTheStoreDidNotTakeIsStoredOnceItRecovers(t *testing.T) {
	outage := &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
	for _, tc := range []struct {
		name     string
		failures int
		joins    bool
		attempts int
		joined   []int
	}{
		{name: "a result the store took is not written again", attempts: 1},
		{name: "one failed write is written again after the publish's outcome", failures: 1, attempts: 2},
		{name: "two failed writes are written again after the next decision", failures: 2, attempts: 3},
		{name: "one failed write is written with the failed publish's delivery write", failures: 1, joins: true, attempts: 1, joined: []int{1}},
		{name: "a result the store took is not carried by a delivery write", joins: true, attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := storedTimeoutResults(t, tc.failures, outage, tc.joins)
			want := []string{"prompt:implementer start", "prompt_result:timeout"}
			if got.send == "" || !slices.Equal(got.facts, want) {
				t.Fatalf("stored facts of send %q = %v, want %v for the timed-out send", got.send, got.facts, want)
			}
			if got.attempts != tc.attempts || !slices.Equal(got.joined, tc.joined) {
				t.Fatalf("result writes alone = %d, joined with publish failure counts %v; want %d and %v", got.attempts, got.joined, tc.attempts, tc.joined)
			}
			id := workerevent.PromptResult + ":" + got.send
			if want := slices.Repeat([]string{id}, tc.attempts+len(tc.joined)); !slices.Equal(got.ids, want) {
				t.Fatalf("the result's writes carried ids %v, want %v", got.ids, want)
			}
		})
	}
}

func TestAPublishTimeoutResultTheStoreRefusedIsDroppedNamingItsSend(t *testing.T) {
	got, h := storedTimeoutResults(t, 2, &pgconn.PgError{Code: "23514", Message: "the outbox row breaks a check"}, true)
	if want := []string{"prompt:implementer start"}; !slices.Equal(got.facts, want) || got.attempts != 1 || len(got.joined) != 0 {
		t.Fatalf("stored facts of the send = %v after %d result writes and joined %v, want %v after one write", got.facts, got.attempts, got.joined, want)
	}
	lines := h.records.of(droppedWorkerEventLine)
	if len(lines) != 1 {
		t.Fatalf("the dropped result is logged %d times, want once; log:\n%s", len(lines), h.logs.String())
	}
	if send, _ := lines[0].attr("send"); send.String() != got.send || lines[0].level != slog.LevelError {
		t.Fatalf("the drop is logged at %s naming send %s, want at %s naming %s", lines[0].level, send, slog.LevelError, got.send)
	}
}

func TestAnOwedPublishTimeoutResultIsStoredOnlyAfterItsOwnOutcome(t *testing.T) {
	outage := &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
	for _, joins := range []bool{false, true} {
		t.Run(fmt.Sprintf("joined writes %t", joins), func(t *testing.T) {
			h := readyHarness(t)
			var attempts int
			var failures []int
			record := func(_ context.Context, event workerevent.Event) error {
				if event.Kind != workerevent.PromptResult {
					return nil
				}
				attempts++
				if attempts == 1 {
					h.store.fail("PutDelivery", outage)
					return outage
				}
				failures = append(failures, h.store.load(h.token).Pending.SendFailures)
				return nil
			}
			h.m.deps.WorkerEvent = record
			if joins {
				h.m.deps.WorkerEventsWith = func(ctx context.Context, events []workerevent.Event, write func(context.Context) error) error {
					if err := write(ctx); err != nil {
						return err
					}
					for _, event := range events {
						if err := record(ctx, event); err != nil {
							return err
						}
					}
					return nil
				}
			}
			h.tasks.loseNextStoredAnswer(context.DeadlineExceeded)
			publishedTask(h, "row-1")
			h.m.WriteOwedWorkerEvents(h.ctx)
			if p := h.store.load(h.token).Pending; p.SendFailures != 0 || attempts != 1 {
				t.Fatalf("stored delivery has %d publish failures and the result was tried %d times; want no stored failure and no result retry while the outcome write is owed", p.SendFailures, attempts)
			}
			h.store.fail("PutDelivery", nil)
			h.must(StreamAnswered{Claim: h.token, Model: "test/model", Generation: h.generation()})
			h.m.WriteOwedWorkerEvents(h.ctx)
			if !slices.Equal(failures, []int{1}) {
				t.Fatalf("publish failures stored at each result retry = %v, want one retry with the outcome in the row", failures)
			}
		})
	}
}

func TestAnOwedPublishTimeoutResultDoesNotJoinAnEarlierClaimRepair(t *testing.T) {
	h := readyHarness(t)
	outage := &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
	var earlierErr error
	var attempts int
	var joined []int
	h.m.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		if event.Kind != workerevent.PromptResult {
			return nil
		}
		attempts++
		if attempts > 1 {
			return nil
		}
		h.store.fail("PutClaim", outage)
		earlierErr = h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
		h.store.fail("PutClaim", nil)
		return outage
	}
	h.m.deps.WorkerEventsWith = func(ctx context.Context, events []workerevent.Event, write func(context.Context) error) error {
		if err := write(ctx); err != nil {
			return err
		}
		for range events {
			joined = append(joined, h.store.load(h.token).Pending.SendFailures)
		}
		return nil
	}
	h.tasks.loseNextStoredAnswer(context.DeadlineExceeded)
	publishedTask(h, "row-1")
	if earlierErr == nil || len(h.records.of(repairedWriteLine)) != 1 {
		t.Fatalf("the earlier decision returned %v; want a failed claim write followed by its repair; log:\n%s", earlierErr, h.logs.String())
	}
	if attempts != 1 || !slices.Equal(joined, []int{1}) {
		t.Fatalf("result writes alone = %d, joined with publish failure counts %v; want one initial write and one retry with the outcome, not with the earlier repair", attempts, joined)
	}
}

func TestAnOwedPublishTimeoutResultSurvivesAClaimRebuild(t *testing.T) {
	h := readyHarness(t)
	var attempts []string
	h.m.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		if event.Kind != workerevent.PromptResult {
			return nil
		}
		attempts = append(attempts, event.ID)
		if len(attempts) == 1 {
			h.store.fail("PutDelivery", &pgconn.PgError{Code: "23514", Message: "refuse the delivery row"})
			return &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
		}
		return nil
	}
	h.m.deps.WorkerEventsWith = func(ctx context.Context, events []workerevent.Event, write func(context.Context) error) error {
		if err := write(ctx); err != nil {
			return err
		}
		for _, event := range events {
			if err := h.m.deps.WorkerEvent(ctx, event); err != nil {
				return err
			}
		}
		return nil
	}
	h.tasks.loseNextStoredAnswer(context.DeadlineExceeded)
	publishedTask(h, "row-1")
	if len(h.records.of(RereadLine)) != 1 || len(attempts) != 1 || attempts[0] == "" {
		t.Fatalf("result attempts %v; want one failed write with an id and one rebuild; log:\n%s", attempts, h.logs.String())
	}
	h.store.fail("PutDelivery", nil)
	h.m.WriteOwedWorkerEvents(h.ctx)
	h.m.WriteOwedWorkerEvents(h.ctx)
	if !slices.Equal(attempts, []string{attempts[0], attempts[0]}) {
		t.Fatalf("result attempts after the rebuild = %v, want one retry under the original id", attempts)
	}
}

// A daemon that dies while a task's publish is on its way leaves the task's intent on the lane and
// nothing else: the intent was written, durably, before the publish began, and no result was
// recorded, so the send reads unknown.
func TestCrashDuringPublishLeavesOutcomeUnknown(t *testing.T) {
	if path := os.Getenv("WORKER_PROMPT_CRASH_EVENTS"); path != "" {
		h := newBareHarness(t)
		h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
			raw, err := json.Marshal(event)
			if err != nil {
				return err
			}
			f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer f.Close()
			if _, err = f.Write(append(raw, '\n')); err != nil {
				return err
			}
			return f.Sync()
		}
		c := queuedClaim()
		if err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(c)
		h.reach(StateReady)
		gate := h.tasks.holdPublishes()
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "the task"}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the held publish", gate.entered)
		fmt.Println("PUBLISH_BLOCKED")
		select {}
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	ctx, cancel := context.WithTimeout(context.Background(), helperWait(t))
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCrashDuringPublishLeavesOutcomeUnknown$")
	cmd.Env = append(os.Environ(), "WORKER_PROMPT_CRASH_EVENTS="+path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if scanner.Text() == "PUBLISH_BLOCKED" {
				ready <- scanner.Text()
				return
			}
		}
		close(ready)
	}()
	if waitFor(t, "child blocked in its publish", ready) != "PUBLISH_BLOCKED" {
		t.Fatal("child exited before the publish blocked")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var event workerevent.Event
	if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &event) != nil || event.Kind != workerevent.Prompt {
		t.Fatalf("events after child crash = %q, want one intent without a result", raw)
	}
	if r := sendReading([]workerevent.Event{event}, event.Send); r != readUnknown {
		t.Fatalf("the intent the crash left reads %q, want %q", r, readUnknown)
	}
}

type imageRuntime struct {
	*fake.Runtime
	images map[string]string
}

func (r imageRuntime) WorkerImageReference(issue string) (string, bool) {
	image, found := r.images[issue]
	return image, found
}

func TestRegistrationKeepsThePodsWorkerImageAndTakesAnUnreadOne(t *testing.T) {
	for _, tc := range []struct {
		name   string
		images map[string]string
		want   string
	}{
		{"read", map[string]string{"LEGION-209": "worker:v1"}, "worker:v1"},
		{"unread", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.WorkerEvent = func(context.Context, workerevent.Event) error { return nil }
			h.deps.Runtime = imageRuntime{Runtime: h.rt, images: tc.images}
			c := queuedClaim()
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.launch()
			h.connect()
			h.register()
			if got := h.store.load(h.token).SessionRun.WorkerImage; got != tc.want {
				t.Fatalf("the registered launch's image = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLaunchMetadataSurvivesDaemonRestartBeforeRegistration(t *testing.T) {
	h := newBareHarness(t)
	h.deps.WorkerEvent = func(context.Context, workerevent.Event) error { return nil }
	h.deps.WorkerRelease = "v1"
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.launch()
	h.restart()
	h.connect()
	h.register()
	stored := h.store.load(h.token)
	if stored.SessionRun.WorkerRelease != "v1" || stored.SessionRun.WorkerModel != "@default" {
		t.Fatalf("registered launch metadata = %+v", stored.SessionRun)
	}
}

func workerFacts(h *harness) func() []workerevent.Event {
	var mu sync.Mutex
	var events []workerevent.Event
	h.deps.WorkerEvent = func(_ context.Context, event workerevent.Event) error {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
		return nil
	}
	if h.m != nil {
		h.settle(h.m)
		h.m.deps.WorkerEvent = h.deps.WorkerEvent
	}
	return func() []workerevent.Event {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(events)
	}
}

// queueClaimWorker reads Claim.SessionRun.WorkerModel); its task's intent names the plan role and
// a reason, as every intent does, and the take of its card confirms that send under that role.
func TestAPlanDefinedRolesLaunchKeepsItsModelAndItsPromptsNameAReason(t *testing.T) {
	const planned claim.Role = "code-checker"
	h := newBareHarness(t)
	events := workerFacts(h)
	h.deps.WorkerRelease = "v1"
	h.token = claim.Token("legion-legion-legion-209-" + planned)
	h.specs.runsPlanRole("claude-opus-4-5")
	c := queuedClaim()
	c.Token, c.Role = h.token, planned
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	if run := h.claim().SessionRun; run.WorkerModel != "claude-opus-4-5" || run.WorkerRelease != "v1" {
		t.Fatalf("the launch kept %+v, want the plan's model claude-opus-4-5 and the daemon's release", run)
	}
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Reason: "operator task"})
	h.wantPrompts(1)
	intents := laneEvents(events(), workerevent.Prompt, h.pending().ID)
	if len(intents) != 1 {
		t.Fatalf("intents of the plan-defined role's task = %+v, want one", intents)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	got := events()
	for _, event := range got {
		if event.Role != string(planned) {
			t.Fatalf("worker event %+v names a role other than the plan's %s", event, planned)
		}
	}
	if facts, want := factsOf(got, intents[0].Send), []string{"prompt:operator task", "prompt_confirmed:"}; !slices.Equal(facts, want) {
		t.Fatalf("facts of the plan-defined role's send = %v, want %v", facts, want)
	}
}

func laneEvents(events []workerevent.Event, kind, delivery string) []workerevent.Event {
	var got []workerevent.Event
	for _, event := range events {
		if event.Kind == kind && event.Delivery == delivery {
			got = append(got, event)
		}
	}
	return got
}

func wantConfirmedOnce(t *testing.T, events []workerevent.Event, intent workerevent.Event, after string) {
	t.Helper()
	confirmed := laneEvents(events, workerevent.PromptConfirmed, intent.Delivery)
	if len(confirmed) != 1 {
		t.Fatalf("after %s the lane holds the confirmations %+v of %s, want one", after, confirmed, intent.Delivery)
	}
	if c := confirmed[0]; c.Send != intent.Send || c.Session != intent.Session || c.Issue != intent.Issue || c.Role != intent.Role {
		t.Fatalf("after %s the confirmation is %+v, want the intent's send %s of session %s", after, c, intent.Send, intent.Session)
	}
}

func wantNoConfirmation(t *testing.T, events []workerevent.Event, delivery, after string) {
	t.Helper()
	if confirmed := laneEvents(events, workerevent.PromptConfirmed, delivery); len(confirmed) != 0 {
		t.Fatalf("after %s the lane holds the confirmations %+v of %s, want none", after, confirmed, delivery)
	}
}

func factsOf(events []workerevent.Event, send string) []string {
	var facts []string
	for _, event := range events {
		if event.Send == send {
			facts = append(facts, event.Kind+":"+event.Reason+event.Outcome)
		}
	}
	return facts
}

const (
	readDelivered    = "delivered"
	readNotDelivered = "not delivered"
	readUnknown      = "unknown"
)

func sendReading(events []workerevent.Event, send string) string {
	var took, refused bool
	for _, fact := range factsOf(events, send) {
		switch {
		case fact == "prompt_result:sent", fact == "prompt_confirmed:":
			took = true
		case fact == "prompt_result:timeout", fact == "prompt_result:closed", strings.HasPrefix(fact, "prompt:"):
		case strings.HasPrefix(fact, "prompt_result:"), strings.HasPrefix(fact, "prompt_refused:"):
			refused = true
		}
	}
	switch {
	case refused:
		return readNotDelivered
	case took:
		return readDelivered
	}
	return readUnknown
}
