package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type rigTask struct {
	Claim      claim.Token
	DeliveryID string
	Message    string
	DedupeKey  string
	Replaces   string
	Holder     string
	EventID    string
}

func taskOf(topic, message string, payload []byte, dedupeKey string) (rigTask, bool) {
	role, onRole := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	if !onRole {
		return rigTask{}, false
	}
	var fields struct {
		DeliveryID string `json:"delivery_id"`
		Replaces   string `json:"replaces"`
	}
	if json.Unmarshal(payload, &fields) != nil || fields.DeliveryID == "" {
		return rigTask{}, false
	}
	return rigTask{Claim: claim.Token(role), DeliveryID: fields.DeliveryID, Message: message, DedupeKey: dedupeKey, Replaces: fields.Replaces}, true
}

type taskLedger struct {
	mu        sync.Mutex
	published []rigTask
	stored    map[string]string
	minted    int
}

func (l *taskLedger) refuse(task rigTask) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.published = append(l.published, task)
}

func (l *taskLedger) store(task rigTask, holder string) (rigTask, string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	task.Holder = holder
	key := holder + "\x00" + task.DedupeKey
	if event, repeat := l.stored[key]; repeat {
		l.published = append(l.published, task)
		return task, event, true
	}
	if l.stored == nil {
		l.stored = map[string]string{}
	}
	l.minted++
	event := fmt.Sprintf("event-%d", l.minted)
	l.stored[key] = event
	task.EventID = event
	l.published = append(l.published, task)
	return task, event, false
}

func TestTaskLedgerRepeatsAnswerWithTheStoredEventID(t *testing.T) {
	t.Parallel()

	var ledger taskLedger
	task := rigTask{DeliveryID: "row-1", DedupeKey: "row-1"}
	first, event, duplicate := ledger.store(task, "holder")
	if duplicate || event == "" || first.EventID != event {
		t.Fatalf("first publish = %+v, answer %q, duplicate %t; want a newly stored event", first, event, duplicate)
	}

	repeat, answer, duplicate := ledger.store(task, "holder")
	attempts := ledger.all()
	if !duplicate || answer != event || repeat.EventID != "" || len(attempts) != 2 || attempts[1] != repeat {
		t.Fatalf("repeat publish = %+v, answer %q, duplicate %t, ledger %+v; want answer %q and an attempt with no new event", repeat, answer, duplicate, attempts, event)
	}
}

func (l *taskLedger) to(token claim.Token) []rigTask {
	l.mu.Lock()
	defer l.mu.Unlock()
	var sent []rigTask
	for _, task := range l.published {
		if task.Claim == token {
			sent = append(sent, task)
		}
	}
	return sent
}

func (l *taskLedger) all() []rigTask {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]rigTask(nil), l.published...)
}

func (l *taskLedger) eventOf(delivery string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.published) - 1; i >= 0; i-- {
		if task := l.published[i]; task.DeliveryID == delivery && task.EventID != "" {
			return task.EventID
		}
	}
	return ""
}

type rigTasks struct {
	taskLedger
	answerMu sync.Mutex
	holder   func(claim.Token) (string, bool)
	answer   func(rigTask) (string, error)
	gate     *publishGate
}

var _ notify.TaskPublisher = (*rigTasks)(nil)

func (p *rigTasks) PublishStored(ctx context.Context, topic, message string, payload any, dedupeKey string) (notify.Stored, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return notify.Stored{}, err
	}
	task, ok := taskOf(topic, message, encoded, dedupeKey)
	if !ok {
		return notify.Stored{}, fmt.Errorf("the rig's listener was published %q on %s, which carries no task", message, topic)
	}
	p.answerMu.Lock()
	gate, answer, holderOf := p.gate, p.answer, p.holder
	p.answerMu.Unlock()
	gated := gate != nil && (gate.claim == "" || gate.claim == task.Claim)
	if gated && !gate.answerHeld {
		if !gate.pass(ctx, task) {
			return notify.Stored{}, ctx.Err()
		}
	}
	holder, held := "", false
	if holderOf != nil {
		holder, held = holderOf(task.Claim)
	}
	if answer != nil {
		if holder, err = answer(task); err != nil {
			p.refuse(task)
			return notify.Stored{}, err
		}
		held = true
	}
	if !held {
		p.refuse(task)
		return notify.Stored{}, notify.ErrNoHolder
	}
	stored, event, repeat := p.store(task, holder)
	if gated && gate.answerHeld {
		if !gate.pass(ctx, stored) {
			return notify.Stored{}, ctx.Err()
		}
	}
	return notify.Stored{Holder: holder, EventID: event, Duplicate: repeat}, nil
}

func (g *publishGate) pass(ctx context.Context, task rigTask) bool {
	select {
	case g.entered <- task.DeliveryID:
	default:
	}
	select {
	case g.stored <- task:
	default:
	}
	select {
	case <-g.release:
		return true
	case <-ctx.Done():
		return false
	}
}

func (p *rigTasks) answerWith(answer func(rigTask) (string, error)) {
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	p.answer = answer
}

func (p *rigTasks) refuseAsUnheld() {
	p.answerWith(func(rigTask) (string, error) { return "", notify.ErrNoHolder })
}

type publishGate struct {
	claim      claim.Token
	answerHeld bool
	entered    chan string
	stored     chan rigTask
	release    chan struct{}
}

func (p *rigTasks) holdPublishes() *publishGate { return p.holdPublishesTo("") }

func (p *rigTasks) holdPublishesTo(token claim.Token) *publishGate { return p.gateOf(token, false) }

func (p *rigTasks) holdAnswersTo(token claim.Token) *publishGate { return p.gateOf(token, true) }

func (p *rigTasks) gateOf(token claim.Token, answerHeld bool) *publishGate {
	gate := &publishGate{claim: token, answerHeld: answerHeld, entered: make(chan string, 64), stored: make(chan rigTask, 64),
		release: make(chan struct{}, 8)}
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	p.gate = gate
	return gate
}

func supervisorTasks(sup *supervisor) *rigTasks {
	return &rigTasks{holder: supervisorHolder(sup)}
}

func supervisorHolder(sup *supervisor) func(claim.Token) (string, bool) {
	return func(token claim.Token) (string, bool) {
		m, ok := sup.supervisedMember(token)
		if !ok {
			return "", false
		}
		return m.machine.Claim().Session, true
	}
}

func (p *rigTasks) heldThrough(sup *supervisor) {
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	p.holder = supervisorHolder(sup)
}

func machineTasks(machine func() *supervise.Machine) *rigTasks {
	return &rigTasks{holder: func(token claim.Token) (string, bool) {
		m := machine()
		if m == nil {
			return "", false
		}
		held := m.Claim()
		if held.Token != token {
			return "", false
		}
		return held.Session, true
	}}
}

func tasksOf(sup *supervisor) *rigTasks {
	return sup.deps.Tasks.(*rigTasks)
}

func envoyCard(eventID string) shimwire.Raw {
	frame, err := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "custom", "customType": "envoy-message", "details": map[string]string{"event_id": eventID}}})
	if err != nil {
		panic(err)
	}
	return shimwire.Raw{Type: "message_end", JSON: frame}
}

func workedAnswer() shimwire.Raw {
	frame, err := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "assistant", "provider": workedProvider, "model": workedModel, "stopReason": "stop"}})
	if err != nil {
		panic(err)
	}
	return shimwire.Raw{Type: "message_end", JSON: frame}
}

const (
	workedProvider = "anthropic"
	workedModel    = "claude"
)

func workedAnswered(token claim.Token, generation uint64) supervise.StreamAnswered {
	return supervise.StreamAnswered{Claim: token, Model: workedProvider + "/" + workedModel, StopReason: "stop", Generation: generation}
}

func tookAndWorked(token claim.Token, generation uint64, eventID string) []supervise.Event {
	return []supervise.Event{
		supervise.StreamCardTaken{Claim: token, EventID: eventID},
		supervise.StreamTurnStart{Claim: token},
		workedAnswered(token, generation),
		supervise.StreamTurnEnd{Claim: token},
	}
}
