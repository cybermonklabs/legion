//go:build e2e

package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestARefusalOfARenewedKeyBeforeConfirmationLeavesTheTaskOwedLive(t *testing.T) {
	p := newKeyedTaskPane(t)
	nonce := "KEYED-RENEWED-" + randomSuffix(t)
	p.coolRouteFor(1, 12*time.Second)
	first := p.takeHeld(nonce, func() { p.deliver(nonce) })
	p.releasePublish(first.held)
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		d := p.stored().Pending
		return d == nil || d.ID != first.delivery || !d.ConfirmedAt.IsZero()
	}) {
		t.Fatalf("setup: %s was neither confirmed nor retired after its publish answer", first.delivery)
	}
	first.report.release <- struct{}{}
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { status, _ := p.front.answer(first.report); return status != 0 }) {
		t.Fatalf("setup: the daemon did not answer the refusal of %s after its confirmation", first.delivery)
	}
	p.coolRouteFor(2, time.Minute)
	r := p.takeHeldWithin(nonce, keyedTaskRetryWindow, func() {})
	if r.delivery != first.delivery || r.held.task.DedupeKey == first.held.task.DedupeKey || r.held.task.DedupeKey == r.delivery {
		t.Fatalf("setup: the retry copy of %s went under key %s; want a renewed key unlike the first copy's %s and the delivery ID",
			r.delivery, r.held.task.DedupeKey, first.held.task.DedupeKey)
	}
	p.note("same-run control: the refusal of %s after confirmation brought its retry copy under renewed key %s (first copy %s)",
		r.delivery, r.held.task.DedupeKey, first.held.task.DedupeKey)
	r = p.refuseHeld(r)
	if !testwait.Holds(keyedTaskRetryWindow+time.Minute, 100*time.Millisecond, func() bool { return len(p.cards(r.delivery)) > 2 }) {
		p.note("after the publish answer: pending %s; cards of %s: %d", keyedTaskPendingText(p.stored().Pending), r.delivery, len(p.cards(r.delivery)))
		t.Fatalf("FAIL refusal-before-confirmation-renewed-key: the daemon received the refusal of %s under renewed key %s before that copy's publish answer, and session %s received no further card",
			r.delivery, r.held.task.DedupeKey, p.session)
	}
	p.note("a further card of %s reached session %s after the refusal under renewed key %s", r.delivery, p.session, r.held.task.DedupeKey)
}

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestARefusalBeforeConfirmationSurvivesADaemonRestartLive(t *testing.T) {
	p := newKeyedTaskPane(t)
	nonce := "KEYED-RESTART-" + randomSuffix(t)
	p.coolRouteFor(1, 12*time.Second)
	r := p.takeHeld(nonce, func() { p.deliver(nonce) })
	r.report.release <- struct{}{}
	if !testwait.Holds(2*time.Second, 20*time.Millisecond, func() bool { return p.front.forwarded(r.report) }) {
		t.Fatalf("setup: the front did not hand the refusal of %s to the daemon", r.delivery)
	}
	testwait.Holds(time.Second, 20*time.Millisecond, func() bool { status, _ := p.front.answer(r.report); return status != 0 })
	status, _ := p.front.answer(r.report)
	p.note("the daemon received the plugin's refusal of %s while its publish answer was held; it had answered the refusal before the restart: %t (status %d)",
		r.delivery, status != 0, status)
	if d := p.stored().Pending; d == nil || d.ID != r.delivery || !d.ConfirmedAt.IsZero() {
		t.Fatalf("setup: %s must be unconfirmed when the daemon stops: pending %s", r.delivery, keyedTaskPendingText(d))
	}
	p.restartDaemon()
	if !r.held.abandoned.Load() {
		t.Fatalf("setup: the stopped daemon's publish of %s was not abandoned", r.delivery)
	}
	if !testwait.Holds(keyedTaskRetryWindow, 100*time.Millisecond, func() bool { return len(p.cardsCarrying(nonce)) > 1 }) {
		p.note("after the restart: pending %s; cards carrying %s: %d", keyedTaskPendingText(p.stored().Pending), r.delivery, len(p.cardsCarrying(nonce)))
		control := "KEYED-DIRECT-CONTROL-" + randomSuffix(t)
		p.sendDirect(control)
		if !testwait.Holds(keyedTaskDrainWindow, 100*time.Millisecond, func() bool { return p.model.turnsHolding(control) == 1 }) {
			t.Fatalf("setup: the same pane did not work the direct control after the cutover")
		}
		p.note("same-end control: a direct Envoy message made one model request in session %s while the task stayed pending", p.session)
		t.Fatalf("FAIL refusal-before-confirmation-restart: the daemon received the refusal of %s under key %s (answered before the restart: %t), restarted before its publish answer, and session %s received no recovery of it within %s",
			r.delivery, r.held.task.DedupeKey, status != 0, p.session, keyedTaskRetryWindow)
	}
	if !testwait.Holds(keyedTaskDrainWindow, 100*time.Millisecond, func() bool {
		return !keyedTaskRunOpen(readMidTurnFrames(t, p.rpcLog)) && p.model.turnsHolding(nonce) > 0 && p.stored().Pending == nil
	}) {
		t.Fatalf("drain: the recovery of %s did not run and retire: pending %s", r.delivery, keyedTaskPendingText(p.stored().Pending))
	}
	if testwait.Holds(liveSettle, 50*time.Millisecond, func() bool { return len(p.cardsCarrying(nonce)) > 2 }) || len(p.cardsCarrying(nonce)) != 2 {
		t.Fatalf("drain: %d cards carried %s, want its first card and one startup recovery", len(p.cardsCarrying(nonce)), r.delivery)
	}
}

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestARefusalThePreviousDaemonAlreadyAcknowledgedIsReofferedLive(t *testing.T) {
	p := newKeyedTaskPane(t)
	nonce := "KEYED-PRIOR-ACK-" + randomSuffix(t)
	cooledUntil := p.coolRouteFor(1, 12*time.Second)
	r := p.takeHeld(nonce, func() { p.deliver(nonce) })
	r.report.acknowledgeAsPredecessor.Store(true)
	r.report.release <- struct{}{}
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		status, _ := p.front.answer(r.report)
		return status == http.StatusOK
	}) {
		t.Fatal("setup: the real plugin did not receive the predecessor's success response")
	}
	before := p.stored()
	if before.Pending == nil || before.Pending.ID != r.delivery || !before.Pending.ConfirmedAt.IsZero() ||
		len(p.cardsCarrying(nonce)) != 1 || p.model.turnsHolding(nonce) != 0 {
		t.Fatalf("setup: the acknowledged report must leave %s unconfirmed while its publish result is held", r.delivery)
	}
	logs := &syncBuffer{}
	p.restartDaemonAfter(func() {
		outcomes := append(before.TurnOutcomes, supervise.TurnOutcome{
			Generation: r.report.Generation, Sequence: r.report.Sequence, Refused: true, Message: r.report.Message, Carried: r.report.Carried,
		})
		data, err := json.Marshal(outcomes)
		if err != nil {
			t.Fatal(err)
		}
		tag, err := p.st.Pool().Exec(t.Context(), `update claims set turn_outcomes=$2::jsonb where token=$1`,
			string(p.token), string(data))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("setup: persist the predecessor's outcome: %d rows, %v", tag.RowsAffected(), err)
		}
		if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool { return time.Now().After(cooledUntil) }) {
			t.Fatal("setup: the model route did not finish cooling before the replacement could be sent")
		}
	}, slog.NewJSONHandler(logs, nil))
	if !r.held.abandoned.Load() {
		t.Fatalf("setup: the stopped daemon's publish of %s was not abandoned", r.delivery)
	}
	if !testwait.Holds(keyedTaskRetryWindow, 100*time.Millisecond, func() bool {
		return len(p.cardsCarrying(nonce)) > 1 && p.model.turnsHolding(nonce) == 1 && p.stored().Pending == nil
	}) {
		t.Fatalf("FAIL already-acknowledged-refusal-not-reoffered: %d cards, %d model requests; pending %s",
			len(p.cardsCarrying(nonce)), p.model.turnsHolding(nonce), keyedTaskPendingText(p.stored().Pending))
	}
	testwait.Holds(liveSettle, 50*time.Millisecond, func() bool { return len(p.cardsCarrying(nonce)) > 2 })
	cards := p.cards(r.delivery)
	if len(p.cardsCarrying(nonce)) != 2 || len(cards) != 2 || cards[1].Replaces != r.delivery ||
		cards[1].EventID == r.first.EventID || p.model.turnsHolding(cards[1].EventID) != 1 {
		t.Fatalf("the original card and its separately identified replacement did not reach the pane exactly once: %d task cards, %d model requests",
			len(cards), p.model.turnsHolding(nonce))
	}
	p.front.mu.Lock()
	count := 0
	for _, report := range p.front.seen {
		if report.Generation == r.report.Generation && report.Sequence == r.report.Sequence {
			count++
		}
	}
	p.front.mu.Unlock()
	if count != 1 || p.front.asks.Load() != 0 {
		t.Fatalf("recovery replayed the accepted report or asked for the task: %d matching reports, %d asks", count, p.front.asks.Load())
	}
	logged := false
	for _, line := range strings.Split(logs.String(), "\n") {
		var entry struct {
			Claim string `json:"claim"`
			Key   string `json:"key"`
			Msg   string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Claim == string(p.token) &&
			entry.Key == r.report.Carried && strings.Contains(entry.Msg, "re-offering an unconfirmed task") {
			logged = true
			break
		}
	}
	if !logged {
		t.Fatalf("the restarted daemon did not name %s and key %s on its re-offer", p.token, r.report.Carried)
	}
	p.note("one visible startup replacement of %s (%s) reached the pane after the predecessor acknowledgement and without replaying the outcome",
		r.delivery, r.report.Carried)
}
