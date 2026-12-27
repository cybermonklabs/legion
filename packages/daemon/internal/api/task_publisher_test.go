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

type taskPublish struct {
	Topic, Message, DedupeKey string
	DeliveryID                string
	Claim                     claim.Token
	Holder                    string
	EventID                   string
}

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

func (p *taskPublisher) record(published taskPublish) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publishes = append(p.publishes, published)
}

func (p *taskPublisher) all() []taskPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]taskPublish(nil), p.publishes...)
}

func (p *taskPublisher) since(sent int) []taskPublish {
	return p.all()[sent:]
}

func (p *taskPublisher) of(delivery string) []taskPublish {
	var of []taskPublish
	for _, published := range p.all() {
		if published.DeliveryID == delivery {
			of = append(of, published)
		}
	}
	return of
}

func (p *taskPublisher) to(token claim.Token) []taskPublish {
	var to []taskPublish
	for _, published := range p.all() {
		if published.Claim == token {
			to = append(to, published)
		}
	}
	return to
}

func (p *taskPublisher) answerWith(answer func(taskPublish) (string, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answer = answer
}

func (s *testSupervisor) sessionOf(token claim.Token) string {
	s.mu.Lock()
	m, ok := s.machines[token]
	s.mu.Unlock()
	if !ok {
		return ""
	}
	return m.Published().Session
}

func hasConnection(h *harness, token claim.Token) {
	if _, ok := h.conns.Conn(token); !ok {
		connected(h, token)
	}
}

func publishedTask(t *testing.T, machine *supervise.Machine, id string) string {
	t.Helper()
	machine.Wait()
	p := machine.Claim().Pending
	if p == nil || p.ID != id || p.EventID == "" || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want %s published to its role over Envoy, read and untaken", p, id)
	}
	return p.EventID
}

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

func startsTaskTurn(t *testing.T, machine *supervise.Machine, token claim.Token, id string) {
	t.Helper()
	publishedTask(t, machine, id)
	if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the turn of %s on %s: %v", id, token, err)
	}
	takesCard(t, machine, token, id)
}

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
