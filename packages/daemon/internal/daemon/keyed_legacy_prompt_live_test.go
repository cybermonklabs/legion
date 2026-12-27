//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const keyedLegacyHello = 5 * time.Second

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestAnUnrelatedTurnDoesNotSettleAPromptTheReleaseBeforeAcknowledgedPlantedLive(t *testing.T) {
	p := newKeyedTaskPane(t)
	pane := p.rt.current(p.token)
	oldShim, connected := p.rt.conns.Conn(p.token)
	if pane == nil || !pane.running() || !connected {
		t.Fatal("setup: no running pane with a shim connection before the cutover")
	}
	launch := p.stored().Generation
	p.d.stop()
	if !pane.running() {
		t.Fatalf("setup: pane PID %d did not outlive the daemon's stop", pane.pid)
	}
	legacy := p.plantAcknowledgedPrompt(launch)
	unrelated := "KEYED-UNRELATED-" + randomSuffix(t)
	p.model.holdTurn()
	p.sendDirect(unrelated)
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool { return p.model.turnsHolding(unrelated) == 1 }) {
		t.Fatalf("setup: the direct message %s started no turn whose model request the stand-in holds", unrelated)
	}
	p.note("with the daemon down, unrelated turn %s holds its model request in session %s at launch %d", unrelated, p.session, launch)

	p.d = startDaemonLogging(t, p.cfg, p.overrides, slog.New(p.daemon))
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		conn, ok := p.rt.conns.Conn(p.token)
		return ok && conn != oldShim
	}) {
		t.Fatal("setup: the pane's shim did not reconnect to the restarted daemon")
	}
	if c := p.stored(); c.Generation != launch || p.rt.current(p.token) != pane || len(p.rt.LaunchesOf(p.token)) != 1 {
		t.Fatalf("setup: the restart moved the claim to launch %d or another pane; the planted mark names launch %d", c.Generation, launch)
	}
	settledHeld := testwait.Holds(keyedLegacyHello, 100*time.Millisecond, func() bool { return p.legacySettled(legacy) && !p.legacyReached(legacy) })
	heldState := keyedTaskPendingText(p.stored().Pending)
	frames := readMidTurnFrames(t, p.rpcLog)
	before := 0
	if len(frames) > 0 {
		before = frames[len(frames)-1].line
	}
	p.model.releaseTurn()
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool { return p.runEndedAfter(before) }) {
		t.Fatalf("setup: the unrelated turn %s did not end after its model request was released", unrelated)
	}
	p.note("the unrelated turn ended after RPC line %d; %s while its model request was held: %s", before, legacy.id, heldState)

	settledAfter, reached := false, false
	testwait.Holds(keyedTaskRetryWindow, 100*time.Millisecond, func() bool {
		reached = p.legacyReached(legacy)
		settledAfter = !reached && p.legacySettled(legacy)
		return reached || settledAfter
	})
	if settledHeld || settledAfter || !reached {
		c := p.stored()
		p.note("after the unrelated turn: pending %s; settled while the unrelated request was held: %t; model requests carrying %s: %d; cards carrying it: %d",
			keyedTaskPendingText(c.Pending), settledHeld, legacy.id, p.model.turnsHolding(legacy.nonce), len(p.cardsCarrying(legacy.nonce)))
		p.cutoverControl()
		if !reached && !settledHeld && !settledAfter {
			t.Fatalf("FAIL legacy-prompt-not-offered: %s, the prompt launch %d acknowledged with no result, stayed owed and did not reach session %s within %s of the unrelated turn's end",
				legacy.id, launch, p.session, keyedTaskRetryWindow)
		}
		t.Fatalf("FAIL legacy-prompt-unrelated-turn: unrelated turn %s settled %s, the prompt launch %d acknowledged before the cutover, while no model request and no card carried it",
			unrelated, legacy.id, launch)
	}
	offers := p.cardsCarrying(legacy.nonce)
	p.note("%s reached session %s after the unrelated turn, in %d card(s); model requests carrying it: %d", legacy.id, p.session, len(offers), p.model.turnsHolding(legacy.nonce))
	if !testwait.Holds(keyedTaskDrainWindow, 100*time.Millisecond, func() bool {
		c := p.stored()
		return !p.legacyOwed(c.Pending, legacy) && !keyedTaskRunOpen(readMidTurnFrames(t, p.rpcLog))
	}) {
		t.Fatalf("drain: %s was not retired after the turn that carried it: pending %s", legacy.id, keyedTaskPendingText(p.stored().Pending))
	}
	if testwait.Holds(liveSettle, 50*time.Millisecond, func() bool { return len(p.cardsCarrying(legacy.nonce)) > 1 }) || len(p.cardsCarrying(legacy.nonce)) != 1 {
		t.Fatalf("drain: %d cards carried %s to session %s, want one offer", len(p.cardsCarrying(legacy.nonce)), legacy.id, p.session)
	}
}

type keyedTaskLegacy struct {
	id, nonce, mark, text string
}

func (p *keyedTaskPane) plantAcknowledgedPrompt(launch uint64) keyedTaskLegacy {
	p.t.Helper()
	l := newKeyedTaskLegacy(p.t)
	p.plantLegacy(launch, l)
	return l
}

func newKeyedTaskLegacy(t *testing.T) keyedTaskLegacy {
	t.Helper()
	l := keyedTaskLegacy{id: outboxDeliveryPrefix + "legacy-" + randomSuffix(t), nonce: "KEYED-LEGACY-" + randomSuffix(t)}
	l.mark = l.id + "." + strings.ToUpper(randomSuffix(t))
	l.text = "Legacy task " + l.nonce + ": answer with one word."
	return l
}

func (p *keyedTaskPane) plantLegacy(launch uint64, l keyedTaskLegacy) {
	p.t.Helper()
	now := time.Now()
	if err := p.st.PutDelivery(p.t.Context(), p.token, supervise.Delivery{
		ID: l.id, Task: l.text, Phase: phase.Accepting, Generation: 1, QueuedAt: now,
	}); err != nil {
		p.t.Fatalf("setup: write the legacy task %s: %v", l.id, err)
	}
	record, err := json.Marshal(map[string]any{"delivery": l.id, "generation": launch, "known": true})
	if err != nil {
		p.t.Fatal(err)
	}
	tag, err := p.st.Pool().Exec(p.t.Context(), `update pending_task_deliveries set delivered_at = $3, prompted = true, marked_by = $4, shim_record = $5::jsonb
		where claim_token = $1 and delivery_id = $2`, string(p.token), l.id, now, l.mark, string(record))
	if err != nil || tag.RowsAffected() != 1 {
		p.t.Fatalf("setup: write the release before's mark on %s: %d rows, %v", l.id, tag.RowsAffected(), err)
	}
	d := p.stored().Pending
	if d == nil || d.ID != l.id || d.AckedPromptGeneration != launch || !d.ConfirmedAt.IsZero() {
		p.t.Fatalf("setup: the store reads %s, want %s unconfirmed as the prompt launch %d acknowledged", keyedTaskPendingText(d), l.id, launch)
	}
	p.note("planted %s in the release before's columns: marked_by %s, shim_record %s; the store reads it as the prompt launch %d acknowledged", l.id, l.mark, record, launch)
}

func (p *keyedTaskPane) legacyOwed(d *supervise.Delivery, l keyedTaskLegacy) bool {
	return d != nil && (d.ID == l.id || strings.Contains(d.Task, l.nonce))
}

func (p *keyedTaskPane) legacySettled(l keyedTaskLegacy) bool {
	d := p.stored().Pending
	return !p.legacyOwed(d, l) || !d.ConfirmedAt.IsZero()
}

func (p *keyedTaskPane) legacyReached(l keyedTaskLegacy) bool {
	return len(p.cardsCarrying(l.nonce)) > 0 || p.model.turnsHolding(l.nonce) > 0
}

func (p *keyedTaskPane) cardsCarrying(nonce string) []keyedTaskCard {
	return p.cardsWhere(func(task paneTask) bool { return strings.Contains(task.Message, nonce) })
}

func (p *keyedTaskPane) sendDirect(message string) {
	p.t.Helper()
	body, err := json.Marshal(map[string]any{"target_session": p.session, "message": message, "source": "agent",
		"source_session": "keyed-task-peer", "idempotency_key": message})
	if err != nil {
		p.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(p.t.Context(), http.MethodPost, p.envoy.listener+"/v1/messages/send", bytes.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.envoy.client.Do(req)
	if err != nil {
		p.t.Fatalf("setup: send %s to session %s: %v", message, p.session, err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		p.t.Fatalf("setup: the listener answered the direct message to session %s with %d %s", p.session, resp.StatusCode, answer)
	}
}

func (p *keyedTaskPane) cutoverControl() {
	p.t.Helper()
	nonce := "KEYED-CONTROL-" + randomSuffix(p.t)
	p.deliver(nonce)
	var task paneTask
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		var stored bool
		task, stored = p.storedTask(nonce)
		return stored
	}) {
		p.t.Fatalf("setup: same-end control: the listener stored no copy of control task %s for session %s", nonce, p.session)
	}
	p.drain(task.DeliveryID, nonce, 1)
	p.note("same-end control: ordinary task %s reached session %s after the cutover and retired after its own model request", task.DeliveryID, p.session)
}
