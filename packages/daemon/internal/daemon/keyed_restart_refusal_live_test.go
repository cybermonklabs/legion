//go:build e2e

package daemon

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestARefusalAfterRestartOfACompletedAssignmentOffersItOnceLive(t *testing.T) {
	p := newKeyedTaskPaneOf(t, true)
	nonce := "KEYED-PHASE-" + randomSuffix(t)
	cooledUntil := p.coolRouteFor(1, 5*time.Second)
	var queued string
	r := p.takeHeld(nonce, func() {
		queued = queueMidTurnPhaseTask(t, &p.liveAgentProof, p.issueKey, "Phase task "+nonce+": answer with one word.")
	})
	d := p.stored().Pending
	if r.delivery != queued || d == nil || !d.PhaseAssignment {
		t.Fatalf("setup: the held copy is of %s, want phase assignment %s pending; pending %+v", r.delivery, queued, d)
	}
	p.releasePublish(r.held)
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		c := p.phaseCompletion()
		return p.stored().Pending == nil && c.Revision == d.PhaseAssignmentRevision && c.Entry == d.PhaseAssignmentEntry
	}) {
		t.Fatalf("setup: phase assignment %s did not retire with its completion: pending %s", r.delivery, keyedTaskPendingText(p.stored().Pending))
	}
	completed := p.phaseCompletion()
	p.restartDaemon()
	p.model.holdTurn()
	t.Cleanup(p.model.releaseTurn)
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool { return time.Now().After(cooledUntil) }) {
		t.Fatal("setup: the model route did not finish cooling before the held refusal was released")
	}
	r.report.release <- struct{}{}
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool { status, _ := p.front.answer(r.report); return status != 0 }) {
		t.Fatalf("setup: the restarted daemon did not answer the refusal of %s", r.delivery)
	}
	status, _ := p.front.answer(r.report)
	p.note("the restarted daemon answered the refusal of %s, retired before the restart with completion %+v, with %d", r.delivery, completed, status)
	newOffers := func() []keyedTaskCard {
		cards := p.cardsWhere(func(task paneTask) bool { return task.Claim == p.token && task.DeliveryID != r.delivery })
		return slices.DeleteFunc(cards, func(card keyedTaskCard) bool { return card.line <= r.first.line })
	}
	if !testwait.Holds(keyedTaskRetryWindow, 100*time.Millisecond, func() bool { return len(newOffers()) > 0 }) {
		p.note("after the refusal: pending %s, completion %+v, new cards: %d", keyedTaskPendingText(p.stored().Pending), p.phaseCompletion(), len(newOffers()))
		p.model.releaseTurn()
		p.cutoverControl()
		t.Fatalf("FAIL restart-refusal-assignment-not-offered: the refusal of %s under key %s, answered by the restarted daemon, brought session %s no new offer within %s",
			r.delivery, r.held.task.DedupeKey, p.session, keyedTaskRetryWindow)
	}
	offer := newOffers()[0]
	reopened := p.stored().Pending
	if reopened == nil || reopened.ID != offer.DeliveryID || !reopened.PhaseAssignment ||
		reopened.Phase != d.Phase || reopened.Generation != d.Generation ||
		reopened.PlanTask != d.PlanTask || reopened.PhaseAssignmentEntry != d.PhaseAssignmentEntry {
		t.Fatalf("the phase assignment sent again to the same pane is %+v, want the same phase and entry under a new delivery", reopened)
	}
	p.model.releaseTurn()
	if !testwait.Holds(keyedTaskDrainWindow, 100*time.Millisecond, func() bool {
		return !keyedTaskRunOpen(readMidTurnFrames(t, p.rpcLog)) && p.model.turnsHolding(offer.EventID) == 1 && p.stored().Pending == nil
	}) {
		t.Fatalf("drain: the new offer of %s did not run and retire: pending %s", r.delivery, keyedTaskPendingText(p.stored().Pending))
	}
	if testwait.Holds(liveSettle, 50*time.Millisecond, func() bool { return len(newOffers()) > 1 }) || len(newOffers()) != 1 {
		t.Fatalf("drain: %d new cards reached the worker claiming %s, want exactly one rebuilt offer of %s", len(newOffers()), p.token, r.delivery)
	}
}

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestARefusalAfterRestartOfARetiredOperatorTaskLogsItsKeyLive(t *testing.T) {
	p := newKeyedTaskPane(t)
	nonce := "KEYED-PLAIN-" + randomSuffix(t)
	p.coolRoute(1)
	r := p.takeHeld(nonce, func() { p.deliver(nonce) })
	key := r.held.task.DedupeKey
	p.releasePublish(r.held)
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		d := p.stored().Pending
		return d == nil || d.ID != r.delivery
	}) {
		t.Fatalf("setup: operator task %s did not retire after its publish answer: pending %s", r.delivery, keyedTaskPendingText(p.stored().Pending))
	}
	logs := &syncBuffer{}
	p.restartDaemon(slog.NewJSONHandler(logs, nil))
	r.report.release <- struct{}{}
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool { status, _ := p.front.answer(r.report); return status != 0 }) {
		t.Fatalf("setup: the restarted daemon did not answer the refusal of %s", r.delivery)
	}
	logged := testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool { return keyedTaskErrorNaming(logs.String(), string(p.token), key) })
	reopened := testwait.Holds(keyedTaskRetryWindow, 100*time.Millisecond, func() bool {
		d := p.stored().Pending
		return (d != nil && d.ID == r.delivery) || len(p.cardsCarrying(nonce)) > 1
	})
	p.note("after the refusal of operator task %s under key %s: pending %s, cards carrying it %d, ERROR naming claim and key: %t",
		r.delivery, key, keyedTaskPendingText(p.stored().Pending), len(p.cardsCarrying(nonce)), logged)
	if reopened {
		t.Fatalf("FAIL restart-refusal-operator-reopened: the restarted daemon reopened operator task %s, which retired before the restart", r.delivery)
	}
	p.note("same-end control: operator task %s stayed retired for %s after the restarted daemon answered its refusal", r.delivery, keyedTaskRetryWindow)
	if !logged {
		t.Fatalf("FAIL restart-refusal-operator-unlogged: the restarted daemon kept operator task %s retired but logged no ERROR naming claim %s and key %s",
			r.delivery, p.token, key)
	}
}

func (p *keyedTaskPane) restartDaemon(handlers ...slog.Handler) {
	p.restartDaemonAfter(func() {}, handlers...)
}

func (p *keyedTaskPane) restartDaemonAfter(seed func(), handlers ...slog.Handler) {
	p.t.Helper()
	pane := p.rt.current(p.token)
	old, connected := p.rt.conns.Conn(p.token)
	if pane == nil || !connected {
		p.t.Fatal("setup: no connected pane before the restart")
	}
	p.d.stop()
	if !pane.running() {
		p.t.Fatalf("setup: pane PID %d did not outlive the daemon's stop", pane.pid)
	}
	seed()
	p.d = startDaemonLogging(p.t, p.cfg, p.overrides, slog.New(slog.NewMultiHandler(append([]slog.Handler{p.daemon}, handlers...)...)))
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		conn, ok := p.rt.conns.Conn(p.token)
		return ok && conn != old
	}) {
		p.t.Fatal("setup: the pane's shim did not reconnect to the restarted daemon")
	}
	if p.rt.current(p.token) != pane || len(p.rt.LaunchesOf(p.token)) != 1 {
		p.t.Fatal("setup: the restart relaunched the pane")
	}
	p.note("the daemon restarted; pane PID %d reconnected its shim", pane.pid)
}

func keyedTaskErrorNaming(logText, claim, key string) bool {
	for _, line := range strings.Split(logText, "\n") {
		var record struct {
			Level string `json:"level"`
			Claim string `json:"claim"`
			Key   string `json:"key"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Level == "ERROR" && record.Claim == claim && record.Key == key {
			return true
		}
	}
	return false
}
