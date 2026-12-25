//go:build e2e

package daemon

import (
	"testing"
	"time"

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
