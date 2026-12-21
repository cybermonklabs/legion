package api

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// taskPublish is one task the harness's supervisor published to a claim's role over Envoy.
type taskPublish struct {
	Topic, Message, DedupeKey string
	// DeliveryID and Claim are what the task's payload names.
	DeliveryID string
	Claim      claim.Token
	// Holder is the session the listener stored the publish for, "" for a refusal.
	Holder string
	// EventID is the event id of the message the publish stored, "" for a repeat or a refusal.
	EventID string
}

// taskPublisher stands in for the Envoy listener's publish route (notify.HTTPPublisher.PublishStored)
// in the harness's supervisor (supervise.Deps.Tasks). It records each publish and stores a first
// publish of a key for the session that holds the role, which is the session of the claim the
// payload names (holder), under a fresh event id: the id the card of that message names when the
// agent takes it. A repeat of a key to that session stores nothing and is answered with a fresh
// event id no stored message carries and the repeat mark (notify.Stored.Duplicate), as the
// listener answers it. answer, when set, decides the holder or refuses the publish instead.
type taskPublisher struct {
	mu        sync.Mutex
	holder    func(claim.Token) string
	answer    func(taskPublish) (string, error)
	publishes []taskPublish
	stored    map[string]string
	minted    int
}

var _ notify.TaskPublisher = (*taskPublisher)(nil)

func (p *taskPublisher) PublishStored(_ context.Context, topic, message string, payload any, dedupeKey string) (notify.Stored, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return notify.Stored{}, err
	}
	var names struct {
		DeliveryID string      `json:"delivery_id"`
		Claim      claim.Token `json:"claim"`
	}
	if err := json.Unmarshal(encoded, &names); err != nil {
		return notify.Stored{}, err
	}
	published := taskPublish{Topic: topic, Message: message, DedupeKey: dedupeKey, DeliveryID: names.DeliveryID, Claim: names.Claim}
	p.mu.Lock()
	answer, holderOf := p.answer, p.holder
	p.mu.Unlock()
	holder := ""
	if holderOf != nil {
		holder = holderOf(names.Claim)
	}
	if answer != nil {
		if holder, err = answer(published); err != nil {
			p.record(published)
			return notify.Stored{}, err
		}
	}
	published.Holder = holder
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stored == nil {
		p.stored = map[string]string{}
	}
	p.minted++
	event := fmt.Sprintf("event-%d", p.minted)
	key := holder + "\x00" + dedupeKey
	if _, repeat := p.stored[key]; repeat {
		p.publishes = append(p.publishes, published)
		return notify.Stored{Holder: holder, EventID: event, Duplicate: true}, nil
	}
	p.stored[key] = event
	published.EventID = event
	p.publishes = append(p.publishes, published)
	return notify.Stored{Holder: holder, EventID: event}, nil
}

// record keeps a publish the listener refused.
func (p *taskPublisher) record(published taskPublish) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publishes = append(p.publishes, published)
}

// all is every publish so far, refused or not, in order.
func (p *taskPublisher) all() []taskPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]taskPublish(nil), p.publishes...)
}

// since is every publish after the first sent of them, in order: what a test's step published,
// counted from len(all()) read before the step.
func (p *taskPublisher) since(sent int) []taskPublish {
	return p.all()[sent:]
}

// of is every publish of delivery so far, in order.
func (p *taskPublisher) of(delivery string) []taskPublish {
	var of []taskPublish
	for _, published := range p.all() {
		if published.DeliveryID == delivery {
			of = append(of, published)
		}
	}
	return of
}

// to is every publish to the role of the claim token so far, in order: what that claim's agent
// was handed.
func (p *taskPublisher) to(token claim.Token) []taskPublish {
	var to []taskPublish
	for _, published := range p.all() {
		if published.Claim == token {
			to = append(to, published)
		}
	}
	return to
}

// answerWith has every later publish answered by answer: the holder the listener stored it for,
// or the error it refused it with.
func (p *taskPublisher) answerWith(answer func(taskPublish) (string, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answer = answer
}

// sessionOf is the session the claim token's machine holds, as the machine last published it, ""
// for a token with no machine: the session that holds the claim's role, which the listener
// stores the claim's task for (taskPublisher.holder). It reads the published view, so a publish
// on a send's goroutine never waits on the decision that started the send.
func (s *testSupervisor) sessionOf(token claim.Token) string {
	s.mu.Lock()
	m, ok := s.machines[token]
	s.mu.Unlock()
	if !ok {
		return ""
	}
	return m.Published().Session
}

// hasConnection gives the claim a connection to its shim where it has none: the daemon sends a
// task only to a claim it has one for (supervise's sendPending), and the harness registers none of
// its own (connected). A task is sent at its delivery, so a test that has the agent take a task
// connects the claim before it delivers that task.
func hasConnection(h *harness, token claim.Token) {
	if _, ok := h.conns.Conn(token); !ok {
		connected(h, token)
	}
}

// publishedTask waits for the send the claim's machine started for its pending task id (Machine.Wait)
// and answers the event id of the message the listener stored for it: the id a card of that
// message names. The task is then marked read and untaken. A task that holds no event id was never
// published, and the test fails there, naming what the claim holds.
func publishedTask(t *testing.T, machine *supervise.Machine, id string) string {
	t.Helper()
	machine.Wait()
	p := machine.Claim().Pending
	if p == nil || p.ID != id || p.EventID == "" || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want %s published to its role over Envoy, read and untaken", p, id)
	}
	return p.EventID
}

// takesCard is the agent's session writing the card of the claim's pending task id, which names
// the event id of the message its publish stored (publishedTask): the agent's take of the task
// (supervise's cardTaken).
func takesCard(t *testing.T, machine *supervise.Machine, token claim.Token, id string) {
	t.Helper()
	event := publishedTask(t, machine, id)
	if err := machine.Handle(context.Background(), supervise.StreamCardTaken{Claim: token, EventID: event}); err != nil {
		t.Fatalf("the card of %s on %s: %v", id, token, err)
	}
	if p := machine.Claim().Pending; p == nil || p.ID != id || p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after the card of %s, want that task taken", p, id)
	}
}

// startsTaskTurn is a turn of the agent that takes the claim's pending task id: a run starts
// (StreamTurnStart), and the session writes the card of the task's message in it (takesCard).
func startsTaskTurn(t *testing.T, machine *supervise.Machine, token claim.Token, id string) {
	t.Helper()
	publishedTask(t, machine, id)
	if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the turn of %s on %s: %v", id, token, err)
	}
	takesCard(t, machine, token, id)
}

// finishesTurn ends a turn that ran normally. A turn that took a task needs a model answer
// after the take, or the machine keeps the task owed. A turn with no task can just end.
func finishesTurn(t *testing.T, machine *supervise.Machine, token claim.Token) {
	t.Helper()
	c := machine.Claim()
	if p := c.Pending; p != nil && !p.ConfirmedAt.IsZero() {
		if err := machine.Handle(t.Context(), supervise.StreamAnswered{
			Claim: token, Model: "test/model", StopReason: "stop", Generation: c.Generation,
		}); err != nil {
			t.Fatalf("answer in the turn of %s on %s: %v", p.ID, token, err)
		}
	}
	if err := machine.Handle(t.Context(), supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the turn of %s: %v", token, err)
	}
}
