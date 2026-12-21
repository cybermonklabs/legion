package supervise

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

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
}

// taskPublisher stands in for the Envoy listener's publish route (notify.HTTPPublisher.Publish):
// it records each publish and answers the holder the listener stored the message for, the
// harness's session unless answer says otherwise.
type taskPublisher struct {
	mu        sync.Mutex
	publishes []taskPublish
	answer    func(taskPublish) (string, error)
}

func (p *taskPublisher) Publish(_ context.Context, topic, message string, payload any, dedupeKey string) (string, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return "", err
	}
	published := taskPublish{Topic: topic, Message: message, Payload: fields, DedupeKey: dedupeKey}
	p.mu.Lock()
	p.publishes = append(p.publishes, published)
	answer := p.answer
	p.mu.Unlock()
	if answer != nil {
		return answer(published)
	}
	return session, nil
}

func (p *taskPublisher) PublishKept(context.Context, string, string, any, string) (bool, error) {
	return false, nil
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

var _ notify.Publisher = (*taskPublisher)(nil)

// handedTask is one task the agent was handed, whichever carrier took it: a prompt on the worker
// stream or a publish to the claim's role.
type handedTask struct {
	DeliveryID, Message string
}

func (h *harness) tasksSent() []handedTask {
	var sent []handedTask
	for _, prompt := range h.prompts() {
		sent = append(sent, handedTask{DeliveryID: prompt.DeliveryID, Message: prompt.Message})
	}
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

	h.mustQuiet(StreamTurnEnd{Claim: testToken})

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
// is published again under the same key, which the listener and the plugin's ledger drop as a
// repeat of one message, so the agent never reads it twice. A publish no live session holds is
// published again under the same key too.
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
	if prompts := h.prompts(); len(prompts) != 0 {
		t.Fatalf("prompts %+v, want no task on the worker stream", prompts)
	}

	h.mustQuiet(StreamTurnStart{Claim: testToken})
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	if p := h.pending(); p.ID != "row-1" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v after a turn of the agent's own, want row-1 untaken: publication is no take", p)
	}

	h.advance(testRPC)

	again := h.tasks.all()
	if len(again) != 2 || again[1].DedupeKey != "row-1" || again[1].Payload["delivery_id"] != "row-1" {
		t.Fatalf("published %+v once the bound passed with no take, want the task again under the same key", again)
	}

	h.tasks.answerWith(func(taskPublish) (string, error) { return "", notify.ErrNoHolder })
	h.advance(testRPC)
	h.tasks.answerWith(nil)
	h.observe(runtime.Alive)

	last := h.tasks.all()
	for _, p := range last[2:] {
		if p.DedupeKey != "row-1" {
			t.Fatalf("published %+v, want every retry under the delivery id", last)
		}
	}
	if len(last) < 4 {
		t.Fatalf("published %+v, want the task again after a publish no live session held", last)
	}
	if p := h.pending(); p.ID != "row-1" || !p.ConfirmedAt.IsZero() || h.budgets() != (Budgets{}) {
		t.Fatalf("pending %+v, budgets %+v: want row-1 still owed and nothing charged", p, h.budgets())
	}
}
