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

// The daemon gives each task to its agent as an Envoy message published to the role the claim
// holds (supervise's Deps.Tasks), and learns the agent took it from the card's message_end on the
// worker stream, which names the event id the publish was answered with. A rig stands in for the
// listener's publish route in one of two ways: in process, as the supervisor's Deps.Tasks
// (rigTasks), for a rig that builds its supervisor itself; or over HTTP, at the configuration's
// envoy_url (noticeListener's tasks), for a rig that boots the daemon. Either records every task
// published (rigTask) and stores each first publish of a key for its holder under an event id of
// its own, which the rig's agent names in the card it writes (envoyCard).

// rigTask is one task the daemon published to a claim's role, as a rig's stand-in for the
// listener recorded it: the claim the role topic names, the delivery its payload names, its text,
// its dedupe key, the holder the stand-in answered, and the event id of the message it stored, ""
// for a repeat of a key the holder already holds and for a publish the stand-in refused.
type rigTask struct {
	Claim      claim.Token
	DeliveryID string
	Message    string
	DedupeKey  string
	Replaces   string
	Holder     string
	EventID    string
}

// taskOf reads a publish as a task: one on a role topic (notify.RoleTopicPrefix) whose payload
// names a delivery (supervise's taskPayload). Every other publish is a notice.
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

// taskLedger records each publish attempt and the event ID stored under each key for each holder.
// The repeat answer identifies the standing card, as PublishStored requests with Envoy-Reads: key-taken.
type taskLedger struct {
	mu        sync.Mutex
	published []rigTask
	stored    map[string]string
	minted    int
}

// refuse records task as a publish the stand-in refused.
func (l *taskLedger) refuse(task rigTask) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.published = append(l.published, task)
}

// store records task as published to holder and answers what the listener stores: the stored
// task (its EventID set where the publish stored a message), and the answer's event id and repeat
// mark.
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

// to is every task published to token's role, refused or not, in order.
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

// all is every task published, refused or not, in order.
func (l *taskLedger) all() []rigTask {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]rigTask(nil), l.published...)
}

// eventOf is the event id of the newest message stored for delivery, "" where none is.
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

// rigTasks stands in for the listener's publish route in process (supervise's Deps.Tasks,
// notify.HTTPPublisher.PublishStored): it answers each task with the holder its holder function
// names for the claim's role, or the listener's refusal of a role no live session holds
// (notify.ErrNoHolder) where it names none, unless answer says otherwise.
type rigTasks struct {
	taskLedger
	// answerMu guards holder, answer and gate.
	answerMu sync.Mutex
	holder   func(claim.Token) (string, bool)
	answer   func(rigTask) (string, error)
	// gate holds publishes at the door until the test lets them through, nil for none
	// (holdPublishes).
	gate *publishGate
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

// pass records task as at the gate (entered, stored) and waits for the test to let it through,
// false where ctx ended first.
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

// answerWith makes answer decide every later publish: the holder it names, or the error it
// returns, which refuses the publish.
func (p *rigTasks) answerWith(answer func(rigTask) (string, error)) {
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	p.answer = answer
}

// refuseAsUnheld makes the listener refuse publishes until the role has a holder again.
func (p *rigTasks) refuseAsUnheld() {
	p.answerWith(func(rigTask) (string, error) { return "", notify.ErrNoHolder })
}

// publishGate holds each publish it gates until the test lets it through (a send on release lets
// one through, its close every one), and says which delivery reached it (entered, and stored with
// the whole task), so a test can land an event while a send is in flight. It gates the publishes
// to claim's role, or every publish where claim is "". A gate that holds publishes at the door
// (holdPublishes) stores nothing until it lets one through; one that holds answers
// (holdAnswersTo) stores the task for its holder first, so stored names the event id its card
// names, and holds only the answer that reaches the daemon. entered and stored keep the first 64
// that reached the gate and drop the rest, so a test that reads none of them holds no publish on
// them.
type publishGate struct {
	claim      claim.Token
	answerHeld bool
	entered    chan string
	stored     chan rigTask
	release    chan struct{}
}

// holdPublishes gates every later publish at the door (publishGate).
func (p *rigTasks) holdPublishes() *publishGate { return p.holdPublishesTo("") }

// holdPublishesTo gates every later publish to token's role at the door (publishGate).
func (p *rigTasks) holdPublishesTo(token claim.Token) *publishGate { return p.gateOf(token, false) }

// holdAnswersTo stores every later publish to token's role and holds the answer to it (publishGate).
func (p *rigTasks) holdAnswersTo(token claim.Token) *publishGate { return p.gateOf(token, true) }

func (p *rigTasks) gateOf(token claim.Token, answerHeld bool) *publishGate {
	gate := &publishGate{claim: token, answerHeld: answerHeld, entered: make(chan string, 64), stored: make(chan rigTask, 64),
		release: make(chan struct{}, 8)}
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	p.gate = gate
	return gate
}

// supervisorTasks is the in-process stand-in for a rig's supervisor: a claim's role is held by
// the session its machine holds, as the claim's own agent registers its role with Envoy, and a
// claim the supervisor does not supervise has no holder (supervisorHolder).
func supervisorTasks(sup *supervisor) *rigTasks {
	return &rigTasks{holder: supervisorHolder(sup)}
}

// supervisorHolder names the holder of a claim's role from sup's machine of the claim. It reads
// the machine as the decision in flight leaves it (supervise.Machine.Claim): the publish runs on
// the send's own goroutine, and the decision that started the send may be the one that
// registered the session.
func supervisorHolder(sup *supervisor) func(claim.Token) (string, bool) {
	return func(token claim.Token) (string, bool) {
		m, ok := sup.supervisedMember(token)
		if !ok {
			return "", false
		}
		return m.machine.Claim().Session, true
	}
}

// heldThrough makes sup's machines name the holders of every later publish, keeping what the
// stand-in recorded: a rig that restarts copies its supervisor's deps onto the next one, as a
// restarted daemon publishes to the same listener.
func (p *rigTasks) heldThrough(sup *supervisor) {
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	p.holder = supervisorHolder(sup)
}

// machineTasks is the in-process stand-in for a rig that builds one machine itself: the claim's
// role is held by the session held by the machine that machine answers.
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

// tasksOf is the in-process stand-in a rig gave its supervisor (supervisorTasks).
func tasksOf(sup *supervisor) *rigTasks {
	return sup.deps.Tasks.(*rigTasks)
}

// envoyCard is the message_end Oh My Pi writes for an Envoy card its session took (pi-envoy's
// handCard): a custom message of type envoy-message whose details name the Envoy message by
// event_id, the event id the daemon's publish was answered with. The worker stream reads it as
// the agent's take of that task (stream.CardTaken). It carries no text of the card.
func envoyCard(eventID string) shimwire.Raw {
	frame, err := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "custom", "customType": "envoy-message", "details": map[string]string{"event_id": eventID}}})
	if err != nil {
		panic(err)
	}
	return shimwire.Raw{Type: "message_end", JSON: frame}
}

// workedAnswer is the assistant message_end a run that worked a task writes before its agent_end:
// the model's answer, stopped as a reply stops. A turn that took a task and ends with no answer
// left the task unread, as a run Oh My Pi ends before its first request does (a cost cap, no
// route), and the daemon keeps the task (supervise's turnLeftTaskUnworked).
func workedAnswer() shimwire.Raw {
	frame, err := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "assistant", "provider": workedProvider, "model": workedModel, "stopReason": "stop"}})
	if err != nil {
		panic(err)
	}
	return shimwire.Raw{Type: "message_end", JSON: frame}
}

// workedProvider and workedModel name the model whose answer workedAnswer and tookAndWorked carry.
const (
	workedProvider = "anthropic"
	workedModel    = "claude"
)

// workedAnswered is the event the stream makes of workedAnswer for token's launch generation
// (supervise.StreamAnswered): the machine takes an answer of a launch of the claim's session alone.
func workedAnswered(token claim.Token, generation uint64) supervise.StreamAnswered {
	return supervise.StreamAnswered{Claim: token, Model: workedProvider + "/" + workedModel, StopReason: "stop", Generation: generation}
}

// tookAndWorked is the stream's events of an agent of token's launch generation that takes the
// task the daemon published under eventID and works it in one turn: the card it writes
// (supervise.StreamCardTaken), which opens the task's turn on a claim out of one, the run's start,
// the model's answer (workedAnswered), and the run's end, the last of the turn.
func tookAndWorked(token claim.Token, generation uint64, eventID string) []supervise.Event {
	return []supervise.Event{
		supervise.StreamCardTaken{Claim: token, EventID: eventID},
		supervise.StreamTurnStart{Claim: token},
		workedAnswered(token, generation),
		supervise.StreamTurnEnd{Claim: token},
	}
}
