package supervise

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// taskPublish is one task the daemon published to a claim's role topic over Envoy.
type taskPublish struct {
	Topic     string
	Message   string
	Payload   map[string]any
	DedupeKey string
	Deadline  time.Time
	// EventID is the event id of the message the publish stored, "" for a repeat or a refusal.
	EventID string
	// Answer is what the publisher answered, zero if no usable answer reached the caller.
	Answer notify.Stored
}

// taskPublisher stands in for the Envoy listener's publish route (notify.HTTPPublisher.PublishStored):
// it records each publish and answers what the listener stores, for the harness's session unless
// answer says otherwise. A first publish of a key to a holder stores a message under a fresh event
// id; a repeat of that key to that holder stores nothing and answers with the stored message's
// event id and the repeat mark (notify.Stored.Duplicate).
type taskPublisher struct {
	mu        sync.Mutex
	publishes []taskPublish
	answer    func(taskPublish) (string, error)
	// gate holds every publish at the door until the test lets it through, nil for none
	// (holdPublishes).
	gate *publishGate
	// stored is the event id of the message stored under each key for each holder.
	stored map[string]string
	minted int
	// next is the event id the next stored message takes, "" for a minted one (storeNextAs).
	next       string
	loseAnswer error
}

func (p *taskPublisher) PublishStored(ctx context.Context, topic, message string, payload any, dedupeKey string) (notify.Stored, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return notify.Stored{}, err
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return notify.Stored{}, err
	}
	published := taskPublish{Topic: topic, Message: message, Payload: fields, DedupeKey: dedupeKey}
	published.Deadline, _ = ctx.Deadline()
	p.mu.Lock()
	gate := p.gate
	p.mu.Unlock()
	if gate != nil {
		id, _ := fields["delivery_id"].(string)
		gate.entered <- id
		select {
		case <-gate.release:
		case <-ctx.Done():
			return notify.Stored{}, ctx.Err()
		}
	}
	p.mu.Lock()
	at := len(p.publishes)
	p.publishes = append(p.publishes, published)
	answer := p.answer
	p.mu.Unlock()
	holder := session
	if answer != nil {
		if holder, err = answer(published); err != nil {
			return notify.Stored{}, err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stored == nil {
		p.stored = map[string]string{}
	}
	last := &p.publishes[at]
	key := holder + "\x00" + dedupeKey
	if event, repeat := p.stored[key]; repeat {
		last.Answer = notify.Stored{Holder: holder, EventID: event, Duplicate: true}
		return last.Answer, nil
	}
	p.minted++
	event := fmt.Sprintf("event-%d", p.minted)
	if p.next != "" {
		event, p.next = p.next, ""
	}
	p.stored[key], last.EventID = event, event
	if p.loseAnswer != nil {
		err := p.loseAnswer
		p.loseAnswer = nil
		return notify.Stored{}, err
	}
	last.Answer = notify.Stored{Holder: holder, EventID: event}
	return last.Answer, nil
}

func (p *taskPublisher) all() []taskPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]taskPublish(nil), p.publishes...)
}

func (p *taskPublisher) answerWith(answer func(taskPublish) (string, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answer = answer
}

func (p *taskPublisher) loseNextStoredAnswer(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loseAnswer = err
}

// storeNextAs makes event the event id of the next message the publisher stores, so a test can
// write the card of a message before the publish that stores it has answered.
func (p *taskPublisher) storeNextAs(event string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next = event
}

// eventOf is the event id of the newest message stored for delivery, "" where none is.
func (p *taskPublisher) eventOf(delivery string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := len(p.publishes) - 1; i >= 0; i-- {
		if got := p.publishes[i]; got.Payload["delivery_id"] == delivery && got.EventID != "" {
			return got.EventID
		}
	}
	return ""
}

var _ notify.TaskPublisher = (*taskPublisher)(nil)

// publishGate holds each publish at the door until the test lets it through (release), and says
// which delivery reached the door (entered), so a test can land a stream event while a send is in
// flight.
type publishGate struct {
	entered chan string
	release chan struct{}
}

// holdPublishes gates every later publish (publishGate).
func (p *taskPublisher) holdPublishes() *publishGate {
	gate := &publishGate{entered: make(chan string, 8), release: make(chan struct{}, 8)}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gate = gate
	return gate
}

// handedTask is one publish of a task to the claim's role, whatever the listener answered.
type handedTask struct {
	DeliveryID, Message string
}

func (h *harness) tasksSent() []handedTask {
	var sent []handedTask
	for _, published := range h.tasks.all() {
		id, _ := published.Payload["delivery_id"].(string)
		sent = append(sent, handedTask{DeliveryID: id, Message: published.Message})
	}
	return sent
}

// A task queued while the agent is in a turn of an older task goes to the agent in that turn:
// nothing in the daemon holds it for the turn's end. The agent takes it at its next step, so its
// text names the delivery it replaces, which tells the agent to drop the older task rather than
// finish it first or mix the two. The older task's turn ending is no take of the newer one.
func TestATaskQueuedMidTurnReachesTheAgentInThatTurnAndNamesTheTaskItReplaces(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	older := h.pending()
	if older.ConfirmedAt.IsZero() {
		t.Fatalf("the pending delivery at working is %+v, want the task this turn took", older)
	}
	before := len(h.tasksSent())

	h.must(RequestDeliver{Claim: testToken, Task: "the newer phase start", ID: "row-2", Generation: 8})

	sent := h.tasksSent()
	if len(sent) != before+1 || sent[len(sent)-1].DeliveryID != "row-2" {
		t.Fatalf("tasks sent %+v while the older task's turn runs, want the newer task sent in it: no hold waits for the turn's end", sent)
	}
	if !strings.Contains(sent[len(sent)-1].Message, older.ID) {
		t.Fatalf("the newer task's text does not name the delivery %q it replaces", older.ID)
	}
	published := h.tasks.all()
	if replaces, _ := published[len(published)-1].Payload["replaces"].(string); replaces != older.ID {
		t.Fatalf("the newer task's payload names %q as the delivery it replaces, want %q", replaces, older.ID)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.pending(); p.ID != "row-2" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v after the older task's turn ended with no take of the newer one, want row-2 untaken", p)
	}
	if again := h.tasksSent(); len(again) != len(sent) {
		t.Fatalf("tasks sent %+v at the older turn's end, want none again: the newer task is out already", again)
	}
}

// Another role's turn holds nothing of a role's task: the tester's phase task goes while the
// implementer of its issue is in a turn in the working copy they share, and the send changes no
// working copy: it asks neither claim's runtime for anything.
func TestAPhaseTaskGoesWhileAnotherRoleOfItsIssueIsInATurn(t *testing.T) {
	t.Parallel()
	implementer, tester := twoClaimsOfOneIssue(t)
	implementer.must(RequestDeliver{Claim: testToken, Task: "implement the task", Phase: phase.Implementing, Generation: 5})
	implementer.take()
	implementer.must(StreamTurnStart{Claim: testToken})
	implementer.wantState(StateWorking)
	implementerAsked, testerAsked := len(implementer.rt.Methods()), len(tester.rt.Methods())

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the task", Phase: phase.Testing, Generation: 5})

	if sent := tester.tasksSent(); len(sent) != 1 || sent[0].Message != "test the task" {
		t.Fatalf("the tester was sent %+v while the implementer's turn ran, want its task", sent)
	}
	if asked := tester.rt.Methods()[testerAsked:]; len(asked) != 0 {
		t.Fatalf("the tester's send asked its runtime %v, want nothing: no working copy changes", asked)
	}
	if asked := implementer.rt.Methods()[implementerAsked:]; len(asked) != 0 {
		t.Fatalf("the tester's send asked the implementer's runtime %v, want nothing: no working copy changes", asked)
	}
}

// The daemon publishes a task to the claim's role topic with the delivery id as the dedupe key.
// Publication is not the take: the listener's 200 says only that the message is on the holder's
// subject, and a turn of the agent's own is not the task's. A task with no take within the bound
// is charged as a missed turn and published again under the same key, which the listener and the
// stream drop as a repeat of one message, so a session that has not shown it yet is shown it once.
// A publish no live session holds is charged nothing. Every publish carries the delivery id; the
// key stays the delivery id until a bound runs out after a publish answered as a repeat, which
// means the holder took a card whose take never reached the daemon: the task then goes under a key
// of its own, as the same task again.
func TestATaskIsPublishedToItsClaimsRoleUnderItsDeliveryIDAndPublicationIsNoTake(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "row-1", Generation: 7})

	published := h.tasks.all()
	if len(published) != 1 {
		t.Fatalf("published %+v, want the task once over Envoy", published)
	}
	first := published[0]
	if first.Topic != notify.RoleTopicPrefix+string(testToken) || first.DedupeKey != "row-1" {
		t.Fatalf("published to %q under key %q, want the claim's role topic under the delivery id", first.Topic, first.DedupeKey)
	}
	if first.Payload["delivery_id"] != "row-1" || first.Payload["claim"] != string(testToken) || first.Payload["generation"] != float64(h.generation()) {
		t.Fatalf("payload %v, want the delivery id, the claim and its generation", first.Payload)
	}
	// The listener keeps a message's text only as its one-line summary where a payload is given, so
	// the card shows the task whole only from the payload.
	if first.Payload["task"] != first.Message || first.Message == "" {
		t.Fatalf("payload task %q, want the task's whole text %q", first.Payload["task"], first.Message)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if p := h.pending(); p.ID != "row-1" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v after a turn of the agent's own, want row-1 untaken: publication is no take", p)
	}

	h.advance(testRPC)

	again := h.tasks.all()
	if len(again) != 2 || again[1].DedupeKey != "row-1" || again[1].Payload["delivery_id"] != "row-1" {
		t.Fatalf("published %+v once the bound passed with no take, want the task again under the same key", again)
	}
	if got := h.budgets(); got != (Budgets{PromptFailures: 1}) {
		t.Fatalf("budgets %+v once the bound passed with no take, want it charged as a missed turn", got)
	}

	// The next bound passes too, and its publish meets no live holder: the bound is charged, and
	// the publish no session holds is not.
	h.tasks.answerWith(func(taskPublish) (string, error) { return "", notify.ErrNoHolder })
	h.advance(testRPC)
	if got := h.budgets(); got != (Budgets{PromptFailures: 2}) {
		t.Fatalf("budgets %+v after the second bound and a publish no session held, want the bound alone charged", got)
	}
	h.tasks.answerWith(nil)
	h.observe(runtime.Alive)

	// The second publish was a repeat of the first, which stored nothing for the holder: the bound
	// that ran out after it gives the task a key of its own, named for the event id that repeat
	// was answered with, and the card says it is the same task again. The delivery id stays on
	// every publish.
	last := h.tasks.all()
	if len(last) < 4 {
		t.Fatalf("published %+v, want the task again after a publish no live session held", last)
	}
	if !last[1].Answer.Duplicate || last[1].Answer.EventID == "" {
		t.Fatalf("the second publish was answered %+v, want a repeat naming an event id", last[1].Answer)
	}
	renewed := "row-1.again." + last[1].Answer.EventID
	for i, p := range last {
		if p.Payload["delivery_id"] != "row-1" {
			t.Fatalf("publish %d carried delivery id %v, want row-1 on every publish", i, p.Payload["delivery_id"])
		}
		want := renewed
		if i < 2 {
			want = "row-1"
		}
		if p.DedupeKey != want {
			t.Fatalf("publish %d went under %q, want %q: the delivery id until a bound runs out after a repeat (%+v)", i, p.DedupeKey, want, last)
		}
	}
	if last[len(last)-1].Message == first.Message {
		t.Fatalf("the task under its own key carried the first card's text, want it to say it is the same task again")
	}
	if p := h.pending(); p.ID != "row-1" || !p.ConfirmedAt.IsZero() || !p.Again || h.budgets() != (Budgets{PromptFailures: 2}) {
		t.Fatalf("pending %+v, budgets %+v: want row-1 still owed and sent again, and nothing charged for the publish no session held", p, h.budgets())
	}
}

func TestTaskPublishRetriesUnchargedHolderRefusalsBeforeTheSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.tasks.answerWith(func(taskPublish) (string, error) { return "", notify.ErrNoHolder })
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1", Generation: 7})
	h.wantPrompts(1)

	h.tasks.answerWith(func(taskPublish) (string, error) { return "another-session", nil })
	h.advance(time.Second - time.Nanosecond)
	h.wantPrompts(1)
	h.advance(time.Nanosecond)
	h.wantPrompts(2)

	h.tasks.answerWith(nil)
	h.advance(2*time.Second - time.Nanosecond)
	h.wantPrompts(2)
	h.advance(time.Nanosecond)
	h.wantPrompts(3)
	h.wantBudgets(Budgets{})
	if p := h.pending(); p.EventID == "" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task published to the claim's session but not yet taken", p)
	}
}

func TestTaskPublishRetryStopsDoublingAtTheProbeIntervalAndResets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	noHolder := func(taskPublish) (string, error) { return "", notify.ErrNoHolder }
	h.tasks.answerWith(noHolder)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1", Generation: 7})
	for i, after := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, testProbe, testProbe} {
		h.advance(after - time.Nanosecond)
		h.wantPrompts(i + 1)
		h.advance(time.Nanosecond)
		h.wantPrompts(i + 2)
	}
	h.wantBudgets(Budgets{})

	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.wantState(StateSuspended)
	h.advance(testProbe)
	h.wantPrompts(8)
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	h.reach(StateReady)
	h.wantPrompts(9)

	h.tasks.answerWith(nil)
	h.advance(time.Second)
	h.wantPrompts(10)
	h.tasks.answerWith(noHolder)
	h.advance(testRPC)
	h.wantPrompts(11)
	h.advance(time.Second)
	h.wantPrompts(12)
	h.wantBudgets(Budgets{PromptFailures: 1})
}

func TestAnUntakenTaskGetsAFullBoundAfterAnUnrelatedTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		publishWhileBusy bool
	}{
		{"published before the turn", false},
		{"published during the turn", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			if tc.publishWhileBusy {
				h.must(StreamTurnStart{Claim: h.token})
			}
			publishedTask(h, "untaken")
			if !tc.publishWhileBusy {
				if !h.armed(TimerTurn) {
					t.Fatal("the ready claim has no bound for its published task")
				}
				h.must(StreamTurnStart{Claim: h.token})
			}

			// End the unrelated turn before the publication's deadline. The next bound
			// must run from the end of the turn, not from the publication.
			h.advance(testRPC / 2)
			h.must(StreamTurnEnd{Claim: h.token})
			h.wantState(StateIdle)
			wantTaskUnsettled(h, "untaken", false, "the unrelated turn")

			h.advance(testRPC - time.Nanosecond)
			h.wantBudgets(Budgets{})
			h.wantPrompts(1)
			h.advance(time.Nanosecond)
			h.wantBudgets(Budgets{PromptFailures: 1})
			h.wantPrompts(2)
		})
	}
}

func TestTakeBoundRecoversATurnThatStartedBeforeReady(t *testing.T) {
	t.Parallel()
	for _, cardInNextStep := range []bool{true, false} {
		name := "the next step takes the card"
		if !cardInNextStep {
			name = "the turn ends and the full take bound starts again"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateRegistered)
			h.conn.SetStreaming(true)
			h.must(StreamTurnStart{Claim: h.token})
			h.ready()
			h.wantState(StateReady)
			event := publishedTask(h, "row-1")

			h.advance(testRPC)
			h.wantBudgets(Budgets{})
			h.wantState(StateWorking)
			wantTaskUnsettled(h, "row-1", false, "the streaming answer, which is not a take")
			h.advance(testRPC)
			h.wantPrompts(1)
			h.wantBudgets(Budgets{})

			if cardInNextStep {
				h.must(StreamTurnEnd{Claim: h.token, Continues: true})
				h.must(StreamTurnStart{Claim: h.token})
				h.must(StreamCardTaken{Claim: h.token, EventID: event})
				wantTaskUnsettled(h, "row-1", true, "the next step's card")
			}
			h.conn.SetStreaming(false)
			h.must(StreamTurnEnd{Claim: h.token})
			h.wantState(StateIdle)
			h.wantBudgets(Budgets{})
			if cardInNextStep {
				wantTaskSettled(h, "row-1", "the terminal end")
				h.wantPrompts(1)
				return
			}
			h.advance(testRPC - time.Nanosecond)
			h.wantPrompts(1)
			h.advance(time.Nanosecond)
			h.wantPrompts(2)
			h.wantBudgets(Budgets{PromptFailures: 1})
		})
	}
}

func TestTakeBoundChargesWhenTheAgentDoesNotReportStreaming(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "not streaming"},
		{name: "unanswered", err: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.conn.SetStreaming(false)
			h.conn.FailGetState(tc.err)
			publishedTask(h, "row-1")

			h.advance(testRPC)
			h.wantState(StateReady)
			h.wantBudgets(Budgets{PromptFailures: 1})
			h.wantPrompts(2)
		})
	}
}

// publishedTask delivers a task to a ready claim and answers the event id of the message its
// publish stored.
func publishedTask(h *harness, id string) string {
	h.t.Helper()
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: id, Generation: 7})
	event := h.tasks.eventOf(id)
	if event == "" {
		h.t.Fatalf("no publish of %s stored a message: %+v", id, h.tasks.all())
	}
	return event
}

// wantTaskUnsettled holds that the claim still holds id, taken where taken says so.
func wantTaskUnsettled(h *harness, id string, taken bool, after string) {
	h.t.Helper()
	p := h.claim().Pending
	if p == nil || p.ID != id || p.ConfirmedAt.IsZero() == taken {
		h.t.Fatalf("after %s the claim holds %+v, want %s still pending, taken %t", after, p, id, taken)
	}
}

// wantTaskSettled holds that id is retired from the claim and from the store.
func wantTaskSettled(h *harness, id, after string) {
	h.t.Helper()
	if p := h.claim().Pending; p != nil && p.ID == id {
		h.t.Fatalf("after %s the claim still holds %+v, want %s settled", after, p, id)
	}
	if stored, ok := h.store.delivery(h.token); ok && stored.ID == id {
		h.t.Fatalf("after %s the store still holds %+v, want %s retired", after, stored, id)
	}
}

// The task a turn took settles at the first end of a run that is the last of its turn after the
// card that took it, in the stream's order. That one rule places a card in each place the agent
// can read it: at the step after a run's last one, read by the next run of the turn; steered into
// a run that a queued continuation follows, whose turn goes on in the next run; folded into the
// session between runs, read by the run its wake starts; steered into a running run; and read
// before the publish's own answer reached the daemon, whose run has ended by the time that answer
// names the card.
func TestATakenTaskSettlesAtTheEndOfTheTurnThatReadItsCard(t *testing.T) {
	t.Parallel()
	t.Run("a card read after a run's last step settles at the next run's end", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		event := publishedTask(h, "task-a")
		wantTaskUnsettled(h, "task-a", false, "its publication alone, which is no take")
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "toolUse", Generation: h.generation()})
		h.must(StreamTurnEnd{Claim: testToken, Continues: true})
		wantTaskUnsettled(h, "task-a", false, "a run's end that is not its turn's last")
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamCardTaken{Claim: testToken, EventID: event})
		wantTaskUnsettled(h, "task-a", true, "the card")
		h.must(StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "stop", Generation: h.generation()})
		h.must(StreamTurnEnd{Claim: testToken})
		wantTaskSettled(h, "task-a", "the end of the run that read the card")
	})
	t.Run("a card steered into a run whose end is not its turn's last settles at the turn's last run end", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: testToken})
		event := publishedTask(h, "task-e")
		wantTaskUnsettled(h, "task-e", false, "its publication alone, which is no take")
		h.must(StreamCardTaken{Claim: testToken, EventID: event})
		h.must(StreamTurnEnd{Claim: testToken, Continues: true})
		wantTaskUnsettled(h, "task-e", true, "the end of the run the card was steered into, which a queued continuation follows")
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
		wantTaskSettled(h, "task-e", "the end of the turn's last run")
	})
	t.Run("a card folded in between runs settles at the end of the run its wake starts", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		event := publishedTask(h, "task-b")
		wantTaskUnsettled(h, "task-b", false, "its publication alone, which is no take")
		h.must(StreamCardTaken{Claim: testToken, EventID: event})
		wantTaskUnsettled(h, "task-b", true, "the card folded in with no run")
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})
		wantTaskUnsettled(h, "task-b", true, "the wake's run's start")
		h.must(StreamTurnEnd{Claim: testToken})
		wantTaskSettled(h, "task-b", "the end of the wake's run")
	})
	t.Run("a card steered into a running run settles at that run's end", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: testToken})
		event := publishedTask(h, "task-c")
		wantTaskUnsettled(h, "task-c", false, "its publication alone, which is no take")
		h.must(StreamCardTaken{Claim: testToken, EventID: event})
		wantTaskUnsettled(h, "task-c", true, "the card steered into the run")
		h.must(StreamTurnEnd{Claim: testToken})
		wantTaskSettled(h, "task-c", "the end of the run the card was steered into")
	})
	t.Run("a card the agent read before the publish's answer came settles when that answer names it", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		gate := h.tasks.holdPublishes()
		h.tasks.storeNextAs("event-d")
		// The decision is handled without waiting for the send it starts, which the gate holds
		// (handle waits for every goroutine of the machine).
		if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "task-d", Generation: 7}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the publish of task-d at the gate", gate.entered)
		for _, ev := range []Event{
			StreamTurnStart{Claim: testToken},
			StreamCardTaken{Claim: testToken, EventID: "event-d"},
			StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "stop", Generation: h.generation()},
			StreamTurnEnd{Claim: testToken},
		} {
			if err := h.m.Handle(h.ctx, ev); err != nil {
				t.Fatal(err)
			}
		}
		wantTaskUnsettled(h, "task-d", false, "the card and its run's end, with the publish's answer still to come")
		gate.release <- struct{}{}
		h.settle(h.m)
		wantTaskSettled(h, "task-d", "the publish's answer naming the card read in a run that has ended")
		if sent := h.tasks.all(); len(sent) != 1 {
			t.Fatalf("published %+v, want the one publish: the task is taken, so nothing goes again", sent)
		}
		h.advance(testRPC)
		if got := h.budgets(); got != (Budgets{}) {
			t.Fatalf("budgets %+v, want nothing charged: the take came within the bound", got)
		}
	})
}

func TestAnAbortedTurnThatTookACardBeforeThePublishAnswerRecordsNoCompletion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	const id, event = "aborted-task", "event-aborted-task"
	gate := h.tasks.holdPublishes()
	h.tasks.storeNextAs(event)
	d := RequestDeliver{Claim: h.token, Task: "implement the plan", ID: id, Phase: phase.Implementing,
		Generation: 7, Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4}
	if err := h.m.Handle(h.ctx, d); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the publish held before its answer", gate.entered)
	for _, ev := range []Event{
		StreamTurnStart{Claim: h.token},
		StreamCardTaken{Claim: h.token, EventID: event},
		StreamAnswered{Claim: h.token, Model: "anthropic/claude", StopReason: stopReasonAborted, Generation: h.generation()},
		StreamTurnEnd{Claim: h.token},
	} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	wantTaskUnsettled(h, id, false, "the abort before the publish answer")
	gate.release <- struct{}{}
	h.settle(h.m)

	wantTaskSettled(h, id, "the publish answer matching the aborted turn's card")
	if writes := h.store.deliveryLog(); !slices.Contains(writes, "ran "+id) {
		t.Fatalf("delivery writes %v, want the task marked as read before retirement", writes)
	}
	live, stored := h.claim().CompletedPhase, h.store.load(h.token).CompletedPhase
	if live != (PhaseCompletion{}) || stored != (PhaseCompletion{}) {
		t.Fatalf("the aborted turn recorded phase completion (live %+v, stored %+v), want neither", live, stored)
	}
	h.wantState(StateIdle)
	h.wantPrompts(1)
}

// A claim whose plugin registered below the contract whose session reads its tasks from Envoy
// cards (Deps.EnvoyTaskContract) is published no task: its session could take no card the daemon
// can read. The task waits, charged nothing, for the process that replaces it, whose registration
// records a contract it is sent to: a Claude Code role's, whose plugin no relaunch installs, is
// that process too, once its pod's image moves.
func TestAClaimBelowTheEnvoyTaskContractIsPublishedNoTaskUntilItsProcessIsReplaced(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.deps.EnvoyTaskContract = h.deps.PluginContract
	h.deps.PluginRelaunchable = true
	h.deps.NoPluginInstall = func(context.Context, Claim) (bool, error) { return true, nil }
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateShimConnected)
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract - 1})
	h.ready()

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "row-1", Generation: 7})
	h.observe(runtime.Alive)

	if sent := h.tasks.all(); len(sent) != 0 {
		t.Fatalf("published %+v to a plugin below the Envoy task contract, want nothing", sent)
	}
	if p := h.pending(); p.ID != "row-1" || h.budgets() != (Budgets{}) {
		t.Fatalf("pending %+v, budgets %+v: want row-1 held, charged nothing", p, h.budgets())
	}

	h.observe(runtime.Gone)
	h.relaunched()
	if sent := h.tasks.all(); len(sent) != 1 || sent[0].DedupeKey != "row-1" {
		t.Fatalf("published %+v once a process registered at the current contract, want row-1", sent)
	}
}

// A card names the task it takes by the event id of its message: one that names the message of
// another delivery, or one no publication of the pending task stored, takes nothing and settles
// nothing, and the turn that read it ends with the task still owed.
func TestACardNamingNoPublicationOfThePendingTaskSettlesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	publishedTask(h, "row-1")
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamCardTaken{Claim: testToken, EventID: "event-of-another-message"})
	h.must(StreamTurnEnd{Claim: testToken})
	wantTaskUnsettled(h, "row-1", false, "a card of another message and its turn's end")

	retired := newHarness(t)
	retired.reach(StateIdle)
	retired.must(StreamTurnStart{Claim: testToken})
	retired.must(StreamCardTaken{Claim: testToken, EventID: "event-1"})
	retired.must(StreamTurnEnd{Claim: testToken})
	if p := retired.claim().Pending; p != nil {
		t.Fatalf("a card of a task the claim no longer holds left %+v pending, want nothing", p)
	}
}

// A daemon restarted while its published task waits for the agent's take keeps the event id of
// the message the publish stored, so it publishes nothing again: the publication stands. The card
// the agent wrote while no daemon was connected reaches the new daemon from the shim's backlog,
// with the end of the turn that read it after it, and the task settles at that end.
func TestARestartedDaemonTakesTheTaskFromTheCardTheBacklogReplays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	event := publishedTask(h, "row-1")
	if stored, ok := h.store.delivery(h.token); !ok || stored.EventID != event {
		t.Fatalf("the store holds %+v, want the delivery with the event id %s of its message", stored, event)
	}

	h.restart()
	h.connect()
	h.observe(runtime.Alive)
	if sent := h.tasks.all(); len(sent) != 1 {
		t.Fatalf("published %+v after the restart, want the one publish before it: its message still waits", sent)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamCardTaken{Claim: testToken, EventID: event})
	h.must(StreamTurnEnd{Claim: testToken})
	wantTaskSettled(h, "row-1", "the replayed card and its turn's end")
	if sent := h.tasks.all(); len(sent) != 1 {
		t.Fatalf("published %+v, want nothing published a second time", sent)
	}
}

// A turn that took the task and whose last run ended on the provider's failure (the assistant's
// stopReason "error") leaves the task owed: it is kept, and after the ladder's wait it is published
// again under a key of its own, since the message the turn took is written into the session
// already. The card of that new message is its take, and the end of its turn settles it.
func TestATaskWhoseTurnEndedInAProviderErrorGoesAgainUnderAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	event := publishedTask(h, "row-1")
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamCardTaken{Claim: testToken, EventID: event})
	h.must(StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "error", Generation: h.generation()})
	h.must(StreamTurnEnd{Claim: testToken})

	wantTaskUnsettled(h, "row-1", false, "a turn whose last run ended on the provider's failure")
	if sent := h.tasks.all(); len(sent) != 1 {
		t.Fatalf("published %+v before the ladder's wait, want nothing again yet", sent)
	}
	h.advance(promptRetryDelay(1))
	sent := h.tasks.all()
	if len(sent) != 2 || sent[1].DedupeKey != "row-1."+event || sent[1].Payload["delivery_id"] != "row-1" {
		t.Fatalf("published %+v after the ladder's wait, want row-1 again under the key the take-back gave it", sent)
	}
	retry := h.tasks.eventOf("row-1")
	if retry == event {
		t.Fatalf("the attempt's message has the event id %s of the message the failed turn took, want one of its own", retry)
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamCardTaken{Claim: testToken, EventID: retry})
	h.must(StreamTurnEnd{Claim: testToken})
	wantTaskSettled(h, "row-1", "the end of the turn that took the attempt's card")
}

// A worker whose process dies in the turn that took its task is relaunched as the same session,
// whose Envoy holder is the same, and that session already holds the card it took. A publish of
// the task under a key that holder was sent before is a repeat the listener and the stream drop,
// so the agent would never be shown the task again. Each take a death undoes gives the task a key
// of its own, built from the taken message's event id, so each relaunch is shown the task as a
// new card, whose take settles it at its turn's end.
func TestATaskAnInterruptionTookBackReachesTheResumedSessionUnderAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	taken := publishedTask(h, "row-1")
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamCardTaken{Claim: testToken, EventID: taken})
	keys := []string{"row-1"}
	for death := 1; death <= 2; death++ {
		h.observe(runtime.Gone)
		h.relaunched()
		sent := h.tasks.all()
		last := sent[len(sent)-1]
		want := "row-1." + taken
		if last.DedupeKey != want || last.EventID == "" {
			t.Fatalf("death %d: published %+v, want the task under %q, a key its session never had, stored as a message of its own", death, sent, want)
		}
		if slices.Contains(keys, last.DedupeKey) {
			t.Fatalf("death %d: the task went under %q again, a key its session already took", death, last.DedupeKey)
		}
		keys = append(keys, last.DedupeKey)
		if stored, ok := h.store.delivery(h.token); !ok || stored.PublishKey != want {
			t.Fatalf("death %d: the store holds %+v, want the key %q written with the take-back", death, stored, want)
		}
		taken = last.EventID
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamCardTaken{Claim: testToken, EventID: taken})
	}
	h.must(StreamTurnEnd{Claim: testToken})
	wantTaskSettled(h, "row-1", "the end of the turn that took the card of the last relaunch")
}

// A run Oh My Pi ends before its first request to the provider — a cost cap, no route — writes no
// answer of a model. A turn that took the task and ended with none left the task unworked, so the
// task is kept and published again after the ladder's wait under a key of its own, as after a
// provider error, rather than retired as done.
func TestATurnThatTookTheTaskAndGotNoAnswerKeepsIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.silentTurns = true
	h.reach(StateReady)
	event := publishedTask(h, "row-1")
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamCardTaken{Claim: testToken, EventID: event})
	h.must(StreamTurnEnd{Claim: testToken})
	wantTaskUnsettled(h, "row-1", false, "a turn that took the task and got no answer of a model")
	h.advance(promptRetryDelay(1))
	sent := h.tasks.all()
	if last := sent[len(sent)-1]; len(sent) != 2 || last.DedupeKey != "row-1."+event || last.EventID == "" {
		t.Fatalf("published %+v after the ladder's wait, want row-1 again under a key of its own, stored as a message of its own", sent)
	}
}

func TestARepeatRecoversTheStoredCardAfterALostPublishAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		cardBeforeRepeat bool
	}{
		{name: "card before the repeat answer", cardBeforeRepeat: true},
		{name: "card after the repeat answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := readyHarness(t)
			h.tasks.loseNextStoredAnswer(errBoom)
			event := publishedTask(h, "row-1")
			if p := h.pending(); p.EventID != "" || p.SendFailures != 1 {
				t.Fatalf("pending %+v after the lost answer, want one failure and no known event id", p)
			}
			h.wantBudgets(Budgets{})
			h.must(StreamTurnStart{Claim: h.token})
			take := StreamCardTaken{Claim: h.token, EventID: event}
			if tc.cardBeforeRepeat {
				h.must(take)
				wantTaskUnsettled(h, "row-1", false, "the card before its event id was known")
			}

			h.observe(runtime.Alive)
			if sent := h.tasks.all(); len(sent) != 2 || sent[1].DedupeKey != "row-1" ||
				!sent[1].Answer.Duplicate || sent[1].Answer.EventID != event || sent[1].EventID != "" {
				t.Fatalf("publishes %+v, want the sweep to repeat the first publish and learn %q without storing another message", sent, event)
			}
			if !tc.cardBeforeRepeat {
				h.must(take)
			}
			wantTaskUnsettled(h, "row-1", true, "the stored card and the sweep's repeat answer")

			h.must(StreamTurnEnd{Claim: h.token})
			wantTaskSettled(h, "row-1", "the terminal end of the turn that took the stored card")
			h.wantBudgets(Budgets{})
			h.wantPrompts(2)
		})
	}
}

func TestAnAgainPublishCanStillBeTakenByItsEarlierCard(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.must(RequestDeliver{Claim: h.token, Task: queuedTask, ID: "row-1", Generation: 7, News: []byte(queuedNews)})
	first := h.tasks.eventOf("row-1")
	if first == "" {
		t.Fatal("the first publish stored no message")
	}
	h.advance(testRPC)
	h.advance(testRPC)
	sent := h.tasks.all()
	if len(sent) != 3 || !sent[1].Answer.Duplicate || sent[2].EventID == "" || sent[2].EventID == first {
		t.Fatalf("publishes %+v, want the repeat to be followed by an again copy of its own", sent)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamCardTaken{Claim: h.token, EventID: first})
	wantTaskUnsettled(h, "row-1", true, "the take of the earlier card after renewal")
	if p := h.pending(); string(p.Carried) != queuedNews {
		t.Fatalf("the earlier card credited %s, want the news from its publish", p.Carried)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	wantTaskSettled(h, "row-1", "the end of the turn that took the earlier card")
	if got := sent[2].DedupeKey; got != "row-1.again."+first {
		t.Fatalf("the again copy used key %q, want it named separately from a take-back key for %s", got, first)
	}
}

func TestTaskPublishKeepsTheWorkerContextWithoutAnRPCDeadline(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	publishedTask(h, "row-1")
	if deadline := h.tasks.all()[0].Deadline; !deadline.IsZero() {
		t.Fatalf("the publisher context has deadline %v, want the worker context without a worker RPC bound", deadline)
	}
}

// A relaunch that resumes the session keeps its Envoy holder. The task's publish to it again under
// the same key is a repeat, which stores nothing. Where the holder has not shown the first card,
// the stream shows it now, and the take of that card, under its own event id, settles the task with
// no new card. Where the holder took the first card and its take never reached the daemon, no
// repeat reaches it again: the bound that runs out after the repeat publishes the task under a key
// of its own, as the same task again, and that card's take settles it.
func TestATaskRepeatedToItsHolderGoesUnderAKeyOfItsOwnOnlyWhereTheBoundRunsOut(t *testing.T) {
	t.Parallel()
	t.Run("the first card shown late", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		first := publishedTask(h, "row-1")
		h.advance(testRPC)
		sent := h.tasks.all()
		if len(sent) != 2 || sent[1].DedupeKey != "row-1" || !sent[1].Answer.Duplicate {
			t.Fatalf("published %+v once the bound passed, want a repeat under the delivery id", sent)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamCardTaken{Claim: testToken, EventID: first})
		h.must(StreamTurnEnd{Claim: testToken})
		wantTaskSettled(h, "row-1", "the take of the first card, shown late")
		if sent := h.tasks.all(); len(sent) != 2 {
			t.Fatalf("published %+v, want no new card", sent)
		}
	})
	t.Run("the first card taken unseen", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateReady)
		publishedTask(h, "row-1")
		h.advance(testRPC)
		h.advance(testRPC)
		sent := h.tasks.all()
		if len(sent) != 3 || sent[2].DedupeKey != "row-1.again."+sent[1].Answer.EventID || sent[2].EventID == "" ||
			sent[2].Payload["delivery_id"] != "row-1" {
			t.Fatalf("published %+v once a bound passed after a repeat, want row-1 under a key of its own, stored as a message of its own", sent)
		}
		if p := h.pending(); !p.Again {
			t.Fatalf("pending %+v, want it marked as the same task again", p)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamCardTaken{Claim: testToken, EventID: sent[2].EventID})
		h.must(StreamTurnEnd{Claim: testToken})
		wantTaskSettled(h, "row-1", "the take of the card under the task's own key")
	})
}

// A relaunch resumes the session, so the holder of the claim's role is the same, and the task the
// relaunched process is sent carries a sentence the first copy did not (what the relaunch ended).
// A repeat under the first key would show the holder the first copy's text, so the task goes under
// a key named for its new text, with the same delivery id, and says it replaces the earlier copy.
// Either card is the take: the first take decides the turn, and a take of the other card after
// the task settled settles nothing and charges nothing.
func TestATaskWhoseTextChangedGoesUnderAKeyOfItsTextAndEitherCopyIsItsTake(t *testing.T) {
	t.Parallel()
	relaunched := func(t *testing.T) (*harness, taskPublish, taskPublish) {
		t.Helper()
		h := newHarness(t)
		h.reach(StateReady)
		publishedTask(h, "row-1")
		// A turn of the agent's own is running when its process dies, so the relaunch records the
		// work it cut off, and the task's next text opens with what the relaunch ended.
		h.must(StreamTurnStart{Claim: testToken})
		h.observe(runtime.Gone)
		h.relaunched()
		sent := h.tasks.all()
		first, last := sent[0], sent[len(sent)-1]
		if last.Message == first.Message {
			t.Fatalf("the relaunch's send carried the first copy's text %q; this case needs one that differs", last.Message)
		}
		if !strings.HasPrefix(last.DedupeKey, "row-1.") || last.EventID == "" || last.Payload["delivery_id"] != "row-1" {
			t.Fatalf("published %+v after the relaunch, want row-1 under a key of its text, stored as a message of its own", sent)
		}
		if p := h.pending(); p.EarlierEventID != first.EventID || p.EventID != last.EventID {
			t.Fatalf("pending %+v, want the new copy's event id and the first copy's as the earlier one", p)
		}
		return h, first, last
	}
	for _, order := range []struct {
		name          string
		first, second func(first, last taskPublish) string
	}{
		{"the earlier copy taken first", func(f, _ taskPublish) string { return f.EventID }, func(_, l taskPublish) string { return l.EventID }},
		{"the new copy taken first", func(_, l taskPublish) string { return l.EventID }, func(f, _ taskPublish) string { return f.EventID }},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			h, first, last := relaunched(t)
			budgets := h.budgets()
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamCardTaken{Claim: testToken, EventID: order.first(first, last)})
			h.must(StreamTurnEnd{Claim: testToken})
			wantTaskSettled(h, "row-1", "the turn that took one copy")
			budgets.Deaths = 0
			h.wantBudgets(budgets)
			published := len(h.tasks.all())
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamCardTaken{Claim: testToken, EventID: order.second(first, last)})
			h.must(StreamTurnEnd{Claim: testToken})
			if got := h.budgets(); got != budgets {
				t.Fatalf("budgets %+v after the other copy's take, want %+v: it charges nothing", got, budgets)
			}
			if got := len(h.tasks.all()); got != published {
				t.Fatalf("published %d after the other copy's take, want %d: it settles and sends nothing", got, published)
			}
		})
	}
}
