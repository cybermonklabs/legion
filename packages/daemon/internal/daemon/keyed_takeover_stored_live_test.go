//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	keyedTakeoverStoredHold   = 45 * time.Second
	keyedTakeoverStoredSettle = 15 * time.Second
)

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestATakeoverCopyAndANewerCopyStoredBeforeItsReceiptReachTheNewPaneOnceLive(t *testing.T) {
	p := newKeyedTaskPane(t)
	nonce := "KEYED-TAKEOVER-STORED-" + randomSuffix(t)
	began := time.Now()
	first := p.stored()
	former, before := first.Session, first.Generation
	frozen := p.freezePane()
	killed := false
	t.Cleanup(func() {
		if !killed {
			keyedTakeoverKill(frozen)
		}
	})

	p.deliver(nonce)
	stored := p.awaitUnreadPublish(nonce, former)
	if testwait.Holds(2*time.Second, 50*time.Millisecond, func() bool { _, taken := p.cardAfter(0, stored.EventID); return taken }) {
		t.Fatalf("setup: frozen session %s took card %s of %s", former, stored.EventID, stored.DeliveryID)
	}
	p.note("the listener stored %s under key %s as event %s for frozen session %s at generation %d; no card of it reached the pane",
		stored.DeliveryID, stored.DedupeKey, stored.EventID, former, stored.Generation)

	if status, body := p.operatorWithin(3*time.Minute, "suspend", nil); status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("setup: operator suspend of %s returned %d %s", p.token, status, body)
	}
	if !testwait.Holds(3*time.Minute, 100*time.Millisecond, func() bool {
		pane := p.rt.current(p.token)
		return p.stored().State == supervise.StateSuspended && (pane == nil || !pane.running())
	}) {
		t.Fatalf("setup: %s did not reach suspended with its shim gone: state %s", p.token, p.stored().State)
	}
	keyedTakeoverKill(frozen)
	killed = true
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool { return keyedTakeoverGone(frozen) }) {
		t.Fatalf("setup: the frozen processes %v of session %s did not end after SIGKILL", frozen, former)
	}
	if d := p.stored().Pending; d == nil || d.ID != stored.DeliveryID || d.EventID != stored.EventID || !d.ConfirmedAt.IsZero() {
		t.Fatalf("setup: the suspended claim must still owe %s unconfirmed under event %s: pending %s", stored.DeliveryID, stored.EventID, keyedTaskPendingText(d))
	}
	if status, body := p.operatorWithin(time.Minute, "forget-session", api.ForgetSessionRequest{Session: former}); status != http.StatusOK {
		t.Fatalf("setup: operator forget-session of %s returned %d %s", former, status, body)
	}
	if c := p.stored(); c.Session != "" || c.Abandoned.Session != former {
		t.Fatalf("setup: after forget-session the claim records session %q and abandoned %q, want none and %s", c.Session, c.Abandoned.Session, former)
	}
	p.note("session %s was killed without reading event %s; the operator suspended %s and forgot the session", former, stored.EventID, p.token)

	publish := &keyedTakeoverGate{delivery: stored.DeliveryID, after: before, open: make(chan struct{})}
	var publishOnce sync.Once
	var opened time.Time
	openPublish := func() { publishOnce.Do(func() { opened = publish.release() }) }
	t.Cleanup(openPublish)
	hold := keyedTaskGate(publish.hold)
	p.publish.gate.Store(&hold)
	receipt := &keyedTakenGate{token: p.token, event: stored.EventID, open: make(chan struct{}), reached: make(chan struct{})}
	t.Cleanup(func() { receipt.release() })
	decide := receipt.before
	p.decide.Store(&decide)
	start := keyedTakeoverLines(t, p.rpcLog)
	launched := len(p.rt.LaunchesOf(p.token))
	if status, body := p.operatorWithin(time.Minute, "resume", nil); status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("setup: operator resume of %s returned %d %s", p.token, status, body)
	}
	if !testwait.Holds(time.Minute, 20*time.Millisecond, func() bool {
		pane := p.rt.current(p.token)
		return len(p.rt.LaunchesOf(p.token)) > launched && pane != nil && pane.running()
	}) {
		t.Fatalf("setup: the resume of %s started no pane", p.token)
	}
	var c supervise.Claim
	if !testwait.Holds(keyedTakeoverBoot, 100*time.Millisecond, func() bool {
		c = p.stored()
		return c.Session != "" && c.Session != former && c.Generation > before
	}) {
		t.Fatalf("setup: no fresh session registered for %s after the resume: session %q generation %d", p.token, c.Session, c.Generation)
	}
	p.session = c.Session
	p.note("session %s registered for %s at generation %d, replacing %s", p.session, p.token, c.Generation, former)

	var card keyedTaskCard
	if !testwait.Holds(keyedTakeoverBoot, 50*time.Millisecond, func() bool {
		var ok bool
		card, ok = p.cardAfter(start, stored.EventID)
		return ok
	}) {
		status, holder := p.roleHolder()
		t.Fatalf("setup: session %s took no card of event %s within %s; superseding publications held: %s; role holder %d %+v; pending %s",
			p.session, stored.EventID, keyedTakeoverBoot, publish, status, holder, keyedTaskPendingText(p.stored().Pending))
	}
	if card.key == "" || keyedTaskStamped(card.key, stored.DedupeKey) || !strings.Contains(card.key, "agent.takeover.") {
		p.note("the takeover copy %s reached session %s with dedupe key %q, not the snapshot listener's agent.takeover key; the count below does not depend on it", stored.EventID, p.session, card.key)
	}
	select {
	case <-receipt.reached:
	case <-time.After(15 * time.Second):
		t.Fatalf("setup: the daemon received no take of event %s within 15s of RPC line %d; superseding publications held: %s", stored.EventID, card.line, publish)
	}
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool { return publish.held() > 0 }) {
		t.Fatalf("setup: UNKNOWN order: while the daemon's receipt of take %s was held before its decision, it made no publication of %s at a generation above %d within 10s, so this seam cannot store a newer copy before that receipt; pending %s",
			stored.EventID, stored.DeliveryID, before, keyedTaskPendingText(p.stored().Pending))
	}
	openPublish()
	var newer paneTask
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		for _, task := range p.envoy.tasksTo(p.token) {
			if task.DeliveryID == stored.DeliveryID && task.Generation > before && task.Status != 0 {
				newer = task
				return true
			}
		}
		return false
	}) {
		t.Fatalf("setup: the listener answered no publication of %s at a generation above %d within 10s of its release; %s", stored.DeliveryID, before, publish)
	}
	if newer.Status != http.StatusOK || newer.Duplicate || newer.EventID == "" || newer.EventID == stored.EventID || newer.Holder != p.session {
		t.Fatalf("setup: the listener answered the newer publication of %s (generation %d, key %s) with status %d holder %q event %q duplicate %t; this case needs a distinct copy stored for session %s",
			stored.DeliveryID, newer.Generation, newer.DedupeKey, newer.Status, newer.Holder, newer.EventID, newer.Duplicate, p.session)
	}
	applied := receipt.release()
	reached := receipt.reachedAt()
	p.note("order: RPC line %d: session %s accepted takeover copy %s (key %s); the daemon received that take at %s and held it before its decision; %s; the listener stored the newer copy %s (generation %d, key %s) for session %s from a forward begun at %s, and its answer was recorded before the held receipt was released at %s",
		card.line, p.session, stored.EventID, card.key, reached.UTC().Format(time.RFC3339Nano), publish, newer.EventID, newer.Generation, newer.DedupeKey,
		p.session, newer.At.UTC().Format(time.RFC3339Nano), applied.UTC().Format(time.RFC3339Nano))
	if opened.IsZero() || reached.After(opened) || newer.At.Before(opened) || applied.Before(newer.At) {
		t.Fatalf("setup: the forced order did not hold: take received %s, publication released %s, newer copy answered %s, take applied %s",
			reached.UTC().Format(time.RFC3339Nano), opened.UTC().Format(time.RFC3339Nano), newer.At.UTC().Format(time.RFC3339Nano), applied.UTC().Format(time.RFC3339Nano))
	}

	if !testwait.Holds(keyedTaskDrainWindow, 100*time.Millisecond, func() bool {
		d := p.stored().Pending
		return (d == nil || d.ID != stored.DeliveryID) && p.model.turnsHolding(nonce) > 0 && !keyedTaskRunOpen(readMidTurnFrames(t, p.rpcLog))
	}) {
		t.Fatalf("drain: session %s did not answer and retire %s: pending %s, model requests carrying it %d, task cards %v",
			p.session, stored.DeliveryID, keyedTaskPendingText(p.stored().Pending), p.model.turnsHolding(nonce), keyedTaskMarkerCards(t, p.rpcLog, nonce, start))
	}
	testwait.Holds(keyedTakeoverStoredSettle, 100*time.Millisecond, func() bool {
		return len(keyedTaskMarkerCards(t, p.rpcLog, nonce, start)) > 1 && !keyedTaskRunOpen(readMidTurnFrames(t, p.rpcLog))
	})
	if !testwait.Holds(keyedTaskDrainWindow, 100*time.Millisecond, func() bool { return !keyedTaskRunOpen(readMidTurnFrames(t, p.rpcLog)) }) {
		t.Fatalf("drain: a run of session %s was still open %s after %s retired", p.session, keyedTakeoverStoredSettle, stored.DeliveryID)
	}
	cards := keyedTaskMarkerCards(t, p.rpcLog, nonce, start)
	requests := p.model.turnsHolding(nonce)
	p.note("after the drain session %s holds %d cards carrying %s (%v); %d model requests carried it; pending %s",
		p.session, len(cards), stored.DeliveryID, cards, requests, keyedTaskPendingText(p.stored().Pending))
	p.noteTakeoverRecords(stored.DeliveryID, began)

	p.confirmedFirstControl(1)
	if control := keyedTaskMarkerCards(t, p.rpcLog, "KEYED-CONTROL-", start); len(control) < 2 {
		t.Fatalf("setup: the same-pane control brought a retry card, but the task-marker reader of the pane RPC log found %d control cards (%v), want 2: it cannot count a second card", len(control), control)
	}
	if len(cards) != 1 {
		t.Fatalf("FAIL takeover-stored-newer-copy-reached: session %s accepted takeover copy %s of %s (key %s) at RPC line %d; the listener stored the newer copy %s (generation %d, key %s) for it before the daemon applied that take; %d cards carrying the task reached the pane (%v) and %d model requests carried it; want the one card",
			p.session, stored.EventID, stored.DeliveryID, card.key, card.line, newer.EventID, newer.Generation, newer.DedupeKey, len(cards), cards, requests)
	}
}

type keyedTakenGate struct {
	token   claim.Token
	event   string
	open    chan struct{}
	reached chan struct{}

	mu       sync.Mutex
	at       time.Time
	released time.Time
	once     sync.Once
	opened   sync.Once
}

func (g *keyedTakenGate) before(token claim.Token, ev supervise.Event) {
	taken, ok := ev.(supervise.StreamCardTaken)
	if !ok || token != g.token || taken.EventID != g.event {
		return
	}
	g.once.Do(func() {
		g.mu.Lock()
		g.at = time.Now()
		g.mu.Unlock()
		close(g.reached)
	})
	select {
	case <-g.open:
	case <-time.After(keyedTakeoverStoredHold):
	}
}

func (g *keyedTakenGate) release() time.Time {
	g.opened.Do(func() {
		g.mu.Lock()
		g.released = time.Now()
		g.mu.Unlock()
		close(g.open)
	})
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.released
}

func (g *keyedTakenGate) reachedAt() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.at
}

type keyedTaskMarkerCard struct {
	line    int
	eventID string
	key     string
}

func (c keyedTaskMarkerCard) String() string {
	return fmt.Sprintf("line %d event %s key %s", c.line, c.eventID, c.key)
}

func keyedTaskMarkerCards(t *testing.T, path, marker string, after int) []keyedTaskMarkerCard {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cards []keyedTaskMarkerCard
	for i, raw := range bytes.Split(body, []byte{'\n'}) {
		if i+1 <= after || !bytes.Contains(raw, []byte(marker)) {
			continue
		}
		var f struct {
			Type    string `json:"type"`
			Message struct {
				Role       string `json:"role"`
				CustomType string `json:"customType"`
				Details    struct {
					EventID   string `json:"event_id"`
					DedupeKey string `json:"dedupe_key"`
				} `json:"details"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &f) != nil || f.Type != "message_end" || f.Message.Role != "custom" || f.Message.CustomType != "envoy-message" {
			continue
		}
		cards = append(cards, keyedTaskMarkerCard{line: i + 1, eventID: f.Message.Details.EventID, key: f.Message.Details.DedupeKey})
	}
	return cards
}
