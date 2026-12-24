package supervise

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	doubtByRefusedWrite = "refused claim write"
	doubtByRestart      = "daemon restart"
	doubtByQuestion     = "restart question"
)

const (
	boundSlack          = testRPC / 2
	pastARestartsBound  = testRPC + boundSlack
	pastTheWindowsBound = testProbe + boundSlack
)

func gateConn(h *harness) *gatedConn {
	h.t.Helper()
	gated := newGatedConn()
	gated.Conn = h.conn
	h.conns.Register(h.token, gated)
	return gated
}

func confirmWhileTheSendWaits(h *harness, gated *gatedConn, deliver RequestDeliver) string {
	h.t.Helper()
	if err := h.m.Handle(h.ctx, deliver); err != nil {
		h.t.Fatalf("queue the task: %v", err)
	}
	id := waitFor(h.t, "the task's send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		h.t.Fatalf("the turn's start: %v", err)
	}
	wantStoredConfirmed(h, id)
	return id
}

func refuseDeliveryWrites(method string, _ Claim) bool {
	return method == "PutDelivery" || method == "PutClaimAndDelivery" || method == "MarkDeliveryRan"
}

func refuseTheBusyTakeBack(h *harness, s *refusingStore, gated *gatedConn) {
	h.t.Helper()
	s.refuseWhere(refuseDeliveryWrites)
	gated.FailPrompt(busyRefusal())
	gated.release <- struct{}{}
	testwait.Returns(h.t, "the machine's decisions in flight to end", h.m.Wait)
	s.refuseWhere(nil)
	gated.FailPrompt(nil)
	for range 4 {
		gated.release <- struct{}{}
	}
}

func refuseAReady(h *harness, s *refusingStore) {
	h.t.Helper()
	ready := RequestReady{Claim: h.token, Generation: h.generation(), Session: session}
	s.refuseCalls("PutClaim")
	err := h.m.Handle(h.ctx, ready)
	s.refuseWhere(nil)
	if !errors.Is(err, s.err) {
		h.t.Fatalf("fixture: the ready said again answered %v, want the store's refusal of its claim write", err)
	}
	wantReread(h)
}

func wantStoredConfirmed(h *harness, id string) Delivery {
	h.t.Helper()
	stored := h.store.load(h.token).Pending
	if stored == nil || stored.ID != id || stored.ConfirmedAt.IsZero() {
		h.t.Fatalf("fixture: the stored row holds the delivery %+v, want %s confirmed", stored, id)
	}
	return *stored
}

func wantReread(h *harness) {
	h.t.Helper()
	if lines := h.records.of(RereadLine); len(lines) != 1 {
		h.t.Fatalf("fixture: the read after the refused write was logged %d times, want once: the machine was not built again from the store", len(lines))
	}
}

func restartWithNoShim(h *harness) {
	h.t.Helper()
	h.conns.Remove(h.token)
	h.restart()
}

func restartInTheTurn(h *harness) {
	h.t.Helper()
	restartWithNoShim(h)
	h.conn.SetStreaming(true)
	h.connect()
	h.wantState(StateWorking)
	h.conn.SetStreaming(false)
}

func wantWindowAnswer(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil && !errors.Is(err, errWritesWait) {
		t.Fatalf("%s answered %v, want nothing or its claim write held by the window", what, err)
	}
}

func deliveryRetired(h *harness, id string) bool {
	return slices.Contains(h.store.deliveryLog(), "retire "+id)
}

func wantStillInDoubt(h *harness, doubt, after string) {
	h.t.Helper()
	if p := h.claim().Pending; p == nil || p.ID != doubt {
		h.t.Fatalf("after %s the claim holds the pending delivery %+v, want %s: a task whose confirmation rests on no result waits for that result rather than being retired as served",
			after, p, doubt)
	}
	if stored, ok := h.store.delivery(h.token); !ok || stored.ID != doubt || deliveryRetired(h, doubt) {
		h.t.Fatalf("after %s the store holds the delivery %+v (held %t, delivery writes %v), want %s still stored",
			after, stored, ok, h.store.deliveryLog(), doubt)
	}
}

func attrOf(r loggedRecord, key string) string {
	v, ok := r.attr(key)
	if !ok {
		return ""
	}
	return v.String()
}

func wantDoubtLines(h *harness, message, doubt string, events ...string) []loggedRecord {
	h.t.Helper()
	lines := h.records.of(message)
	if len(lines) != len(events) {
		h.t.Fatalf("%q was logged %d times (%+v), want %d", message, len(lines), lines, len(events))
	}
	for i, line := range lines {
		if line.level != slog.LevelInfo || attrOf(line, "claim") != string(h.token) || attrOf(line, "delivery") != doubt ||
			attrOf(line, "event") != events[i] {
			h.t.Fatalf("%q number %d is at %s naming claim %q, delivery %q and event %q; want Info naming claim %s, delivery %s and event %q",
				message, i+1, line.level, attrOf(line, "claim"), attrOf(line, "delivery"), attrOf(line, "event"), h.token, doubt, events[i])
		}
	}
	return lines
}

func wantNoLine(h *harness, message string) {
	h.t.Helper()
	if lines := h.records.of(message); len(lines) != 0 {
		h.t.Fatalf("%q was logged %d times (%+v), want none", message, len(lines), lines)
	}
}

func wantResentInDoubt(h *harness, doubt string, before int, event string) string {
	h.t.Helper()
	return wantResentAfterBuilds(h, doubt, before, event, event)
}

func wantResentAfterBuilds(h *harness, doubt string, before int, resendEvent string, waitsEvents ...string) string {
	h.t.Helper()
	if deliveryRetired(h, doubt) {
		h.t.Fatalf("the store retired the delivery in doubt %s (delivery writes %v), want it never deleted: no result of the task came, so it goes out again rather than being retired as served",
			doubt, h.store.deliveryLog())
	}
	stored, ok := h.store.delivery(h.token)
	if !ok || stored.ID != doubt || !stored.ConfirmedAt.IsZero() {
		h.t.Fatalf("past the bound the store holds the delivery %+v (held %t), want the task %s taken back under its id, unconfirmed", stored, ok, doubt)
	}
	if sent := h.prompts()[before:]; len(sent) != 1 || sent[0].DeliveryID != doubt {
		h.t.Fatalf("past the bound the task was sent %+v, want one prompt of it under its id %s", sent, doubt)
	}
	wantDoubtLines(h, ResentInDoubtLine, doubt, resendEvent)
	wantDoubtLines(h, AwaitsResultLine, doubt, waitsEvents...)
	return stored.ID
}

func wantRetiredOnce(h *harness, id string, prompts int) {
	h.t.Helper()
	if p := h.claim().Pending; p != nil {
		h.t.Fatalf("the claim still holds the pending delivery %+v, want %s retired", p, id)
	}
	if stored, ok := h.store.delivery(h.token); ok || !deliveryRetired(h, id) {
		h.t.Fatalf("the store holds the delivery %+v (held %t, delivery writes %v), want %s retired", stored, ok, h.store.deliveryLog(), id)
	}
	h.wantPrompts(prompts)
	wantNoLine(h, ResentInDoubtLine)
}

type firstPromptGate struct {
	runtime.Conn
	entered chan string
	answer  chan error
	done    <-chan struct{}
	calls   atomic.Int32
}

func (g *firstPromptGate) Prompt(ctx context.Context, send runtime.Send, message string) error {
	if g.calls.Add(1) == 1 {
		g.entered <- send.Delivery
		select {
		case err := <-g.answer:
			if err != nil {
				return err
			}
		case <-g.done:
			return context.Canceled
		}
	}
	return g.Conn.Prompt(ctx, send, message)
}

func heldInDoubt(t *testing.T) (*harness, *firstPromptGate, string) {
	t.Helper()
	h, s := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	gate := &firstPromptGate{Conn: h.conn, entered: make(chan string, 1), answer: make(chan error, 1), done: h.ctx.Done()}
	h.conns.Register(h.token, gate)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "implement the plan", Phase: phase.Implementing, Generation: 7}); err != nil {
		t.Fatalf("queue the phase task: %v", err)
	}
	doubt := waitFor(t, "the task's prompt", gate.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatalf("the turn's start: %v", err)
	}
	wantStoredConfirmed(h, doubt)
	refuseAReady(h, s)
	wantStoredConfirmed(h, doubt)
	return h, gate, doubt
}

func restartedInDoubt(h *harness, deliver RequestDeliver) string {
	h.t.Helper()
	doubt := workingInDoubt(h, deliver)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	wantStillInDoubt(h, doubt, "the turn's end")
	return doubt
}

func TestARestoredDoubtGoesOutAgainWhenNoResultComes(t *testing.T) {
	t.Parallel()
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	t.Run("a deferred read", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		gated := gateConn(h)
		doubt := confirmWhileTheSendWaits(h, gated, deliver)
		h.store.fail("ReadClaim", brokenConnection())
		refuseTheBusyTakeBack(h, s, gated)
		if lines := h.records.of(rereadFailedLine); len(lines) != 1 {
			t.Fatalf("fixture: the failed read was logged %d times, want once", len(lines))
		}
		h.store.fail("ReadClaim", nil)
		h.advance(testProbe)
		wantReread(h)
		wantStoredConfirmed(h, doubt)
		before := len(h.prompts())

		wantWindowAnswer(t, "the foreign turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the foreign turn's end")
		h.advance(pastTheWindowsBound)

		wantResentInDoubt(h, doubt, before, doubtByRefusedWrite)
	})

	t.Run("restart in the turn", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		gated := gateConn(h)
		doubt := confirmWhileTheSendWaits(h, gated, deliver)
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		restartInTheTurn(h)
		before := len(h.prompts())

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantStillInDoubt(h, doubt, "the turn's end")
		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})

	t.Run("restart after the turn", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		gated := gateConn(h)
		doubt := confirmWhileTheSendWaits(h, gated, deliver)
		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if stored := h.store.load(h.token); stored.State != StateIdle {
			t.Fatalf("fixture: the stored claim is %s after the turn's end, want idle", stored.State)
		}
		wantStoredConfirmed(h, doubt)
		restartWithNoShim(h)
		before := len(h.prompts())

		h.advance(pastTheWindowsBound)
		h.wantPrompts(before)
		wantStillInDoubt(h, doubt, "the bound's length with no shim")
		h.connect()
		wantStillInDoubt(h, doubt, "the hello")
		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})

	t.Run("refused write while the send is on its way", func(t *testing.T) {
		h, gate, doubt := heldInDoubt(t)
		before := len(h.prompts())

		wantWindowAnswer(t, "the turn's end", h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the turn's end")
		h.clock.Advance(pastTheWindowsBound)
		gate.answer <- errBoom
		h.settle(h.m)

		wantResentInDoubt(h, doubt, before, doubtByRefusedWrite)
	})

	t.Run("the forgotten send lands inside the bound", func(t *testing.T) {
		h, gate, doubt := heldInDoubt(t)

		wantWindowAnswer(t, "the turn's end", h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the turn's end")
		gate.answer <- nil
		h.settle(h.m)
		if sent := h.wantPrompts(1)[0]; sent.DeliveryID != doubt {
			t.Fatalf("fixture: the forgotten send went out as %+v, want under the delivery in doubt %s", sent, doubt)
		}
		wantStillInDoubt(h, doubt, "the forgotten send's acknowledgement")
		wantWindowAnswer(t, "the task's result", h.handleQuiet(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true}))
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the task's own result the claim holds %+v, want %s retired at it", p, doubt)
		}
		h.advance(pastTheWindowsBound)

		wantRetiredOnce(h, doubt, 1)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRefusedWrite)
	})

	t.Run("neither line where no confirmation is in doubt", func(t *testing.T) {
		t.Run("a refused first confirmation", func(t *testing.T) {
			h, s := refusingHarness(t, queuedClaim())
			conn := h.connectOrdered()
			h.reach(StateIdle)
			conn.take()
			h.must(RequestDeliver{Claim: h.token, Task: "review the plan"})
			s.refuseCalls("PutClaimAndDelivery")
			if err := h.handle(StreamTurnStart{Claim: h.token}); !errors.Is(err, s.err) {
				t.Fatalf("fixture: the turn start returned %v, want the store's refusal of its confirmation", err)
			}
			s.refuseWhere(nil)
			wantReread(h)
			if p := h.store.load(h.token).Pending; p == nil || !p.ConfirmedAt.IsZero() {
				t.Fatalf("fixture: the stored row holds %+v, want the task unconfirmed", p)
			}
			h.advance(pastTheWindowsBound)

			wantNoLine(h, AwaitsResultLine)
			wantNoLine(h, ResentInDoubtLine)
		})

		t.Run("a new claim", func(t *testing.T) {
			h := newHarness(t)
			wantNoLine(h, AwaitsResultLine)
			h.reach(StateIdle)
			h.advance(pastTheWindowsBound)

			wantNoLine(h, AwaitsResultLine)
			wantNoLine(h, ResentInDoubtLine)
		})
	})
}

func resultInTheTurn(h *harness, deliver RequestDeliver) string {
	h.t.Helper()
	h.reach(StateReady)
	h.must(deliver)
	id := h.wantPrompts(1)[0].DeliveryID
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamPromptResult{Claim: h.token, DeliveryID: id, AgentInvoked: true})
	h.wantState(StateWorking)
	if stored := wantStoredConfirmed(h, id); !stored.Ran {
		h.t.Fatalf("the stored row holds %+v after the task's clean result, want Ran: the result is stored at every clean result of a task, news or none", stored)
	}
	return id
}

func storedResultThroughARefusedWrite(t *testing.T, deliver RequestDeliver) {
	t.Helper()
	h, s := refusingHarness(t, queuedClaim())
	id := resultInTheTurn(h, deliver)
	refuseAReady(h, s)
	wantStoredConfirmed(h, id)

	wantWindowAnswer(t, "the turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
	if p := h.claim().Pending; p != nil {
		t.Fatalf("after the turn's end the claim holds %+v, want %s retired: its stored result backs its confirmation", p, id)
	}
	h.advance(pastTheWindowsBound)

	wantRetiredOnce(h, id, 1)
	wantNoLine(h, AwaitsResultLine)
}

func storedResultThroughARestart(t *testing.T, deliver RequestDeliver) {
	t.Helper()
	h := newHarness(t)
	id := resultInTheTurn(h, deliver)
	restartInTheTurn(h)

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("after the turn's end the claim holds %+v, want %s retired: its stored result backs its confirmation", p, id)
	}
	h.advance(pastARestartsBound)

	wantRetiredOnce(h, id, 1)
	wantNoLine(h, AwaitsResultLine)
}

func TestAResultStoredBeforeTheRebuildRetiresTheTaskOnce(t *testing.T) {
	t.Parallel()
	withNews := RequestDeliver{Claim: testToken, Task: queuedTask, News: []byte(queuedNews)}
	withoutNews := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	tasks := []struct {
		name    string
		deliver RequestDeliver
	}{{"with news", withNews}, {"without news", withoutNews}}

	t.Run("refused write", func(t *testing.T) {
		for _, task := range tasks {
			t.Run(task.name, func(t *testing.T) { storedResultThroughARefusedWrite(t, task.deliver) })
		}
	})

	t.Run("restart", func(t *testing.T) {
		for _, task := range tasks {
			t.Run(task.name, func(t *testing.T) { storedResultThroughARestart(t, task.deliver) })
		}
	})

	t.Run("the Ran write refused", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		h.must(withNews)
		doubt := h.wantPrompts(1)[0].DeliveryID
		h.must(StreamTurnStart{Claim: h.token})
		wantStoredConfirmed(h, doubt)
		s.refuseWhere(refuseDeliveryWrites)
		err := h.handleQuiet(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true})
		s.refuseWhere(nil)
		if !errors.Is(err, s.err) {
			t.Fatalf("fixture: the result answered %v, want the store's refusal of its write of the mark", err)
		}
		wantReread(h)
		if stored := wantStoredConfirmed(h, doubt); stored.Ran {
			t.Fatalf("fixture: the stored row holds %+v, want no result recorded: the write of the mark was refused", stored)
		}
		before := len(h.prompts())

		wantWindowAnswer(t, "the turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the turn's end")
		h.advance(pastTheWindowsBound)

		wantResentInDoubt(h, doubt, before, doubtByRefusedWrite)
	})
}

func TestATakeBackClearsAStoredResult(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: queuedTask, News: []byte(queuedNews)})
	first := h.wantPrompts(1)[0].DeliveryID
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamPromptResult{Claim: h.token, DeliveryID: first, AgentInvoked: true})
	if stored := wantStoredConfirmed(h, first); !stored.Ran {
		t.Fatalf("fixture: the stored row holds %+v after the task's clean result, want Ran", stored)
	}

	h.conns.Register(h.token, h.conn)
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeAgentBusy, Replayed: true,
		ConnSequence: h.conn.Sequence()})
	taken := h.store.load(h.token).Pending
	if taken == nil || taken.ID != first || !taken.ConfirmedAt.IsZero() || taken.Ran {
		t.Fatalf("the stored row holds %+v after the take-back, want the task %s under its id, unconfirmed, and no result recorded: a take-back clears Ran", taken, first)
	}

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	doubt := h.wantPrompts(2)[1].DeliveryID
	if doubt != taken.ID {
		t.Fatalf("fixture: the task went out again as %s, want its id %s", doubt, taken.ID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if stored := wantStoredConfirmed(h, doubt); stored.Ran {
		t.Fatalf("the stored row holds %+v for the later confirmation, want no result recorded for it", stored)
	}

	restartInTheTurn(h)
	before := len(h.prompts())
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	wantStillInDoubt(h, doubt, "the turn's end")
	h.advance(pastARestartsBound)

	wantResentInDoubt(h, doubt, before, doubtByRestart)
}

func TestARestoredDoubtEndsAtItsOwnResult(t *testing.T) {
	t.Parallel()
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	t.Run("restart: live end then result", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		doubt := restartedInDoubt(h, deliver)

		h.mustQuiet(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the task's clean result the claim holds %+v, want %s retired at it", p, doubt)
		}
		h.advance(pastARestartsBound)

		wantRetiredOnce(h, doubt, 1)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	})

	t.Run("restart: the shim's replay after the hello", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(deliver)
		doubt := h.wantPrompts(1)[0].DeliveryID
		h.must(StreamTurnStart{Claim: h.token})
		wantStoredConfirmed(h, doubt)
		restartWithNoShim(h)

		h.connect()
		h.wantState(StateIdle)
		wantStillInDoubt(h, doubt, "the hello")
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.mustQuiet(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true})
		h.advance(pastARestartsBound)

		wantRetiredOnce(h, doubt, 1)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	})

	t.Run("refused write: end then result", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		h.must(deliver)
		doubt := h.wantPrompts(1)[0].DeliveryID
		h.must(StreamTurnStart{Claim: h.token})
		wantStoredConfirmed(h, doubt)
		refuseAReady(h, s)
		wantStoredConfirmed(h, doubt)

		wantWindowAnswer(t, "the turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the turn's end")
		wantWindowAnswer(t, "the task's result", h.handleQuiet(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true}))
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the task's own result the claim holds %+v, want %s retired at it", p, doubt)
		}
		h.advance(pastTheWindowsBound)

		wantRetiredOnce(h, doubt, 1)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRefusedWrite)
	})
}

func sentByAnEarlierDaemon(h *harness, deliver RequestDeliver) fake.Prompt {
	h.t.Helper()
	h.reach(StateReady)
	h.must(deliver)
	sent := h.wantPrompts(1)[0]
	if stored, ok := h.store.delivery(h.token); !ok || stored.ID != sent.DeliveryID || stored.DeliveredAt.IsZero() || !stored.ConfirmedAt.IsZero() {
		h.t.Fatalf("fixture: the stored delivery is %+v (held %t), want %s acknowledged and unconfirmed", stored, ok, sent.DeliveryID)
	}
	restartWithNoShim(h)
	return sent
}

func theAgentsWord(h *harness, id string) {
	h.t.Helper()
	h.conn.SetStreaming(true)
	h.connect()
	h.wantState(StateWorking)
	h.wantPrompts(1)
	wantStoredConfirmed(h, id)
	h.conn.SetStreaming(false)
}

func TestTheRestartQuestionsConfirmationWaitsForItsResult(t *testing.T) {
	t.Parallel()
	aStartNamingNoDelivery := func(h *harness, id string) {
		h.t.Helper()
		h.conns.Register(h.token, h.conn)
		h.must(StreamTurnStart{Claim: h.token})
		h.wantState(StateWorking)
		h.wantPrompts(1)
		wantStoredConfirmed(h, id)
	}

	for _, tc := range []struct {
		name    string
		confirm func(h *harness, id string)
		result  bool
	}{
		{name: "the agent's word, no result", confirm: theAgentsWord},
		{name: "the agent's word, result inside the bound", confirm: theAgentsWord, result: true},
		{name: "a turn start naming no delivery, no result", confirm: aStartNamingNoDelivery},
		{name: "a turn start naming no delivery, result", confirm: aStartNamingNoDelivery, result: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			doubt := sentByAnEarlierDaemon(h, RequestDeliver{Claim: h.token, Task: "implement the plan"}).DeliveryID
			tc.confirm(h, doubt)

			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			wantStillInDoubt(h, doubt, "the turn's end")
			if !tc.result {
				h.advance(pastARestartsBound)
				wantResentInDoubt(h, doubt, 1, doubtByQuestion)
				return
			}
			h.mustQuiet(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true})
			h.advance(pastARestartsBound)
			wantRetiredOnce(h, doubt, 1)
			wantDoubtLines(h, AwaitsResultLine, doubt, doubtByQuestion)
		})
	}

	t.Run("a turn start naming the pending delivery", func(t *testing.T) {
		h := newHarness(t)
		id := sentByAnEarlierDaemon(h, RequestDeliver{Claim: h.token, Task: "implement the plan"}).DeliveryID
		h.conns.Register(h.token, h.conn)
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: id})
		h.wantState(StateWorking)
		wantStoredConfirmed(h, id)

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.advance(pastARestartsBound)

		wantRetiredOnce(h, id, 1)
		wantNoLine(h, AwaitsResultLine)
	})
}

func TestTheResendLineRecordsTheBoundsDecision(t *testing.T) {
	t.Parallel()
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	t.Run("a pause holds the send", func(t *testing.T) {
		h := newHarness(t)
		pause := &pauseFlag{}
		h.deps.Paused = pause.Paused
		h.reach(StateReady)
		doubt := restartedInDoubt(h, deliver)
		before := len(h.prompts())

		pause.set(7)
		h.advance(pastARestartsBound)
		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		if stored, ok := h.store.delivery(h.token); !ok || stored.ID != doubt || !stored.ConfirmedAt.IsZero() {
			t.Fatalf("past the bound the store holds %+v (held %t), want the task %s taken back under its id", stored, ok, doubt)
		}
		h.wantPrompts(before)

		pause.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})

		if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != doubt {
			t.Fatalf("after the resume the task went out as %+v, want under its id %s", sent, doubt)
		}
		if deliveryRetired(h, doubt) {
			t.Fatalf("the store retired the delivery in doubt %s (delivery writes %v), want it never deleted", doubt, h.store.deliveryLog())
		}
		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	})

	t.Run("the news is written again at the send", func(t *testing.T) {
		answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
		h := newsHarness(t, answer)
		h.reach(StateReady)
		doubt := restartedInDoubt(h, RequestDeliver{Claim: testToken, Task: queuedTask, News: []byte(queuedNews)})
		before := len(h.prompts())

		answer.task = "Review the change. Issue: LEGION-209. Phase: reviewing.\n\nThe approved design of LEGION-208 changed for LEGION-209."
		answer.news = []byte(`{"task":"Review the change. Issue: LEGION-209. Phase: reviewing.",` +
			`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5}]}`)
		h.advance(pastARestartsBound)

		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		stored, ok := h.store.delivery(h.token)
		if !ok || stored.ID != doubt || !bytes.Equal(stored.News, answer.news) {
			t.Fatalf("past the bound the store holds %+v (held %t), want the task %s under its id carrying the news rendered at the send, %s",
				stored, ok, doubt, answer.news)
		}
		writes := h.store.deliveryLog()
		if sent := h.prompts()[before:]; len(sent) != 1 || sent[0].DeliveryID != doubt || sent[0].Message != answer.task {
			t.Fatalf("past the bound the task was sent %+v, want one prompt of the rewritten task under its id %s", sent, doubt)
		}
		if deliveryRetired(h, doubt) {
			t.Fatalf("the store retired the delivery in doubt %s (delivery writes %v), want it never deleted", doubt, writes)
		}
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	})

	t.Run("a busy answer to the resend", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		doubt := restartedInDoubt(h, deliver)
		before := len(h.prompts())

		h.advance(pastARestartsBound)
		wantResentInDoubt(h, doubt, before, doubtByRestart)
		h.must(StreamLateRefusal{Claim: h.token, DeliveryID: doubt, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		h.wantState(StateWorking)
		if p := h.pending(); p.ID != doubt || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after the busy answer the task is %+v, want %s taken back under its id", p, doubt)
		}
		h.wantPrompts(before + 1)

		h.mustQuiet(StreamTurnEnd{Claim: h.token})

		if sent := h.wantPrompts(before + 2)[before+1]; sent.DeliveryID != doubt {
			t.Fatalf("after the busy turn the task went out as %+v, want under its id %s", sent, doubt)
		}
		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
	})

	t.Run("a refused take-back write", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		doubt := restartedInDoubt(h, deliver)
		before := len(h.prompts())

		var refused atomic.Bool
		s.refuseWhere(func(method string, c Claim) bool {
			return refuseDeliveryWrites(method, c) && refused.CompareAndSwap(false, true)
		})
		h.advance(pastARestartsBound)
		h.advance(testProbe)
		s.refuseWhere(nil)

		if !refused.Load() {
			t.Fatal("the bound's take-back made no write of the delivery for the store to refuse")
		}
		wantReread(h)
		if deliveryRetired(h, doubt) {
			t.Fatalf("the store retired the delivery in doubt %s (delivery writes %v), want it never deleted", doubt, h.store.deliveryLog())
		}
		stored, ok := h.store.delivery(h.token)
		if sent := h.prompts()[before:]; !ok || len(sent) != 1 || sent[0].DeliveryID != doubt || stored.ID != doubt {
			t.Fatalf("past the second bound the task was sent %+v and the store holds %+v (held %t), want one prompt under its id %s",
				sent, stored, ok, doubt)
		}
		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart, doubtByRefusedWrite)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart, doubtByRefusedWrite)
	})

	t.Run("dropped for its phase before any send", func(t *testing.T) {
		h := newHarness(t)
		var left atomic.Bool
		h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return !left.Load(), nil }
		h.reach(StateReady)
		doubt := restartedInDoubt(h, RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
		before := len(h.prompts())

		left.Store(true)
		h.advance(pastARestartsBound)

		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		if !deliveryRetired(h, doubt) {
			t.Fatalf("delivery writes %v, want the task in doubt retired by the drop", h.store.deliveryLog())
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the claim holds %+v, want the task dropped for its phase", p)
		}
		h.wantPrompts(before)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	})
}

func refuseTheTakeBack(h *harness, s *refusingStore, doubt string, decide func() error) {
	h.t.Helper()
	wantStoredConfirmed(h, doubt)
	generation := h.generation()
	var refused atomic.Bool
	s.refuseWhere(func(method string, c Claim) bool {
		return refuseDeliveryWrites(method, c) && refused.CompareAndSwap(false, true)
	})
	err := decide()
	s.refuseWhere(nil)
	if !refused.Load() {
		h.t.Fatal("fixture: the take-back made no write of the delivery for the store to refuse")
	}
	if err != nil && !errors.Is(err, s.err) {
		h.t.Fatalf("fixture: the take-back's decision answered %v, want the store's refusal of its write", err)
	}
	wantTakeBackRefused(h, doubt, generation)
}

func wantTakeBackRefused(h *harness, doubt string, generation uint64) {
	h.t.Helper()
	wantReread(h)
	wantStoredConfirmed(h, doubt)
	if c := h.claim(); c.State != StateWorking || c.Generation != generation || c.Locator == nil {
		h.t.Fatalf("fixture: after the refused take-back the claim is %s at generation %d recording the process %v, want it still working at generation %d on its process: the turn runs on",
			c.State, c.Generation, c.Locator, generation)
	}
}

func TestEveryTakeBackWhoseWriteIsRefusedLeavesTheTaskToGoOutAgain(t *testing.T) {
	t.Parallel()
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	for _, row := range []struct {
		name  string
		drive func(t *testing.T) (*harness, string)
		after func(h *harness)
	}{
		{name: "refused", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			h.reach(StateReady)
			gated := gateConn(h)
			doubt := confirmWhileTheSendWaits(h, gated, deliver)
			generation := h.generation()
			refuseTheBusyTakeBack(h, s, gated)
			wantTakeBackRefused(h, doubt, generation)
			return h, doubt
		}},
		{name: "lateRefused", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			doubt := h.workingOnATask(deliver.Task)
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(StreamLateRefusal{Claim: h.token, DeliveryID: doubt, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			})
			return h, doubt
		}},
		{name: "takesBackConfirmed", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			doubt := h.workingOnATask(deliver.Task)
			h.conns.Register(h.token, h.conn)
			h.must(StreamHello{Claim: h.token, Generation: h.generation()})
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(StreamLateRefusal{Claim: h.token, DeliveryID: doubt, Error: busyWords, Outcome: runtime.OutcomeAgentBusy,
					Replayed: true, ConnSequence: h.conn.Sequence()})
			})
			return h, doubt
		}},
		{name: "promptResulted", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			doubt := h.workingOnATask(deliver.Task)
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(StreamPromptResult{Claim: h.token, DeliveryID: doubt, Outcome: runtime.OutcomeNoTurnRun})
			})
			return h, doubt
		}},
		{name: "providerErrored", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			doubt := h.workingOnATask(deliver.Task)
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
			})
			return h, doubt
		}},
		{name: "waitedOutAnswer", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			h.reach(StateReady)
			h.must(deliver)
			doubt := h.wantPrompts(1)[0].DeliveryID
			h.advance(testRPC)
			h.must(StreamTurnStart{Claim: h.token})
			h.wantState(StateWorking)
			if p := h.pending(); p.ID != doubt || p.ConfirmedAt.IsZero() {
				t.Fatalf("fixture: the late turn left the task %+v, want %s confirmed by it", p, doubt)
			}
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(StreamPromptResult{Claim: h.token, DeliveryID: doubt, Outcome: runtime.OutcomeNoTurnRun})
			})
			return h, doubt
		}},
		{name: "suspendAtTimeout", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			doubt := h.workingOnATask(deliver.Task)
			holdsTheSuspension(h)
			refuseTheTakeBack(h, s, doubt, func() error {
				h.advance(testStop)
				return nil
			})
			return h, doubt
		}},
		{name: "replaceNow: a stale address", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			doubt := h.workingOnATask(deliver.Task)
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.StaleAddress, At: h.clock.Now()}})
			})
			return h, doubt
		}},
		{name: "replaceNow: the controller's stale plugin", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, controllerClaim())
			doubt := h.workingOnATask(controllerOperatorTask)
			h.m.deps.PluginContract = 25
			refuseTheTakeBack(h, s, doubt, func() error { return h.handle(StalePlugin{Claim: h.token}) })
			return h, doubt
		}},
		{name: "replaceNow: a stale re-registration", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim(), func(h *harness) { h.deps.PluginRelaunchable = true })
			doubt := h.workingOnATask(deliver.Task)
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
					CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract - 1})
			})
			return h, doubt
		}, after: func(h *harness) {
			h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
			h.relaunched()
		}},
		{name: "replaceNow: the stall backstop", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			last := stalledFor(h)
			doubt := h.wantPrompts(1)[0].DeliveryID
			refuseTheTakeBack(h, s, doubt, func() error { return h.handle(h.backstop(last)) })
			return h, doubt
		}},
		{name: "replaceNow: a controller turn past its bound", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, controllerClaim())
			doubt := h.workingOnATask(controllerOperatorTask)
			start := h.claim().LastTurnStart
			h.advance(turnBound + time.Minute)
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
			})
			return h, doubt
		}},
		{name: "runWake", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
				h.pace = pacedDeps(wakeRate)
				h.pace(&h.deps)
			})
			h.reach(StateReady)
			h.must(deliver)
			doubt := h.wantPrompts(1)[0].DeliveryID
			h.observe(runtime.StaleAddress)
			waiting := h.wantWaitingWake(WakeLaunch)
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: doubt})
			h.wantState(StateWorking)
			refuseTheTakeBack(h, s, doubt, func() error {
				h.advance(waiting.At.Sub(h.clock.Now()))
				return nil
			})
			return h, doubt
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, doubt := row.drive(t)
			before := len(h.prompts())

			wantWindowAnswer(t, "the turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
			wantStillInDoubt(h, doubt, "the turn's end")
			h.advance(pastTheWindowsBound)
			if row.after != nil {
				row.after(h)
			}

			wantResentInDoubt(h, doubt, before, doubtByRefusedWrite)
		})
	}
}

func wantTaskSentToTheNextProcess(h *harness, doubt, task string, before int) {
	h.t.Helper()
	if deliveryRetired(h, doubt) {
		h.t.Fatalf("the store retired the delivery in doubt %s (delivery writes %v), want it never retired as served", doubt, h.store.deliveryLog())
	}
	stored, ok := h.store.delivery(h.token)
	if sent := h.prompts()[before:]; !ok || len(sent) != 1 || sent[0].DeliveryID != stored.ID || !strings.HasSuffix(sent[0].Message, task) {
		h.t.Fatalf("the next process was sent %+v and the store holds %+v (held %t), want one prompt of the task %q under the stored id",
			sent, stored, ok, task)
	}
}

func TestALetGoTakesARestoredDoubtBack(t *testing.T) {
	t.Parallel()
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	t.Run("operator suspension, then resume", func(t *testing.T) {
		h := newHarness(t)
		doubt := workingInDoubt(h, deliver)
		holdsTheSuspension(h)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.wantState(StateSuspended)

		stored, ok := h.store.delivery(h.token)
		if p := h.claim().Pending; !ok || p == nil || p.ID != stored.ID || deliveryRetired(h, doubt) {
			t.Fatalf("after the suspension the claim holds %+v and the store %+v (held %t, delivery writes %v), want the task kept for the resume: the let-go takes a confirmation in doubt back rather than leave it to be retired as served",
				p, stored, ok, h.store.deliveryLog())
		}
		if !stored.ConfirmedAt.IsZero() {
			t.Fatalf("after the suspension the store holds %+v, want the task unconfirmed: the let-go took the confirmation back", stored)
		}
		before := len(h.prompts())
		h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
		h.relaunched()

		wantTaskSentToTheNextProcess(h, doubt, deliver.Task, before)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
		wantNoLine(h, ResentInDoubtLine)
	})

	t.Run("death", func(t *testing.T) {
		h := newHarness(t)
		doubt := workingInDoubt(h, deliver)
		before := len(h.prompts())
		h.observe(runtime.Gone)
		h.relaunched()

		wantTaskSentToTheNextProcess(h, doubt, deliver.Task, before)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
		wantNoLine(h, ResentInDoubtLine)
	})
}

func TestAForgottenSendsLateOutcomeIsMootForADeliveryThatRan(t *testing.T) {
	t.Parallel()
	withNews := RequestDeliver{Claim: testToken, Task: queuedTask, News: []byte(queuedNews)}
	ranWithItsSendForgotten := func(t *testing.T) (*harness, *gatedConn, string) {
		t.Helper()
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		gated := gateConn(h)
		id := confirmWhileTheSendWaits(h, gated, withNews)
		if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: id, AgentInvoked: true}); err != nil {
			t.Fatalf("fixture: the task's result: %v", err)
		}
		if stored := wantStoredConfirmed(h, id); !stored.Ran {
			t.Fatalf("fixture: the stored row holds %+v after the task's clean result, want Ran", stored)
		}
		refuseAReady(h, s)
		if stored := wantStoredConfirmed(h, id); !stored.Ran {
			t.Fatalf("fixture: the row the machine was built again over holds %+v, want Ran", stored)
		}
		return h, gated, id
	}

	t.Run("late acknowledgement", func(t *testing.T) {
		h, gated, id := ranWithItsSendForgotten(t)
		for range 5 {
			gated.release <- struct{}{}
		}
		h.settle(h.m)

		wantWindowAnswer(t, "the turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the turn's end the claim holds %+v, want %s retired: its stored result backs the confirmation, and the forgotten send's acknowledgement waits on no result",
				p, id)
		}
		h.advance(pastTheWindowsBound)

		wantRetiredOnce(h, id, 1)
		wantNoLine(h, AwaitsResultLine)
	})

	t.Run("late busy refusal", func(t *testing.T) {
		h, gated, id := ranWithItsSendForgotten(t)
		gated.FailPrompt(busyRefusal())
		gated.release <- struct{}{}
		h.settle(h.m)
		gated.FailPrompt(nil)
		for range 4 {
			gated.release <- struct{}{}
		}
		if p := h.claim().Pending; p == nil || p.ID != id || p.ConfirmedAt.IsZero() {
			t.Fatalf("after the forgotten send's busy answer the claim holds %+v, want %s still confirmed: its stored result backs the confirmation", p, id)
		}

		wantWindowAnswer(t, "the turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the turn's end the claim holds %+v, want %s retired: its stored result backs the confirmation", p, id)
		}
		h.advance(pastTheWindowsBound)

		wantRetiredOnce(h, id, 1)
		wantNoLine(h, AwaitsResultLine)
	})
}

func workingInDoubt(h *harness, deliver RequestDeliver) string {
	h.t.Helper()
	h.reach(StateReady)
	before := len(h.prompts())
	h.must(deliver)
	doubt := h.wantPrompts(before + 1)[before].DeliveryID
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	wantStoredConfirmed(h, doubt)
	restartInTheTurn(h)
	return doubt
}

func idleInDoubt(h *harness, deliver RequestDeliver) string {
	h.t.Helper()
	h.reach(StateReady)
	before := len(h.prompts())
	h.must(deliver)
	doubt := h.wantPrompts(before + 1)[before].DeliveryID
	h.must(StreamTurnStart{Claim: h.token})
	wantStoredConfirmed(h, doubt)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if stored := h.store.load(h.token); stored.State != StateIdle {
		h.t.Fatalf("fixture: the stored claim is %s after the turn's end, want idle", stored.State)
	}
	wantStoredConfirmed(h, doubt)
	restartWithNoShim(h)
	return doubt
}

func toldInDoubt(h *harness, deliver RequestDeliver) (string, EndedWork) {
	h.t.Helper()
	h.reach(StateReady)
	h.must(deliver)
	h.must(StreamTurnStart{Claim: h.token})
	h.reportActivity("subagent")
	h.observe(runtime.Gone)
	h.relaunched()
	ended := h.claim().EndedWork
	if !ended.Tells() || !ended.TaskTurn || !slices.Contains(ended.Kinds, "subagent") {
		h.t.Fatalf("fixture: the death recorded %+v, want an untold record of the task's turn naming the subagent", ended)
	}
	resent := h.wantPrompts(2)[1]
	if !strings.HasPrefix(resent.Message, relaunchSentence(ended, true)) {
		h.t.Fatalf("fixture: the relaunched task went out as %q, want it behind the record's sentence", resent.Message)
	}
	h.must(StreamTurnStart{Claim: h.token})
	doubt := resent.DeliveryID
	wantStoredConfirmed(h, doubt)
	h.wantEndedTold(true, doubt, "fixture: once the relaunched task's turn began")
	restartInTheTurn(h)
	return doubt, ended
}

func TestARestoredDoubtInEveryState(t *testing.T) {
	t.Parallel()
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	forgottenSendInDoubt := func(t *testing.T) (*harness, *gatedConn, string) {
		t.Helper()
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		gated := gateConn(h)
		doubt := confirmWhileTheSendWaits(h, gated, deliver)
		refuseAReady(h, s)
		wantStoredConfirmed(h, doubt)
		wantWindowAnswer(t, "the foreign turn's end", h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the foreign turn's end")
		return h, gated, doubt
	}
	acknowledgedLate := func(t *testing.T, h *harness, gated *gatedConn, doubt string) {
		t.Helper()
		for range 5 {
			gated.release <- struct{}{}
		}
		h.settle(h.m)
		if sent := h.wantPrompts(1)[0]; sent.DeliveryID != doubt {
			t.Fatalf("fixture: the forgotten send went out as %+v, want under %s", sent, doubt)
		}
	}

	t.Run("W/the pending id's result that ran no turn (busy)", func(t *testing.T) {
		h := newHarness(t)
		doubt := workingInDoubt(h, deliver)
		before := len(h.prompts())

		h.must(StreamPromptResult{Claim: h.token, DeliveryID: doubt, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		taken, ok := h.store.delivery(h.token)
		if !ok || taken.ID != doubt || !taken.ConfirmedAt.IsZero() {
			t.Fatalf("after the busy result the store holds %+v (held %t), want the task %s taken back under its id, unconfirmed", taken, ok, doubt)
		}
		h.wantPrompts(before)

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != taken.ID {
			t.Fatalf("at the turn's end the task went out as %+v, want under %s", sent, taken.ID)
		}
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: taken.ID})
		h.advance(pastARestartsBound)

		h.wantPrompts(before + 1)
		if deliveryRetired(h, doubt) {
			t.Fatalf("the store retired %s (delivery writes %v), want its confirmation taken back, not retired", doubt, h.store.deliveryLog())
		}
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
		wantNoLine(h, ResentInDoubtLine)
	})

	t.Run("W/the pending id's provider-error result", func(t *testing.T) {
		h := newHarness(t)
		doubt := workingInDoubt(h, deliver)
		before := len(h.prompts())

		h.must(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
		taken, ok := h.store.delivery(h.token)
		if !ok || taken.ID != doubt || !taken.ConfirmedAt.IsZero() {
			t.Fatalf("after the provider error the store holds %+v (held %t), want the task %s taken back under its id, unconfirmed", taken, ok, doubt)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})

		h.advance(pastARestartsBound)
		h.wantPrompts(before)
		h.advance(promptRetryFirst - pastARestartsBound + boundSlack)

		if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != taken.ID || !strings.HasSuffix(sent.Message, deliver.Task) {
			t.Fatalf("after the ladder's wait the task went out as %+v, want one prompt of %q under %s", sent, deliver.Task, taken.ID)
		}
		if deliveryRetired(h, doubt) {
			t.Fatalf("the store retired %s (delivery writes %v), want it taken back by the provider error's ladder", doubt, h.store.deliveryLog())
		}
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
		wantNoLine(h, ResentInDoubtLine)
	})

	t.Run("W/a second refused write", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		doubt := h.workingOnATask(deliver.Task)
		wantStoredConfirmed(h, doubt)
		refuseAReady(h, s)
		wantStoredConfirmed(h, doubt)

		h.advance(testProbe + time.Second)
		s.refuseCalls("PutClaim")
		err := h.m.Handle(h.ctx, RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
		s.refuseWhere(nil)
		if !errors.Is(err, s.err) {
			t.Fatalf("fixture: the ready said again answered %v, want the store's refusal of its claim write", err)
		}
		if lines := h.records.of(RereadLine); len(lines) != 2 {
			t.Fatalf("fixture: the read after a refused write was logged %d times, want twice", len(lines))
		}
		wantStoredConfirmed(h, doubt)
		before := len(h.prompts())

		wantWindowAnswer(t, "the turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the turn's end")
		h.advance(pastTheWindowsBound)

		wantResentAfterBuilds(h, doubt, before, doubtByRefusedWrite, doubtByRefusedWrite, doubtByRefusedWrite)
	})

	t.Run("W/a second restart", func(t *testing.T) {
		h := newHarness(t)
		doubt := workingInDoubt(h, deliver)
		restartInTheTurn(h)
		before := len(h.prompts())

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantStillInDoubt(h, doubt, "the turn's end")
		h.advance(pastARestartsBound)

		wantResentAfterBuilds(h, doubt, before, doubtByRestart, doubtByRestart, doubtByRestart)
	})

	t.Run("W/death of the process", func(t *testing.T) {
		h := newHarness(t)
		doubt, _ := toldInDoubt(h, deliver)
		h.reportActivity()
		before := len(h.prompts())

		h.observe(runtime.Gone)
		h.relaunched()

		wantTaskSentToTheNextProcess(h, doubt, deliver.Task, before)
		if ended := h.claim().EndedWork; !ended.Tells() || !slices.Contains(ended.Kinds, "subagent") {
			t.Fatalf("the death recorded %+v, want an untold record that joins the earlier death's subagent: recordEnd takes back what the doubtful confirmation told", ended)
		}
		if sent := h.prompts()[before]; !strings.Contains(sent.Message, saysSubagentStopped) {
			t.Fatalf("the relaunched task went out as %q, want it to say %q", sent.Message, saysSubagentStopped)
		}
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
		wantNoLine(h, ResentInDoubtLine)
	})

	t.Run("I0/time passes past the bound", func(t *testing.T) {
		h := newHarness(t)
		doubt := idleInDoubt(h, deliver)
		before := len(h.prompts())

		h.advance(pastTheWindowsBound)
		h.wantPrompts(before)
		wantStillInDoubt(h, doubt, "the bound's length with no shim")
		wantNoLine(h, ResentInDoubtLine)

		h.connect()
		wantStillInDoubt(h, doubt, "the hello")
		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})

	t.Run("I0/hello, then the replayed agent_end and the clean result", func(t *testing.T) {
		h := newHarness(t)
		doubt := idleInDoubt(h, deliver)

		h.connect()
		h.wantState(StateIdle)
		wantStillInDoubt(h, doubt, "the hello")
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.mustQuiet(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the replayed clean result the claim holds %+v, want %s retired at it", p, doubt)
		}
		h.advance(pastARestartsBound)

		wantRetiredOnce(h, doubt, 1)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	})

	t.Run("I/hello, the agent streaming (askTurnOver)", func(t *testing.T) {
		h := newHarness(t)
		doubt := workingInDoubt(h, deliver)
		before := len(h.prompts())

		h.advance(pastARestartsBound)
		h.wantState(StateWorking)
		h.wantPrompts(before)
		wantStillInDoubt(h, doubt, "the clock passing while the turn runs")
		wantNoLine(h, ResentInDoubtLine)

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantStillInDoubt(h, doubt, "that turn's end")
		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})

	t.Run("I/hello, the agent not streaming, no result", func(t *testing.T) {
		h := newHarness(t)
		doubt := h.workingOnATask(deliver.Task)
		wantStoredConfirmed(h, doubt)
		restartWithNoShim(h)
		before := len(h.prompts())

		h.connect()
		h.wantState(StateIdle)
		wantStillInDoubt(h, doubt, "the hello")
		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})

	t.Run("I/the forgotten send's late acknowledgement, then its result", func(t *testing.T) {
		h, gated, doubt := forgottenSendInDoubt(t)
		acknowledgedLate(t, h, gated, doubt)
		wantStillInDoubt(h, doubt, "the forgotten send's acknowledgement")

		wantWindowAnswer(t, "the task's result", h.handleQuiet(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true}))
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the task's own result the claim holds %+v, want %s retired at it", p, doubt)
		}
		h.advance(pastTheWindowsBound)

		wantRetiredOnce(h, doubt, 1)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRefusedWrite)
	})

	t.Run("I/the forgotten send's late acknowledgement, its result withheld, the agent in no prompt at the bound", func(t *testing.T) {
		h, gated, doubt := forgottenSendInDoubt(t)
		acknowledgedLate(t, h, gated, doubt)

		h.advance(pastTheWindowsBound)

		wantResentInDoubt(h, doubt, 1, doubtByRefusedWrite)
	})

	t.Run("I/the forgotten send's late acknowledgement, its result withheld, the agent in a prompt at the bound", func(t *testing.T) {
		h, gated, doubt := forgottenSendInDoubt(t)
		acknowledgedLate(t, h, gated, doubt)
		h.conn.SetStreaming(true)

		h.advance(pastTheWindowsBound)
		h.wantState(StateWorking)
		wantStillInDoubt(h, doubt, "the bound while the agent is in a prompt")
		h.wantPrompts(1)
		wantNoLine(h, ResentInDoubtLine)

		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantStillInDoubt(h, doubt, "that turn's end, with no result")
		h.wantPrompts(1)
		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, 1, doubtByRefusedWrite)
	})

	t.Run("I/the forgotten send's late acknowledgement, its result withheld, the agent answers neither the result nor the question at the bound", func(t *testing.T) {
		h, gated, doubt := forgottenSendInDoubt(t)
		acknowledgedLate(t, h, gated, doubt)
		h.conn.FailGetState(context.DeadlineExceeded)

		h.advance(pastTheWindowsBound)

		wantResentInDoubt(h, doubt, 1, doubtByRefusedWrite)
	})

	t.Run("I/the forgotten send's late busy refusal", func(t *testing.T) {
		h, gated, doubt := forgottenSendInDoubt(t)
		gated.FailPrompt(busyRefusal())
		gated.release <- struct{}{}
		h.settle(h.m)
		gated.FailPrompt(nil)
		for range 4 {
			gated.release <- struct{}{}
		}
		if p := h.claim().Pending; p == nil || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after the forgotten send's busy refusal the claim holds %+v, want the task taken back, unconfirmed", p)
		}
		h.wantState(StateWorking)
		before := len(h.prompts())
		h.advance(pastTheWindowsBound)

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		sent := h.wantPrompts(before + 1)[before]
		if p := h.pending(); sent.DeliveryID != p.ID || sent.Message != deliver.Task {
			t.Fatalf("at the busy turn's end the task went out as %+v with %+v pending, want one prompt of %q under the pending id", sent, p, deliver.Task)
		}
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: sent.DeliveryID})
		h.advance(pastARestartsBound)

		h.wantPrompts(before + 1)
		if deliveryRetired(h, doubt) {
			t.Fatalf("the store retired %s (delivery writes %v), want its confirmation taken back, not retired", doubt, h.store.deliveryLog())
		}
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRefusedWrite)
		wantNoLine(h, ResentInDoubtLine)
	})

	t.Run("I/the bound while the write window is open", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		gated := gateConn(h)
		doubt := confirmWhileTheSendWaits(h, gated, deliver)
		refuseTheBusyTakeBack(h, s, gated)
		wantReread(h)
		wantStoredConfirmed(h, doubt)
		before := len(h.prompts())

		wantWindowAnswer(t, "the foreign turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the foreign turn's end")

		h.advance(pastARestartsBound)
		h.wantPrompts(before)
		wantStillInDoubt(h, doubt, "the bound's length inside the write window")
		wantNoLine(h, ResentInDoubtLine)

		h.advance(testProbe - pastARestartsBound + boundSlack)

		wantResentInDoubt(h, doubt, before, doubtByRefusedWrite)
	})

	t.Run("I/the bound under a project pause's held suspension", func(t *testing.T) {
		h, flag, stops := pauseHarness(t, queuedClaim())
		doubt := workingInDoubt(h, deliver)
		flag.set(7)
		if err := h.handle(pauseStop(h.token, 7)); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("fixture: the pause's stop of a claim in a turn answered %v, want it held", err)
		}
		before := len(h.prompts())

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.wantState(StateIdle)
		stops.wantStops(t)
		h.wantCalls("Suspend", 0)
		wantStillInDoubt(h, doubt, "the turn's end under the pause's hold")

		h.advance(pastARestartsBound)
		stored, ok := h.store.delivery(h.token)
		if !ok || stored.ID != doubt || !stored.ConfirmedAt.IsZero() || deliveryRetired(h, doubt) {
			t.Fatalf("past the bound the store holds %+v (held %t, delivery writes %v), want %s taken back under its id, unconfirmed",
				stored, ok, h.store.deliveryLog(), doubt)
		}
		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		h.wantPrompts(before)
		h.wantState(StateIdle)

		h.must(pauseStop(h.token, 7))
		h.wantState(StateSuspended)
		stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true})

		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})
		h.must(RequestRuleResume{Claim: h.token, Reason: "the pause ended"})
		h.relaunched()

		if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != stored.ID || !strings.HasSuffix(sent.Message, deliver.Task) {
			t.Fatalf("after the resume the task went out as %+v, want one prompt of %q under %s", sent, deliver.Task, stored.ID)
		}
		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	})

	t.Run("I/the bound during a compaction", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		doubt := restartedInDoubt(h, deliver)
		before := len(h.prompts())
		release, compacted := h.compactHeld()

		h.advance(pastARestartsBound)
		h.wantPrompts(before)
		if deliveryRetired(h, doubt) {
			t.Fatalf("the store retired %s during the compaction (delivery writes %v), want it never deleted", doubt, h.store.deliveryLog())
		}

		release()
		if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
			t.Fatalf("compact: %v", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.advance(boundSlack)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})

	t.Run("I/the bound during an answered update round", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		doubt := restartedInDoubt(h, deliver)
		h.openUpdate(testRound, testReasons)
		h.signalUpdate("c0ffee")
		before := len(h.prompts())

		h.advance(pastARestartsBound)
		stored, ok := h.store.delivery(h.token)
		if !ok || stored.ID != doubt || !stored.ConfirmedAt.IsZero() || deliveryRetired(h, doubt) {
			t.Fatalf("past the bound the store holds %+v (held %t, delivery writes %v), want %s taken back under its id, unconfirmed",
				stored, ok, h.store.deliveryLog(), doubt)
		}
		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		h.wantPrompts(before)

		h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

		if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != stored.ID {
			t.Fatalf("after the round ended the task went out as %+v, want under %s", sent, stored.ID)
		}
		wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	})

	t.Run("I/a newer task arrives (queue) before the bound", func(t *testing.T) {
		h := newHarness(t)
		doubt, ended := toldInDoubt(h, deliver)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantStillInDoubt(h, doubt, "the turn's end")
		before := len(h.prompts())

		newer := RequestDeliver{Claim: h.token, Task: "review the change", ID: "outbox:newer"}
		h.must(newer)

		if !deliveryRetired(h, doubt) {
			t.Fatalf("after the newer task arrived the store has not retired %s (delivery writes %v), want the doubtful task retired", doubt, h.store.deliveryLog())
		}
		h.wantEndedTold(false, "", "after the newer task retired the doubtful confirmation")
		sent := h.wantPrompts(before + 1)[before]
		if want := relaunchSentence(ended.inFrontOf(Delivery{}), true) + "\n\n" + newer.Task; sent.DeliveryID != newer.ID || sent.Message != want {
			t.Fatalf("the newer task went out as %+v, want %s carrying the untold record's sentence: %q", sent, newer.ID, want)
		}
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: newer.ID})
		h.advance(pastARestartsBound)

		h.wantPrompts(before + 1)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
		wantNoLine(h, ResentInDoubtLine)
	})

	t.Run("I/RetireStoppedTask before the bound", func(t *testing.T) {
		const run, stoppedEntry = 5, 3
		stopped := RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:3",
			Phase: phase.Implementing, Generation: run, Entry: stoppedEntry}
		h := newHarness(t)
		doubt, ended := toldInDoubt(h, stopped)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantStillInDoubt(h, doubt, "the turn's end")
		before := len(h.prompts())

		retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry)
		h.settle(h.m)
		if err != nil || !retired {
			t.Fatalf("RetireStoppedTask answered %t, %v; want the stopped phase's task retired", retired, err)
		}

		if !deliveryRetired(h, doubt) {
			t.Fatalf("after RetireStoppedTask the store has not retired %s (delivery writes %v)", doubt, h.store.deliveryLog())
		}
		h.wantEndedTold(false, "", "after RetireStoppedTask retired the doubtful confirmation")
		sent := h.wantPrompts(before + 1)[before]
		if !relaunchTask(sent.DeliveryID) || sent.Message != RelaunchSentence(ended) {
			t.Fatalf("after RetireStoppedTask the claim was sent %+v, want the daemon's own delivery of the untold record, %q", sent, RelaunchSentence(ended))
		}
		if p := h.pending(); p.ID != sent.DeliveryID || p.Phase != "" {
			t.Fatalf("after RetireStoppedTask the claim holds %+v, want the record's delivery %s, which names no phase", p, sent.DeliveryID)
		}
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: sent.DeliveryID})
		h.advance(pastARestartsBound)

		h.wantPrompts(before + 1)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
		wantNoLine(h, ResentInDoubtLine)
	})
}

func toldWhileTheSendWaits(h *harness, deliver RequestDeliver) (string, EndedWork) {
	h.t.Helper()
	h.reach(StateReady)
	h.must(deliver)
	h.must(StreamTurnStart{Claim: h.token})
	h.reportActivity("subagent")
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	ended := h.claim().EndedWork
	if !ended.Tells() || !ended.TaskTurn || !slices.Contains(ended.Kinds, "subagent") {
		h.t.Fatalf("fixture: the death recorded %+v, want an untold record of the task's turn naming the subagent", ended)
	}
	gated := gateConn(h)
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	h.register()
	if err := h.m.Handle(h.ctx, RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); err != nil {
		h.t.Fatalf("fixture: the relaunched process's ready: %v", err)
	}
	doubt := waitFor(h.t, "the relaunched task's send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		h.t.Fatalf("fixture: the turn's start: %v", err)
	}
	wantStoredConfirmed(h, doubt)
	h.wantEndedTold(true, doubt, "fixture: once the turn that started while the task's send waited confirmed it")
	gated.release <- struct{}{}
	testwait.Returns(h.t, "the machine's decisions in flight to end", h.m.Wait)
	for range 4 {
		gated.release <- struct{}{}
	}
	if resent := h.wantPrompts(2)[1]; resent.DeliveryID != doubt || !strings.HasPrefix(resent.Message, relaunchSentence(ended, true)) {
		h.t.Fatalf("fixture: the relaunched task went out as %+v, want %s behind the record's sentence", resent, doubt)
	}
	if outstanding := h.outstanding(); !slices.Equal(outstanding, []string{doubt}) {
		h.t.Fatalf("fixture: the prompts waiting on a result are %v, want %s's: the send's acknowledgement landed", outstanding, doubt)
	}
	h.wantState(StateWorking)
	return doubt, ended
}

func wantTheRecordToldAgain(h *harness, ended EndedWork, before int, returned RequestDeliver) {
	h.t.Helper()
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if len(h.prompts()) == before {
		h.must(returned)
	}
	sent := h.prompts()
	if len(sent) <= before {
		h.t.Fatalf("after the retirement and the turn's end the claim was sent nothing, want the record's sentence")
	}
	next, behind := sent[before], relaunchSentence(ended.inFrontOf(Delivery{}), true)+"\n\n"+returned.Task
	if !(relaunchTask(next.DeliveryID) && next.Message == RelaunchSentence(ended)) && !(next.DeliveryID == returned.ID && next.Message == behind) {
		h.t.Fatalf("after the retirement the claim was sent %+v first, want the daemon's own delivery of the untold record, %q, or %s behind it, %q",
			next, RelaunchSentence(ended), returned.ID, behind)
	}
}

func TestARetirementOfADoubtfulConfirmationTellsTheEarlierEndAgain(t *testing.T) {
	t.Parallel()
	const run, stoppedEntry = 5, 3
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}
	newer := RequestDeliver{Claim: testToken, Task: "review the change", ID: "outbox:newer"}
	stopped := RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:3",
		Phase: phase.Implementing, Generation: run, Entry: stoppedEntry}
	returned := RequestDeliver{Claim: testToken, Task: "carry the implementation on after the wait", ID: "outbox:9",
		Phase: phase.Implementing, Generation: run, Entry: stoppedEntry + 1}
	queueTheNewer := func(h *harness, doubt string) {
		h.t.Helper()
		h.must(newer)
		if stored, ok := h.store.delivery(h.token); !deliveryRetired(h, doubt) || !ok || stored.ID != newer.ID {
			h.t.Fatalf("after the newer task arrived the store holds %+v (held %t, delivery writes %v), want %s retired and the newer task %s in its place",
				stored, ok, h.store.deliveryLog(), doubt, newer.ID)
		}
	}
	retireTheStopped := func(h *harness, doubt string) {
		h.t.Helper()
		retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry)
		h.settle(h.m)
		if err != nil || !retired || !deliveryRetired(h, doubt) {
			h.t.Fatalf("RetireStoppedTask answered %t, %v (delivery writes %v); want the stopped phase's task %s retired",
				retired, err, h.store.deliveryLog(), doubt)
		}
	}
	wantTheNewerSent := func(h *harness, before int, want string) {
		h.t.Helper()
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != newer.ID || sent.Message != want {
			h.t.Fatalf("the newer task went out as %+v, want %s as %q", sent, newer.ID, want)
		}
	}

	t.Run("queue", func(t *testing.T) {
		t.Run("EndedWork", func(t *testing.T) {
			h := newHarness(t)
			doubt, ended := toldWhileTheSendWaits(h, deliver)
			before := len(h.prompts())

			queueTheNewer(h, doubt)

			h.wantEndedTold(false, "", "after the newer task retired the task whose confirmation was in doubt")
			wantTheNewerSent(h, before, relaunchSentence(ended.inFrontOf(Delivery{}), true)+"\n\n"+newer.Task)
		})

		t.Run("Abandoned", func(t *testing.T) {
			h := newHarness(t)
			h.abandonSession()
			h.registerFresh()
			gated := gateConn(h)
			doubt := confirmWhileTheSendWaits(h, gated, deliver)
			h.wantAbandonedToldBy(doubt, "fixture: once the turn that started while the task's send waited confirmed it")
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			for range 4 {
				gated.release <- struct{}{}
			}
			if outstanding := h.outstanding(); !slices.Equal(outstanding, []string{doubt}) {
				t.Fatalf("fixture: the prompts waiting on a result are %v, want %s's", outstanding, doubt)
			}
			h.wantState(StateWorking)
			before := len(h.prompts())

			queueTheNewer(h, doubt)

			h.wantAbandonedToldBy("", "after the newer task retired the task whose confirmation was in doubt")
			wantTheNewerSent(h, before, abandonedTask(h.claim(), nil, true)+newer.Task)
		})

		t.Run("a record another delivery told", func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(deliver)
			h.must(StreamTurnStart{Claim: h.token})
			h.reportActivity("subagent")
			h.observe(runtime.Gone)
			h.relaunched()
			earlier := h.wantPrompts(2)[1].DeliveryID
			h.must(StreamTurnStart{Claim: h.token})
			h.must(StreamTurnEnd{Claim: h.token})
			if p := h.claim().Pending; p != nil {
				t.Fatalf("fixture: after the earlier task's turn and result the claim holds %+v, want it retired", p)
			}
			h.wantEndedTold(true, earlier, "fixture: once the earlier task's turn took the record's sentence")
			gated := gateConn(h)
			doubt := confirmWhileTheSendWaits(h, gated, RequestDeliver{Claim: testToken, Task: "the second task"})
			gated.release <- struct{}{}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			for range 4 {
				gated.release <- struct{}{}
			}
			if sent := h.wantPrompts(3)[2]; sent.DeliveryID != doubt || sent.Message != "the second task" {
				t.Fatalf("fixture: the second task went out as %+v, want %s carrying no sentence", sent, doubt)
			}
			if outstanding := h.outstanding(); !slices.Equal(outstanding, []string{doubt}) {
				t.Fatalf("fixture: the prompts waiting on a result are %v, want %s's", outstanding, doubt)
			}
			h.wantEndedTold(true, earlier, "fixture: once the second task's turn began")
			before := len(h.prompts())

			queueTheNewer(h, doubt)

			h.wantEndedTold(true, earlier, "after the newer task retired a task whose confirmation told nothing")
			wantTheNewerSent(h, before, newer.Task)
		})
	})

	t.Run("stopped phase", func(t *testing.T) {
		h := newHarness(t)
		doubt, ended := toldWhileTheSendWaits(h, stopped)
		before := len(h.prompts())

		retireTheStopped(h, doubt)

		h.wantEndedTold(false, "", "after RetireStoppedTask retired the task whose confirmation was in doubt")
		wantTheRecordToldAgain(h, ended, before, returned)
	})

	t.Run("queue after the result", func(t *testing.T) {
		h := newHarness(t)
		doubt, _ := toldWhileTheSendWaits(h, deliver)
		h.must(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true})
		h.wantState(StateWorking)
		if p := h.pending(); p.ID != doubt {
			t.Fatalf("fixture: after the task's clean result in its turn the claim holds %+v, want %s still pending", p, doubt)
		}
		before := len(h.prompts())

		queueTheNewer(h, doubt)

		h.wantEndedTold(true, doubt, "after the newer task retired a task whose clean result backed its confirmation")
		wantTheNewerSent(h, before, newer.Task)
	})

	t.Run("stopped phase after the result", func(t *testing.T) {
		h := newHarness(t)
		doubt, _ := toldWhileTheSendWaits(h, stopped)
		h.must(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true})
		h.wantState(StateWorking)
		if p := h.pending(); p.ID != doubt {
			t.Fatalf("fixture: after the task's clean result in its turn the claim holds %+v, want %s still pending", p, doubt)
		}
		before := len(h.prompts())

		retireTheStopped(h, doubt)

		h.wantEndedTold(true, doubt, "after RetireStoppedTask retired a task whose clean result backed its confirmation")
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.wantPrompts(before)
		h.must(returned)
		if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != returned.ID || sent.Message != returned.Task {
			t.Fatalf("the return's task went out as %+v, want %s as its task alone", sent, returned.ID)
		}
	})

	t.Run("queue after a restart", func(t *testing.T) {
		h := newHarness(t)
		doubt, ended := toldInDoubt(h, deliver)
		wantStoredConfirmed(h, doubt)
		h.wantEndedTold(true, doubt, "fixture: after the restart")
		before := len(h.prompts())

		queueTheNewer(h, doubt)

		h.wantEndedTold(false, "", "after the newer task retired the task whose stored confirmation was in doubt")
		wantTheNewerSent(h, before, relaunchSentence(ended.inFrontOf(Delivery{}), true)+"\n\n"+newer.Task)
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: newer.ID})
		h.advance(pastARestartsBound)

		h.wantPrompts(before + 1)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
		wantNoLine(h, ResentInDoubtLine)
	})

	t.Run("refused retirement", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		doubt, ended := toldWhileTheSendWaits(h, stopped)
		before := len(h.prompts())
		mark := s.mark()
		s.refuseCalls("RetireDelivery")
		retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry)
		h.settle(h.m)
		s.refuseWhere(nil)
		if retired || !errors.Is(err, s.err) || !slices.Contains(s.since(mark), "RetireDelivery"+refusedCall) {
			t.Fatalf("fixture: RetireStoppedTask answered %t, %v (store calls %v), want the store's refusal of its RetireDelivery", retired, err, s.since(mark))
		}
		wantReread(h)
		wantStoredConfirmed(h, doubt)
		h.wantEndedTold(true, doubt, "fixture: after the refused retirement, which leaves the row as it was")
		h.wantState(StateWorking)

		h.advance(testProbe)
		mark = s.mark()
		var retiredWith []Claim
		s.refuseWhere(func(method string, c Claim) bool {
			if method == "RetireDelivery" {
				retiredWith = append(retiredWith, c)
			}
			return false
		})
		retired, err = h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry)
		h.settle(h.m)
		s.refuseWhere(nil)
		if calls := s.since(mark); err != nil || !retired || len(calls) == 0 || calls[0] != "RetireDelivery" || len(retiredWith) != 1 ||
			!deliveryRetired(h, doubt) {
			t.Fatalf("the retry of RetireStoppedTask answered %t, %v with the store calls %v (delivery writes %v), want one RetireDelivery of %s, its first write",
				retired, err, calls, h.store.deliveryLog(), doubt)
		}
		if e := retiredWith[0].EndedWork; e.Told || e.ToldBy != "" {
			t.Fatalf("the retry's retirement wrote the record of the earlier let-go told=%v by %q with the delete, want it untold in that same write: the rebuilt machine reads the stored confirmation as in doubt",
				e.Told, e.ToldBy)
		}
		h.wantEndedTold(false, "", "after the retry of the refused retirement")
		wantTheRecordToldAgain(h, ended, before, returned)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRefusedWrite)
		wantNoLine(h, ResentInDoubtLine)
	})

	t.Run("daemon suspension at the end of a doubtful turn", func(t *testing.T) {
		h := newHarness(t)
		doubt, ended := toldWhileTheSendWaits(h, stopped)
		h.reportActivity()
		if err := h.handle(RequestSuspend{Claim: h.token, Reason: "LEGION-209 left implementing", By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("fixture: the daemon's suspension of a claim in a turn answered %v, want it held for the turn's end", err)
		}

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.wantState(StateSuspended)
		if !deliveryRetired(h, doubt) {
			t.Fatalf("after the daemon's suspension the store has not retired %s (delivery writes %v), want the phase's task retired with its phase (settle)",
				doubt, h.store.deliveryLog())
		}
		h.wantEndedTold(false, "", "after the daemon's suspension let the process go at the end of the doubtful turn (recordEnd)")
		before := len(h.prompts())
		next := RequestDeliver{Claim: testToken, Task: "carry the implementation on", Phase: phase.Implementing, Generation: run + 1}
		h.must(next)
		h.relaunched()

		if sent, want := h.wantPrompts(before + 1)[before], relaunchSentence(ended.inFrontOf(Delivery{}), true)+"\n\n"+next.Task; sent.Message != want {
			t.Fatalf("the next task went out as %+v, want it behind the untold record's sentence: %q", sent, want)
		}
	})
}

func TestAStoppedClaimDropsALeftPhaseTaskInDoubtForANewerStart(t *testing.T) {
	t.Parallel()
	phaseTask := RequestDeliver{Claim: testToken, Task: "test the change", Phase: phase.Testing, Generation: 1}
	opened := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	lookTask := RequestDeliver{
		Claim: testToken, ID: "outbox:look-1", Row: 9,
		Task:       "Production check of LEGION-209 (look 1).",
		Generation: 1, CheckLook: CheckLook{Look: 1, OpenedAt: opened}, LookID: "LOOKID00000000000000000001",
	}

	stopInDoubt := func(t *testing.T, holds *atomic.Bool) (*harness, string) {
		t.Helper()
		h := newBareHarness(t)
		h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return holds.Load(), nil }
		if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		doubt := workingInDoubt(h, phaseTask)
		h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
		h.wantState(StateRetired)
		stored, ok := h.store.delivery(h.token)
		if p := h.claim().Pending; !ok || p == nil || p.ID != doubt || !stored.ConfirmedAt.IsZero() {
			t.Fatalf("after RequestStop the claim holds %+v and store %+v (held %t), want %s kept unconfirmed", p, stored, ok, doubt)
		}
		h.must(RequestRetry{Claim: h.token})
		h.wantState(StateLaunching)
		return h, doubt
	}

	t.Run("issue left the phase", func(t *testing.T) {
		var holds atomic.Bool
		holds.Store(true)
		h, doubt := stopInDoubt(t, &holds)
		holds.Store(false)

		h.must(lookTask)

		if !deliveryRetired(h, doubt) {
			t.Fatalf("the store has not retired %s (delivery writes %v), want the left-phase task dropped for the newer task",
				doubt, h.store.deliveryLog())
		}
		p := h.pending()
		if p.ID != lookTask.ID || p.CheckLook.Look != 1 {
			t.Fatalf("pending = %+v, want %s queued in place of the left-phase task", p, lookTask.ID)
		}
		if stored, ok := h.store.delivery(h.token); !ok || stored.ID != lookTask.ID {
			t.Fatalf("stored delivery = %+v (held %t), want %s", stored, ok, lookTask.ID)
		}
	})

	t.Run("phase still holds", func(t *testing.T) {
		var holds atomic.Bool
		holds.Store(true)
		h, doubt := stopInDoubt(t, &holds)

		if err := h.handle(lookTask); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("delivering behind a task whose phase still holds = %v, want ErrDeliveryPending", err)
		}
		if p := h.pending(); p.ID != doubt || deliveryRetired(h, doubt) {
			t.Fatalf("pending = %+v (delivery writes %v), want %s kept while its phase still holds", p, h.store.deliveryLog(), doubt)
		}
	})

	t.Run("send in flight or prompt outstanding", func(t *testing.T) {
		var holds atomic.Bool
		holds.Store(true)
		h := newBareHarness(t)
		h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return holds.Load(), nil }
		if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateReady)
		gated := gateConn(h)
		first := RequestDeliver{Claim: testToken, ID: "outbox:phase", Task: "test the change", Phase: phase.Testing, Generation: 1}
		if err := h.m.Handle(h.ctx, first); err != nil {
			t.Fatalf("start phase task send: %v", err)
		}
		waitFor(t, "phase task send", gated.entered)
		holds.Store(false)

		if err := h.m.Handle(h.ctx, lookTask); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("delivering while left-phase send is in flight = %v, want ErrDeliveryPending", err)
		}
		if p := h.pending(); p.ID != first.ID || deliveryRetired(h, first.ID) {
			t.Fatalf("pending while send is in flight = %+v (delivery writes %v), want %s kept", p, h.store.deliveryLog(), first.ID)
		}

		gated.release <- struct{}{}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.conns.Register(h.token, h.conn)

		if got := h.outstanding(); !slices.Equal(got, []string{first.ID}) {
			t.Fatalf("control: after the acknowledgement the machine waits on %v, want %s", got, first.ID)
		}
		if err := h.handle(lookTask); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("delivering while the left-phase task's prompt waits on its result = %v, want ErrDeliveryPending", err)
		}
		if p := h.pending(); p.ID != first.ID || deliveryRetired(h, first.ID) {
			t.Fatalf("pending while its prompt waits on its result = %+v (delivery writes %v), want %s kept", p, h.store.deliveryLog(), first.ID)
		}

		h.must(StreamPromptResult{Claim: h.token, DeliveryID: first.ID})
		h.must(lookTask)
		if p := h.pending(); p.ID != lookTask.ID {
			t.Fatalf("after the prompt's result pending = %+v (delivery writes %v), want the left-phase task dropped and %s queued",
				p, h.store.deliveryLog(), lookTask.ID)
		}
		if stored, ok := h.store.delivery(h.token); !ok || stored.ID != lookTask.ID {
			t.Fatalf("stored delivery = %+v (held %t), want %s", stored, ok, lookTask.ID)
		}
	})

	t.Run("owed retirement", func(t *testing.T) {
		var holds atomic.Bool
		holds.Store(true)
		h, doubt := stopInDoubt(t, &holds)
		holds.Store(false)

		owed := brokenConnection()
		h.store.fail("RetireDelivery", owed)
		if err := h.handle(lookTask); !errors.Is(err, owed) {
			t.Fatalf("delivering over the left-phase task while its retirement fails = %v, want the store's failure", err)
		}
		stored, held := h.store.delivery(h.token)
		if p := h.claim().Pending; p != nil || !held || stored.ID != doubt {
			t.Fatalf("control: after the failed retirement the claim holds %+v and the store %+v (held %t), want nothing pending and %s still stored",
				p, stored, held, doubt)
		}

		if err := h.handle(lookTask); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("delivering while the retirement is still owed = %v, want ErrDeliveryPending", err)
		}
		if stored, ok := h.store.delivery(h.token); !ok || stored.ID != doubt {
			t.Fatalf("while the retirement is owed the store holds %+v (held %t), want %s, not written over", stored, ok, doubt)
		}

		h.store.fail("RetireDelivery", nil)
		h.must(lookTask)
		writes := h.store.deliveryLog()
		if retired, queued := slices.Index(writes, "retire "+doubt), slices.Index(writes, "put "+lookTask.ID); retired < 0 || queued < retired {
			t.Fatalf("delivery writes %v, want %s retired and then %s written", writes, doubt, lookTask.ID)
		}
		if p := h.pending(); p.ID != lookTask.ID {
			t.Fatalf("pending = %+v, want %s queued once the owed retirement landed", p, lookTask.ID)
		}
		if stored, ok := h.store.delivery(h.token); !ok || stored.ID != lookTask.ID {
			t.Fatalf("stored delivery = %+v (held %t), want %s", stored, ok, lookTask.ID)
		}
	})
}
