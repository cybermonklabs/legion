package supervise

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// The rows of R1 and R2 of dispatch://INFRA-7658: after the daemon builds a claim's machine again
// from the stored row (the read after a refused claim write, reread, or a daemon restart,
// NewMachine), a pending task whose confirmation rests on no successful result of its prompt waits
// for that result, and goes out again when none comes within the bound; the restart's question
// confirms on the agent's word alone and waits the same way. Each test reads only what is seen
// from outside the machine: the prompts the connection received, the stored row, the log records
// and the claim's state.

// The event R2's two lines name: what left the confirmation in doubt (AwaitsResultLine,
// ResentInDoubtLine). Each is a literal, not the machine's own constant, so it pins the exact event
// string the production check reads off those lines.
const (
	doubtByRefusedWrite = "refused claim write"
	doubtByRestart      = "daemon restart"
	doubtByQuestion     = "restart question"
)

// The bound ends at the later of testRPC after the turn's end as the rebuilt machine observes it
// and the end of the write window a refused write's read opens (testProbe after that read). A row
// moves the clock past it by boundSlack and no further: the prompt that goes out at the bound arms
// the wait for its turn (TimerTurn, testRPC), and a clock moved past that wait would take the task
// back again under another id (noTurn), so the row's reading of the resend would depend on when its
// acknowledgement reached the machine.
const (
	boundSlack = testRPC / 2
	// pastARestartsBound is past the bound of a machine with no write window: testRPC after the
	// turn's end, or after the hello for a claim built over a turn already ended.
	pastARestartsBound = testRPC + boundSlack
	// pastTheWindowsBound is past the bound of a machine built by a refused write's read whose turn
	// ends at that read: the window's end, testProbe after it.
	pastTheWindowsBound = testProbe + boundSlack
)

// gateConn registers h's own connection behind a gate (gatedConn): each prompt waits at the door
// until the test lets it through, and the prompts it lets through are the harness's own
// (harness.prompts).
func gateConn(h *harness) *gatedConn {
	h.t.Helper()
	gated := newGatedConn()
	gated.Conn = h.conn
	h.conns.Register(h.token, gated)
	return gated
}

// confirmWhileTheSendWaits sends deliver's task through the gate and starts a turn while the
// task's prompt waits there, so the turn is taken for the task's (turnAnswers) and confirms it
// with its send still in flight: a confirmation in doubt (confirmationInDoubt). It answers the
// task's delivery id, which the stored row holds confirmed.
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

// refuseDeliveryWrites picks the writes of a pending delivery, with the claim or alone, and the
// mark of its prompt's clean result (MarkDeliveryRan).
func refuseDeliveryWrites(method string, _ Claim) bool {
	return method == "PutDelivery" || method == "PutClaimAndDelivery" || method == "MarkDeliveryRan"
}

// refuseTheBusyTakeBack answers the gated send busy, which takes back the confirmation the turn
// made (refused), and refuses that take-back's write, so the machine is built again over the
// stored row, which still holds the confirmation (settleRefusal, reread). The connection then
// takes every prompt: the gate lets the next ones through.
func refuseTheBusyTakeBack(h *harness, s *refusingStore, gated *gatedConn) {
	h.t.Helper()
	s.refuseWhere(refuseDeliveryWrites)
	gated.FailPrompt(busyRefusal())
	gated.release <- struct{}{}
	h.m.Wait()
	s.refuseWhere(nil)
	gated.FailPrompt(nil)
	for range 4 {
		gated.release <- struct{}{}
	}
}

// refuseAReady refuses the claim write of a decision that has nothing to do with the task: the
// agent saying ready again in its turn (reready), whose write of the claim the store refuses, so
// the machine is built again over the stored row (settleRefusal, reread).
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

// wantStoredConfirmed is the fixture's stored row before the event under test: the pending
// delivery id, confirmed. A row that does not hold it proves nothing of a confirmation in doubt.
func wantStoredConfirmed(h *harness, id string) Delivery {
	h.t.Helper()
	stored := h.store.load(h.token).Pending
	if stored == nil || stored.ID != id || stored.ConfirmedAt.IsZero() {
		h.t.Fatalf("fixture: the stored row holds the delivery %+v, want %s confirmed", stored, id)
	}
	return *stored
}

// wantReread is the fixture's read after a refused claim write: it landed once, so the machine was
// built again from the stored row.
func wantReread(h *harness) {
	h.t.Helper()
	if lines := h.records.of(RereadLine); len(lines) != 1 {
		h.t.Fatalf("fixture: the read after the refused write was logged %d times, want once: the machine was not built again from the store", len(lines))
	}
}

// restartWithNoShim is a daemon restart (harness.restart) whose new daemon has no shim connected
// until the shim's hello.
func restartWithNoShim(h *harness) {
	h.t.Helper()
	h.conns.Remove(h.token)
	h.restart()
}

// restartInTheTurn is a daemon restart while the claim's turn runs (restartWithNoShim): the shim
// says hello with the agent still streaming, so the claim works on in that turn, and the
// connection then reports the agent streaming no more, for the turn's end the caller sends.
func restartInTheTurn(h *harness) {
	h.t.Helper()
	restartWithNoShim(h)
	h.conn.SetStreaming(true)
	h.connect()
	h.wantState(StateWorking)
	h.conn.SetStreaming(false)
}

// wantWindowAnswer is what a decision made in the window after a refused write's read answers:
// nothing, or that its claim write waits out the window (errWritesWait), which the rule owes.
func wantWindowAnswer(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil && !errors.Is(err, errWritesWait) {
		t.Fatalf("%s answered %v, want nothing or its claim write held by the window", what, err)
	}
}

// deliveryRetired is whether the store retired the delivery id (memStore.deliveryLog).
func deliveryRetired(h *harness, id string) bool {
	return slices.Contains(h.store.deliveryLog(), "retire "+id)
}

// wantStillInDoubt is a task in doubt not retired: the claim and the store both still hold the
// delivery, which waits for its own result (R1).
func wantStillInDoubt(h *harness, doubt, after string) {
	h.t.Helper()
	if p := h.claim().Pending; p == nil || p.ID != doubt {
		h.t.Fatalf("after %s the claim holds the pending delivery %+v, want %s: a task whose confirmation rests on no result waits for that result rather than being retired as served (R1)",
			after, p, doubt)
	}
	if stored, ok := h.store.delivery(h.token); !ok || stored.ID != doubt || deliveryRetired(h, doubt) {
		h.t.Fatalf("after %s the store holds the delivery %+v (held %t, delivery writes %v), want %s still stored",
			after, stored, ok, h.store.deliveryLog(), doubt)
	}
}

// attrOf is the value of r's attribute key as text, "" where r carries none.
func attrOf(r loggedRecord, key string) string {
	v, ok := r.attr(key)
	if !ok {
		return ""
	}
	return v.String()
}

// wantDoubtLines is message, one of R2's two lines, logged once for each of events, in order: each
// at Info, naming the claim, the delivery in doubt and that event. It answers the records.
func wantDoubtLines(h *harness, message, doubt string, events ...string) []loggedRecord {
	h.t.Helper()
	lines := h.records.of(message)
	if len(lines) != len(events) {
		h.t.Fatalf("%q was logged %d times (%+v), want %d (R2)", message, len(lines), lines, len(events))
	}
	for i, line := range lines {
		if line.level != slog.LevelInfo || attrOf(line, "claim") != string(h.token) || attrOf(line, "delivery") != doubt ||
			attrOf(line, "event") != events[i] {
			h.t.Fatalf("%q number %d is at %s naming claim %q, delivery %q and event %q; want Info naming claim %s, delivery %s and event %q (R2)",
				message, i+1, line.level, attrOf(line, "claim"), attrOf(line, "delivery"), attrOf(line, "event"), h.token, doubt, events[i])
		}
	}
	return lines
}

// wantNoLine is message, one of R2's two lines, never logged.
func wantNoLine(h *harness, message string) {
	h.t.Helper()
	if lines := h.records.of(message); len(lines) != 0 {
		h.t.Fatalf("%q was logged %d times (%+v), want none", message, len(lines), lines)
	}
}

// wantSentAs is the resend line's sentAs: the id the task holds once the take-back returns.
func wantSentAs(h *harness, line loggedRecord, want string) {
	h.t.Helper()
	if got := attrOf(line, "sentAs"); got != want {
		h.t.Fatalf("%q names sentAs %q, want %q, the id the task holds once the take-back returns (R2)", line.message, got, want)
	}
}

// wantResentInDoubt is wantResentAfterBuilds for a task the machine found in doubt once: each of
// R2's lines was logged once, naming event. It answers the id the task went out under.
func wantResentInDoubt(h *harness, doubt string, before int, event string) string {
	h.t.Helper()
	return wantResentAfterBuilds(h, doubt, before, event, event)
}

// wantResentAfterBuilds is the end of a task in doubt whose result never came, read once the clock
// has passed the bound: the store never retired the delivery in doubt, one prompt of the task went
// out after the first before prompts, under the id the stored row holds now and not the id in
// doubt, the resend line was logged once, naming resendEvent and, as its sentAs, that id, and the
// waits line once for each of waitsEvents, in order: once for each time the machine found the task
// in doubt, at a build from the store or at the restart question's confirmation. It answers the id
// the task went out under.
func wantResentAfterBuilds(h *harness, doubt string, before int, resendEvent string, waitsEvents ...string) string {
	h.t.Helper()
	if deliveryRetired(h, doubt) {
		h.t.Fatalf("the store retired the delivery in doubt %s (delivery writes %v), want it never deleted: no result of the task came, so it goes out again rather than being retired as served (R1)",
			doubt, h.store.deliveryLog())
	}
	stored, ok := h.store.delivery(h.token)
	if !ok || stored.ID == doubt {
		h.t.Fatalf("past the bound the store holds the delivery %+v (held %t), want the task taken back under a new id (R1)", stored, ok)
	}
	if sent := h.prompts()[before:]; len(sent) != 1 || sent[0].DeliveryID != stored.ID {
		h.t.Fatalf("past the bound the task was sent %+v, want one prompt of it under the id the store holds, %s, not the id in doubt %s (R1)",
			sent, stored.ID, doubt)
	}
	wantSentAs(h, wantDoubtLines(h, ResentInDoubtLine, doubt, resendEvent)[0], stored.ID)
	wantDoubtLines(h, AwaitsResultLine, doubt, waitsEvents...)
	return stored.ID
}

// wantRetiredOnce is a task retired as served once, with no second prompt: neither the claim nor
// the store holds it, the store retired it, prompts prompts went out in all, and no resend line.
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

// firstAdoptionGate holds the first adoption of the working copy until the test answers it, and
// lets every later one through, where gatedAdoption holds each: the send a rebuild forgets waits
// at its adoption, and the send after the bound adopts at once. The answer is the held adoption's
// error, nil to let it through to the runtime.
type firstAdoptionGate struct {
	*fake.Runtime
	entered chan string
	answer  chan error
	calls   atomic.Int32
}

func (g *firstAdoptionGate) AdoptWorkingCopy(ctx context.Context, loc runtime.Locator, id runtime.GitIdentity, branch string) error {
	if g.calls.Add(1) == 1 {
		g.entered <- string(loc.Claim)
		select {
		case err := <-g.answer:
			if err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return g.Runtime.AdoptWorkingCopy(ctx, loc, id, branch)
}

// adoptingInDoubt is a phase task whose send waits at its adoption of the working copy
// (firstAdoptionGate) when a turn starts: the turn is taken for the task's and confirms it with the
// send in flight, and then a claim write of another decision is refused (refuseAReady), so the
// machine is built again over the stored row, which holds the confirmation, with the send
// forgotten (giveBackHeld). The adoption is still held. It answers the delivery in doubt.
func adoptingInDoubt(t *testing.T) (*harness, *firstAdoptionGate, string) {
	t.Helper()
	gate := &firstAdoptionGate{entered: make(chan string, 1), answer: make(chan error, 1)}
	h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
		}
		gate.Runtime = h.rt
		h.deps.Runtime = gate
	})
	h.reach(StateReady)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "implement the plan", Phase: phase.Implementing, Generation: 7}); err != nil {
		t.Fatalf("queue the phase task: %v", err)
	}
	waitFor(t, "the task's adoption of the working copy", gate.entered)
	doubt := h.pending().ID
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatalf("the turn's start: %v", err)
	}
	wantStoredConfirmed(h, doubt)
	refuseAReady(h, s)
	wantStoredConfirmed(h, doubt)
	return h, gate, doubt
}

// restartedInDoubt is workingInDoubt whose turn then ends with no result behind it: the daemon
// restarted while the turn that confirmed deliver's task ran, and the task is not retired at that
// turn's end, since it waits for its own result. It answers the delivery in doubt.
func restartedInDoubt(h *harness, deliver RequestDeliver) string {
	h.t.Helper()
	doubt := workingInDoubt(h, deliver)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	wantStillInDoubt(h, doubt, "the turn's end")
	return doubt
}

// A stored confirmation that rests on no result, found by a build of the machine from the store,
// waits for the task's own result, and the task goes out again when none comes within the bound:
// it is not retired as served at the end of the turn that confirmed it, and the store never
// deletes it before it goes out. The plan's trace rows: R1 (c-rebuild-in-doubt (a), (b) and (e))
// and I2, one row per build from the store, and R2's resend and waits lines (c-line) in each.
//
//   - refused take-back: a turn starts while the task's send waits for its answer; the send's busy
//     answer takes the confirmation back and that write is refused, so the reread builds the
//     machine over the row that still holds the confirmation; the foreign turn ends with no result.
//   - a deferred read: the same, but the first read after the refused write fails, and the read at
//     the probe interval (TimerReread) builds the machine.
//   - restart in the turn: the same confirmation, the send's acknowledgement then lands, and the
//     daemon restarts while the turn runs (boot, the claim working); the turn ends after the hello.
//   - restart after the turn: the turn ends before its prompt's result, so the row is idle and
//     confirmed at the restart; nothing is sent before the hello, and the bound runs from the
//     hello.
//   - refused write while the send adopts: a turn starts while a phase task's send adopts the
//     working copy, and an unrelated claim write is refused, so the send is forgotten; the turn
//     ends and the adoption stays held past the bound.
//   - the forgotten send lands inside the bound, the control of the row above: the forgotten
//     send's acknowledgement adds a real wait, and its result retires the task, one prompt in all.
//
// Each row where the task goes out again asserts the resend line once, naming the delivery in
// doubt, the id the take-back gave the task (the stored pending id, the prompt's) and the event,
// and the waits line once. The last row is the control of R2's waits line: a refused first
// confirmation leaves the row unconfirmed, as TestARebuiltClaimAsksBeforeItSends, and a new claim
// holds no confirmation, so neither logs either line.
func TestARestoredDoubtGoesOutAgainWhenNoResultComes(t *testing.T) {
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	t.Run("refused take-back", func(t *testing.T) {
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
		h.advance(pastTheWindowsBound)

		wantResentInDoubt(h, doubt, before, doubtByRefusedWrite)
	})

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
		gated.release <- struct{}{} // the send's acknowledgement lands: the prompt waits on its result
		h.m.Wait()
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
		h.m.Wait()
		// The turn ends before its prompt's result, so nothing retires it (resultPending).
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

	t.Run("refused write while the send adopts", func(t *testing.T) {
		h, gate, doubt := adoptingInDoubt(t)
		before := len(h.prompts())

		// The forgotten send still waits at its adoption, so no decision here waits for it.
		wantWindowAnswer(t, "the turn's end", h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the turn's end")
		h.clock.Advance(pastTheWindowsBound)
		gate.answer <- adoptRefusal("the adoption held past the bound is answered at last")
		h.settle(h.m)

		wantResentInDoubt(h, doubt, before, doubtByRefusedWrite)
	})

	t.Run("the forgotten send lands inside the bound", func(t *testing.T) {
		h, gate, doubt := adoptingInDoubt(t)

		wantWindowAnswer(t, "the turn's end", h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token}))
		wantStillInDoubt(h, doubt, "the turn's end")
		gate.answer <- nil // the forgotten send's adoption goes through, and its prompt is acknowledged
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

// resultInTheTurn sends deliver's task, starts its turn and posts its clean result while the claim
// still works, and holds the stored row to the result: confirmed and Ran.
func resultInTheTurn(h *harness, deliver RequestDeliver) string {
	h.t.Helper()
	h.reach(StateReady)
	h.must(deliver)
	id := h.wantPrompts(1)[0].DeliveryID
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamPromptResult{Claim: h.token, DeliveryID: id, AgentInvoked: true})
	h.wantState(StateWorking)
	if stored := wantStoredConfirmed(h, id); !stored.Ran {
		h.t.Fatalf("the stored row holds %+v after the task's clean result, want Ran: the result is stored at every clean result of a task, news or none (D1)", stored)
	}
	return id
}

// storedResultThroughARefusedWrite is a result stored before a refused write's rebuild: deliver's
// task has its clean result in its turn (resultInTheTurn), a claim write of another decision is
// refused (refuseAReady), and the turn's end retires the task once, since the row the machine was
// built again over holds that result; no waits line is logged.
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

// storedResultThroughARestart is a result stored before a daemon restart: deliver's task has its
// clean result in its turn (resultInTheTurn), the daemon restarts in that turn (restartInTheTurn),
// and the turn's end retires the task once, since the row the restart built the machine over holds
// that result; no waits line is logged.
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

// A result the store recorded before the rebuild (Delivery.Ran) backs the confirmation: the turn's
// end retires the task once, no second prompt goes out, and neither of R2's lines is logged. The
// result comes while the claim still works, so the turn's end, not the result, retires the task;
// the stored row holds Ran before the rebuild, for a task with news of the approved design and one
// without (D1: the result is stored at every clean result). The plan's trace rows: R1 (c), "a result
// stored before the rebuild" (c-rebuild-in-doubt (c), c-line), and the Ran writer of "Readers and
// writers of Delivery.Ran".
//
// the Ran write refused is the conservative side of (c): the store refuses the result's write of
// the mark, so the rebuilt machine reads no result, and after the turn's end and the bound the task
// goes out again, with both lines once. Its task carries news, so the result's write of the mark is
// the same write before D1 and after it.
func TestAResultStoredBeforeTheRebuildRetiresTheTaskOnce(t *testing.T) {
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

// Every take-back of a confirmation clears the stored result with it (Delivery.credit), so a mark
// an earlier confirmation's result left never backs a later confirmation. Here a clean result
// while the claim still works stores Ran; a refusal of the pending prompt that a newer connection's
// backlog replays then takes the confirmation back (takesBackConfirmed), and the stored row holds
// Ran false; the task goes out under a new id and a later turn confirms it; the daemon restarts in
// that turn, which then ends with no result: that confirmation reads as in doubt, the waits line is
// logged once, and the task goes out again after the bound. The plan's trace row: D1, "every
// take-back clears Ran" (c-rebuild-in-doubt (c), its other side).
func TestATakeBackClearsAStoredResult(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: queuedTask, News: []byte(queuedNews)})
	first := h.wantPrompts(1)[0].DeliveryID
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamPromptResult{Claim: h.token, DeliveryID: first, AgentInvoked: true})
	if stored := wantStoredConfirmed(h, first); !stored.Ran {
		t.Fatalf("fixture: the stored row holds %+v after the task's clean result, want Ran", stored)
	}

	// A newer connection's backlog replays a refusal of the pending prompt: the turn that confirmed
	// the task was not its own.
	h.conns.Register(h.token, h.conn)
	h.must(StreamHello{Claim: h.token, Generation: h.generation()})
	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: first, Error: busyWords, Outcome: runtime.OutcomeAgentBusy, Replayed: true,
		ConnSequence: h.conn.Sequence()})
	taken := h.store.load(h.token).Pending
	if taken == nil || taken.ID == first || !taken.ConfirmedAt.IsZero() || taken.Ran {
		t.Fatalf("the stored row holds %+v after the take-back, want the task under a new id, unconfirmed, and no result recorded: a take-back clears Ran (D1)", taken)
	}

	// The foreign turn ends, the task goes out under its new id, and that prompt's turn confirms it.
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	doubt := h.wantPrompts(2)[1].DeliveryID
	if doubt != taken.ID {
		t.Fatalf("fixture: the task went out again as %s, want its new id %s", doubt, taken.ID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if stored := wantStoredConfirmed(h, doubt); stored.Ran {
		t.Fatalf("the stored row holds %+v for the later confirmation, want no result recorded for it (D1)", stored)
	}

	restartInTheTurn(h)
	before := len(h.prompts())
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	wantStillInDoubt(h, doubt, "the turn's end")
	h.advance(pastARestartsBound)

	wantResentInDoubt(h, doubt, before, doubtByRestart)
}

// retiredAtItsLiveResult is a confirmation in doubt after a daemon restart that ends at the task's
// own clean result: the daemon restarts while the task's turn runs, that turn ends live with no
// result behind it (restartedInDoubt), and the result then retires the task; past the bound one
// prompt went out in all, no resend line is logged, and the waits line was logged once, at the
// restart's build.
func retiredAtItsLiveResult(t *testing.T, deliver RequestDeliver) {
	t.Helper()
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
}

// A confirmation in doubt after a rebuild ends at the task's own clean result when it comes inside
// the bound: the task is retired, no second prompt goes out, no resend line is logged, and the
// waits line was logged once, at the build. The task is held, not retired, between the turn's end
// and that result. The plan's trace row: R1, "the task's own result after the rebuild, inside the
// bound" (c-rebuild-in-doubt (f), c-line).
//
//   - restart: live end then result: the daemon restarts while the turn runs; its live end, then
//     its result.
//   - restart: the shim's replay after the hello: the turn ended while no daemon was attached; the
//     hello's question ends it (askTurnOver), and the shim's outbox then replays the turn's end and
//     its result (internal/shim's outbox).
//   - refused write: end then result: an unrelated claim write is refused in the turn, which then
//     ends, and its result follows.
func TestARestoredDoubtEndsAtItsOwnResult(t *testing.T) {
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	t.Run("restart: live end then result", func(t *testing.T) { retiredAtItsLiveResult(t, deliver) })

	t.Run("restart: the shim's replay after the hello", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(deliver)
		doubt := h.wantPrompts(1)[0].DeliveryID
		h.must(StreamTurnStart{Claim: h.token})
		wantStoredConfirmed(h, doubt)
		restartWithNoShim(h)

		h.connect() // the agent is in no turn: the hello's question ends the turn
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

// sentByAnEarlierDaemon is the crash of TestAstraCrashBetweenTurnStartAndDeliveryPersistence: the
// daemon sent the task and the agent acknowledged it, and the daemon went down before it recorded
// the turn the task started, so the stored row holds the task acknowledged and unconfirmed. The
// daemon restarts with no shim connected. It answers the task's delivery id.
func sentByAnEarlierDaemon(h *harness) string {
	h.t.Helper()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	id := h.wantPrompts(1)[0].DeliveryID
	if stored, ok := h.store.delivery(h.token); !ok || stored.ID != id || stored.DeliveredAt.IsZero() || !stored.ConfirmedAt.IsZero() {
		h.t.Fatalf("fixture: the stored delivery is %+v (held %t), want %s acknowledged and unconfirmed", stored, ok, id)
	}
	restartWithNoShim(h)
	return id
}

// The restart's question confirms a stored task an earlier daemon's prompt carried on the agent's
// word alone, and that confirmation rests on no result, so it waits for the task's own result as a
// stored confirmation in doubt does (D5): with none within the bound after the turn's end, the task
// goes out again, and with its result it is retired once. The waits line is logged at the
// question's confirmation, with event "restart question". The plan's trace row: R1, "the restart
// question's confirmation waits for its result" (c-rebuild-in-doubt (g), c-line).
//
//   - the agent's word: the hello's send asks the agent (sendPending's question), which answers
//     that it is in a turn.
//   - a turn start naming no delivery: the shim's connection is registered and its hello not yet
//     decided (the listener registers a connection before it queues its hello) when a turn starts
//     that names no delivery, which the question takes for the task's (turnAnswers' askFirst arm).
//   - a turn start naming the pending delivery: the shim's replay names the task's prompt, so the
//     turn is that prompt's and the confirmation is not in doubt: the turn's end retires the task,
//     and neither line is logged.
func TestTheRestartQuestionsConfirmationWaitsForItsResult(t *testing.T) {
	// theAgentsWord confirms the task by the question the hello's send asks.
	theAgentsWord := func(h *harness, id string) {
		h.t.Helper()
		h.conn.SetStreaming(true)
		h.connect()
		h.wantState(StateWorking)
		h.wantPrompts(1)
		wantStoredConfirmed(h, id)
		h.conn.SetStreaming(false)
	}
	// aStartNamingNoDelivery confirms the task by a turn start the question takes for the task's.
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
			doubt := sentByAnEarlierDaemon(h)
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
		id := sentByAnEarlierDaemon(h)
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

// R2's resend line records the bound's decision to take the task back, not the send that follows:
// it is logged once for each take-back the bound decides, naming the id that take-back gave the
// task, and the send keeps its own rules. Each row is a task in doubt after a daemon restart whose
// turn ended with no result (restartedInDoubt). The plan's trace row: R2, the resend line once per
// take-back the bound decides (c-line, c-production's count).
//
//   - a pause holds the send: the line once at the bound; nothing is sent while the project's
//     pause holds the claim; after the resume one prompt of the task goes out, and no second line.
//   - the news is written again at the send: the line names the take-back's id; the send renders
//     the task's news again and sends it under the rewritten id; no second line.
//   - a busy answer to the resend: the line names id A; the resend under A is answered busy, which
//     takes the task back under id B and records the claim working; after that busy turn ends the
//     task goes out under B; the line still names A, and the busy answer adds no resend line.
//   - a refused take-back write: the store refuses the bound's take-back, which builds the machine
//     again with the doubt; the line comes twice for the same delivery, once per take-back
//     decided, and then one prompt of the task goes out.
//   - dropped for its phase before any send: the line once; the send drops the task, since its
//     issue left the task's phase, and no prompt goes out.
func TestTheResendLineRecordsTheBoundsDecision(t *testing.T) {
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
		resent := wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		stored, ok := h.store.delivery(h.token)
		if !ok || stored.ID == doubt {
			t.Fatalf("past the bound the store holds %+v (held %t), want the task taken back under a new id", stored, ok)
		}
		wantSentAs(h, resent[0], stored.ID)
		h.wantPrompts(before)

		pause.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})

		if sent := h.wantPrompts(before + 1)[before]; sent.DeliveryID != stored.ID {
			t.Fatalf("after the resume the task went out as %+v, want under %s, the take-back's id", sent, stored.ID)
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

		// The record moves before the bound: the send renders the task's news again.
		answer.task = "Review the change. Issue: LEGION-209. Phase: reviewing.\n\nThe approved design of LEGION-208 changed for LEGION-209."
		answer.news = []byte(`{"task":"Review the change. Issue: LEGION-209. Phase: reviewing.",` +
			`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5}]}`)
		h.advance(pastARestartsBound)

		resent := wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		sentAs := attrOf(resent[0], "sentAs")
		stored, ok := h.store.delivery(h.token)
		if !ok || stored.ID == doubt || stored.ID == sentAs {
			t.Fatalf("past the bound the store holds %+v (held %t), want the task under the id its news was rendered at, apart from the take-back's %q and from %s",
				stored, ok, sentAs, doubt)
		}
		writes := h.store.deliveryLog()
		took, rendered := slices.Index(writes, "put "+sentAs), slices.Index(writes, "put "+stored.ID)
		if sentAs == "" || sentAs == doubt || took < 0 || rendered < took {
			t.Fatalf("the resend line names sentAs %q; want the id the take-back wrote before the send's rendering, %s (delivery writes %v)",
				sentAs, stored.ID, writes)
		}
		if sent := h.prompts()[before:]; len(sent) != 1 || sent[0].DeliveryID != stored.ID {
			t.Fatalf("past the bound the task was sent %+v, want one prompt under the rewritten id %s", sent, stored.ID)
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
		a := wantResentInDoubt(h, doubt, before, doubtByRestart)
		h.must(StreamLateRefusal{Claim: h.token, DeliveryID: a, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		h.wantState(StateWorking)
		b := h.pending().ID
		if b == a || b == doubt {
			t.Fatalf("after the busy answer the task is held under %s, want an id apart from the resend's %s", b, a)
		}
		h.wantPrompts(before + 1)

		h.mustQuiet(StreamTurnEnd{Claim: h.token})

		if sent := h.wantPrompts(before + 2)[before+1]; sent.DeliveryID != b {
			t.Fatalf("after the busy turn the task went out as %+v, want under %s", sent, b)
		}
		resent := wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		wantSentAs(h, resent[0], a)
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
		h.advance(pastARestartsBound) // the first bound: its take-back's write is refused
		h.advance(testProbe)          // the bound after that refusal's read: the window's end
		s.refuseWhere(nil)

		if !refused.Load() {
			t.Fatal("the bound's take-back made no write of the delivery for the store to refuse")
		}
		wantReread(h)
		if deliveryRetired(h, doubt) {
			t.Fatalf("the store retired the delivery in doubt %s (delivery writes %v), want it never deleted", doubt, h.store.deliveryLog())
		}
		stored, ok := h.store.delivery(h.token)
		if sent := h.prompts()[before:]; !ok || len(sent) != 1 || sent[0].DeliveryID != stored.ID || stored.ID == doubt {
			t.Fatalf("past the second bound the task was sent %+v and the store holds %+v (held %t), want one prompt under the stored id, not %s",
				sent, stored, ok, doubt)
		}
		resent := wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart, doubtByRefusedWrite)
		// The first take-back's write was refused, so the task kept the id in doubt.
		wantSentAs(h, resent[0], doubt)
		wantSentAs(h, resent[1], stored.ID)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart, doubtByRefusedWrite)
	})

	t.Run("dropped for its phase before any send", func(t *testing.T) {
		h := newHarness(t)
		var left atomic.Bool
		h.deps.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) { return !left.Load(), nil }
		h.reach(StateReady)
		doubt := restartedInDoubt(h, RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
		before := len(h.prompts())

		left.Store(true) // the issue leaves the task's phase
		h.advance(pastARestartsBound)

		resent := wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)
		sentAs := attrOf(resent[0], "sentAs")
		if sentAs == "" || sentAs == doubt || !deliveryRetired(h, sentAs) {
			t.Fatalf("the resend line names sentAs %q; want the take-back's id, which the drop then retired (delivery writes %v)", sentAs, h.store.deliveryLog())
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the claim holds %+v, want the task dropped for its phase", p)
		}
		h.wantPrompts(before)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	})
}

// refuseTheTakeBack makes decide, a decision that takes doubt's confirmation back while the task's
// turn runs, with the store refusing that take-back's write: the next write of the pending
// delivery, alone or with the claim (refuseDeliveryWrites), and no other. decide answers the
// decision's error, or nil where a timer made the decision and its error reaches no caller. It
// then holds the fixture to what the refusal leaves (wantTakeBackRefused).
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

// wantTakeBackRefused is the fixture a refused take-back leaves: the read after the refusal landed
// once, so the machine was built again over the stored row (settleRefusal, reread); that row still
// holds doubt confirmed; and the claim still works on the process it recorded at generation. Each
// path takes the task back before it stops or lets go of the process, and a take-back the store
// refuses returns with nothing stopped (interrupted, replaceNow), so the turn runs on.
func wantTakeBackRefused(h *harness, doubt string, generation uint64) {
	h.t.Helper()
	wantReread(h)
	wantStoredConfirmed(h, doubt)
	if c := h.claim(); c.State != StateWorking || c.Generation != generation || c.Locator == nil {
		h.t.Fatalf("fixture: after the refused take-back the claim is %s at generation %d recording the process %v, want it still working at generation %d on its process: the turn runs on",
			c.State, c.Generation, c.Locator, generation)
	}
}

// wantNeverRetiredUnsent is the end of a take-back that kept the confirmation for a prompt still
// outstanding (takeBackPending's kept branch) and whose write the store refused, read once the
// clock has passed the bound. The machine built again over the row waits on no prompt of the task,
// and the task is never retired unsent: the store never retired the delivery in doubt, the claim
// and the store still hold the task, and it went out at most once after the first before prompts,
// under the id the store holds and not the id in doubt, with the resend line once where it went
// out and never more than once. The waits line was logged once, at the read after the refusal.
func wantNeverRetiredUnsent(h *harness, doubt string, before int) {
	h.t.Helper()
	if deliveryRetired(h, doubt) {
		h.t.Fatalf("the store retired the delivery in doubt %s (delivery writes %v), want it never retired unsent: no result of the task came (R1)",
			doubt, h.store.deliveryLog())
	}
	stored, ok := h.store.delivery(h.token)
	if p := h.claim().Pending; !ok || p == nil || p.ID != stored.ID {
		h.t.Fatalf("past the bound the claim holds %+v and the store %+v (held %t), want both still holding the task (R1)", p, stored, ok)
	}
	sent := h.prompts()[before:]
	if len(sent) > 1 || (len(sent) == 1 && (sent[0].DeliveryID != stored.ID || stored.ID == doubt)) {
		h.t.Fatalf("past the bound the task was sent %+v, want it sent at most once, under the id the store holds, not the id in doubt %s (R1)", sent, doubt)
	}
	if len(sent) == 1 {
		wantSentAs(h, wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRefusedWrite)[0], stored.ID)
	} else if lines := h.records.of(ResentInDoubtLine); len(lines) > 1 {
		h.t.Fatalf("%q was logged %d times (%+v), want at most once (R2)", ResentInDoubtLine, len(lines), lines)
	}
	wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRefusedWrite)
}

// Every path that takes a confirmation back with a claim write leaves the task to go out again
// when the store refuses that write while the task's turn still runs. The read after the refusal
// builds the machine over the stored row, which still holds the confirmation and no result of the
// task (Delivery.Ran), and the process and its turn run on; so the task is not retired at that
// turn's end, and with no result within the bound it goes out once under a new id, with R2's
// resend line once and its waits line once, each naming the event "refused claim write". The
// plan's trace row: R1, "every path that takes a confirmation back" (c-rebuild-in-doubt (d),
// c-line), one row for each member of inventory I1.
//
// The callers of takeBackConfirmation, takeBackPending and interrupted (with takeBackInterrupted)
// at this head, and the row each has or the reason it has none:
//
//   - refused (table.go), a send's busy answer with no prompt of the task outstanding: row
//     "refused".
//   - takeBackPending through promptFailed: from lateRefused, a busy refusal of the pending
//     prompt after its acknowledgement: row "lateRefused"; from promptResulted, a result of the
//     pending prompt that ran no turn: row "promptResulted"; from noTurn: no row, since a
//     confirmation disarms the wait whose end noTurn is (confirmCarrying), so noTurn never meets
//     a confirmed task.
//   - takeBackPending from refusedElsewhere's takesBackConfirmed, a replayed refusal, from a
//     connection newer than the task's send, of the prompt a foreign turn confirmed: row
//     "takesBackConfirmed".
//   - takeBackPending from providerErrored, a result of the pending prompt naming a provider
//     error, here before its turn's end: row "providerErrored".
//   - takeBackPending from waitedOutAnswer, the no-turn answer of a prompt whose wait for its turn
//     ran out, which takes back the confirmation a late start took for it (from promptResulted
//     here, and from refusedElsewhere): row "waitedOutAnswer".
//   - takeBackPending's kept branch, where a prompt of the task is still outstanding once the
//     answered one is dropped: it keeps the confirmation and moves the id and the telling, here
//     at a busy refusal of the resend while the first prompt's late turn runs. Row
//     "takeBackPending kept" holds that the task is never retired unsent and goes out at most once
//     after the bound (wantNeverRetiredUnsent).
//   - takeBackPending from sendPending, the take-back of an id a prompt's result answered: no
//     row, since sendPending sends no confirmed task, so the task it takes back is unconfirmed.
//   - takeBackPending from refusedUnprompted: no row, since that row answers a refusal only while
//     the claim cannot be prompted, relaunching after its process died or stopped, so no turn
//     runs.
//   - takeBackConfirmation from letGo, for a confirmation that rests on its own send
//     (sendUnproven): no row, since that is a let-go's own write, made once the process is stopped
//     or released, and the next observation recovers the claim (docs/kubernetes.md, on a claim
//     write the store refused); TestALetGoTakesARestoredDoubtBack holds the let-go of a restored
//     doubt.
//   - interrupted from suspendAtTimeout (suspend.go), the held suspension's deadline in the turn:
//     row "suspendAtTimeout".
//   - interrupted from replaceNow (repoint.go), the first step of replaceProcess: for a stale
//     address (repoint), row "replaceNow: a stale address"; for a stale plugin (relaunchMarked,
//     from relaunchStale), from refreshPlugin, row "replaceNow: the controller's stale plugin",
//     the controller's since refreshPlugin holds a worker's relaunch for its turn's end
//     (holdStaleRelaunch), and from staleRegistration, row "replaceNow: a stale re-registration",
//     the recorded session registering again in the turn on an older contract (reregister), whose
//     task the next stale-plugin pass brings to the relaunched process once the turn is over,
//     since the daemon sends a stale claim nothing (staleRefusesClaim), while register's call
//     answers a process still coming up, in no turn; for the stall backstop
//     (backstopStalledTurn), row "replaceNow: the stall backstop"; for a controller turn open past
//     its bound (endTurnPastBound, sessionrun.go), row "replaceNow: a controller turn past its
//     bound".
//   - interrupted from replaceNow for the reviewer's head (relaunchAtReviewHead, reviewhead.go):
//     no row, since the table ignores ReviewHeadMoved in StateWorking, so it replaces only a ready
//     or idle process, in no turn.
//   - interrupted from replaceNow for a displacement (displaced), and from endedFromOutside, which
//     calls it first and then replaceProcess: no row, since each answers a process the runtime
//     reports ended, so no turn of it runs on after a refused take-back. A displaced observation is
//     Gone or NotRecordedProcess: the sandbox runtime marks displaced only an observation that
//     ends the process (its displaced and ends, internal/runtime/sandbox), and the tmux runtime
//     only its take-over of a process another runtime recorded, whose pods are gone before the
//     tmux daemon boots (foreign, internal/runtime/tmux); endedFromOutside answers a pod ended from
//     outside it (runtime.PodEndNotOurs). So no displacement in repoint.go leaves its process
//     running.
//   - interrupted from runWake (wake.go), the let-go of the process a paced launch replaces, at
//     that launch's turn: row "runWake".
//   - interrupted from died (machine.go): no row, since the process is gone; the relaunch carries
//     the task (TestALetGoTakesARestoredDoubtBack's death).
//   - takeBackInterrupted from suspendOverADeadProcess (suspend.go): no row, since it suspends
//     over a process a report found gone.
//
// Each row refuses the path's own write (refuseTheTakeBack, or refuseTheBusyTakeBack for the
// send's refusal) and holds the fixture first: the refusal met, the read again logged once, the
// stored row still holding the delivery confirmed, and the claim still working in that turn.
func TestEveryTakeBackWhoseWriteIsRefusedLeavesTheTaskToGoOutAgain(t *testing.T) {
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	for _, row := range []struct {
		name string
		// kept is a take-back that keeps the confirmation for a prompt still outstanding, whose
		// end wantNeverRetiredUnsent reads.
		kept bool
		// drive brings a claim to its task's turn and makes the row's take-back with its write
		// refused, answering the harness and the delivery in doubt.
		drive func(t *testing.T) (*harness, string)
		// after brings the task to a process the daemon sends it to once the bound has passed,
		// for a row whose process the daemon sends nothing; nil for every other row.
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
			// The shim dials again, and the newer connection's backlog replays a refusal of the
			// prompt the older one carried: the turn that confirmed the task was not its own.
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
			// The result comes first and the turn's end after it, which promptResulted takes in
			// either order.
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(StreamPromptResult{Claim: h.token, DeliveryID: doubt, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
			})
			return h, doubt
		}},
		{name: "waitedOutAnswer", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			h.reach(StateReady)
			h.must(deliver)
			first := h.wantPrompts(1)[0].DeliveryID
			h.advance(testRPC) // the wait for its turn runs out: the task goes back under a new id, the prompt still outstanding (noTurn)
			h.must(StreamTurnStart{Claim: h.token})
			h.wantState(StateWorking)
			doubt := h.pending().ID
			if doubt == first {
				t.Fatalf("fixture: the late turn confirmed the task under %s, want the id the wait's take-back gave it", doubt)
			}
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(StreamPromptResult{Claim: h.token, DeliveryID: first, Outcome: runtime.OutcomeNoTurnRun})
			})
			return h, doubt
		}},
		{name: "takeBackPending kept", kept: true, drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			h.reach(StateReady)
			h.must(deliver)
			h.wantPrompts(1)
			h.advance(testRPC)       // the first prompt's wait runs out: the task goes back under a new id (noTurn)
			h.observe(runtime.Alive) // and the sweep sends it again: both prompts are outstanding
			doubt := h.wantPrompts(2)[1].DeliveryID
			h.must(StreamTurnStart{Claim: h.token}) // the first prompt's turn, late, confirms the task
			h.wantState(StateWorking)
			// The resend is answered busy: the agent is in the first prompt's turn, which keeps the
			// confirmation and moves the id (takeBackPending's kept branch).
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(StreamLateRefusal{Claim: h.token, DeliveryID: doubt, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			})
			return h, doubt
		}},
		{name: "suspendAtTimeout", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim())
			doubt := h.workingOnATask(deliver.Task)
			holdsTheSuspension(h)
			refuseTheTakeBack(h, s, doubt, func() error {
				h.advance(testStop) // the hold's deadline, with the turn still running (TimerSuspend)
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
			doubt := h.workingOnATask(controllerStart)
			h.m.deps.PluginContract = 25 // the daemon speaks a later contract than the process does
			refuseTheTakeBack(h, s, doubt, func() error { return h.handle(StalePlugin{Claim: h.token}) })
			return h, doubt
		}},
		{name: "replaceNow: a stale re-registration", drive: func(t *testing.T) (*harness, string) {
			h, s := refusingHarness(t, queuedClaim(), func(h *harness) { h.deps.PluginRelaunchable = true })
			doubt := h.workingOnATask(deliver.Task)
			// The recorded session registers again in the turn on an older contract than the
			// daemon's, whose relaunch replaces the process at once (reregister, staleRegistration).
			refuseTheTakeBack(h, s, doubt, func() error {
				return h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
					CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract - 1})
			})
			return h, doubt
		}, after: func(h *harness) {
			// The stale-plugin pass relaunches the idle claim onto the daemon's plugin, and the
			// relaunched process comes up ready on the daemon's contract (refreshPlugin, relaunched).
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
			doubt := h.workingOnATask(controllerStart)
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
			// The process is found at a stale address, and its replacement waits its turn in the
			// wake pacing over the process still running, which begins the task's turn in the wait.
			h.observe(runtime.StaleAddress)
			waiting := h.wantWaitingWake(WakeLaunch)
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: doubt})
			h.wantState(StateWorking)
			refuseTheTakeBack(h, s, doubt, func() error {
				h.advance(waiting.At.Sub(h.clock.Now())) // the launch's turn lets the process go (wakeNow)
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

			if row.kept {
				wantNeverRetiredUnsent(h, doubt, before)
				return
			}
			wantResentInDoubt(h, doubt, before, doubtByRefusedWrite)
		})
	}
}

// wantTaskSentToTheNextProcess is the task a let-go kept sent to the claim's next process: one
// prompt after the first before prompts, carrying the task, under the id the store holds, and the
// delivery in doubt never retired as served.
func wantTaskSentToTheNextProcess(h *harness, doubt, task string, before int) {
	h.t.Helper()
	if deliveryRetired(h, doubt) {
		h.t.Fatalf("the store retired the delivery in doubt %s (delivery writes %v), want it never retired as served (D7)", doubt, h.store.deliveryLog())
	}
	stored, ok := h.store.delivery(h.token)
	if sent := h.prompts()[before:]; !ok || len(sent) != 1 || sent[0].DeliveryID != stored.ID || !strings.HasSuffix(sent[0].Message, task) {
		h.t.Fatalf("the next process was sent %+v and the store holds %+v (held %t), want one prompt of the task %q under the stored id (D7)",
			sent, stored, ok, task)
	}
}

// suspendedThenResumedInDoubt is the operator's suspension of a task in doubt after a daemon
// restart while its turn runs (workingInDoubt): the suspension, held for the turn, lands at the
// turn's end; the suspended claim and the store still hold the task, unconfirmed, since the let-go
// takes the confirmation back (D7); and after the operator's resume one prompt of the task goes to
// the resumed process. The waits line was logged once, at the restart's build, and no resend line:
// the task goes out again through the let-go's take-back, not the bound's.
func suspendedThenResumedInDoubt(t *testing.T, deliver RequestDeliver) {
	t.Helper()
	h := newHarness(t)
	doubt := workingInDoubt(h, deliver)
	holdsTheSuspension(h)
	h.mustQuiet(StreamTurnEnd{Claim: h.token}) // the held suspension lands at the turn's end
	h.wantState(StateSuspended)

	stored, ok := h.store.delivery(h.token)
	if p := h.claim().Pending; !ok || p == nil || p.ID != stored.ID || deliveryRetired(h, doubt) {
		t.Fatalf("after the suspension the claim holds %+v and the store %+v (held %t, delivery writes %v), want the task kept for the resume: the let-go takes a confirmation in doubt back rather than leave it to be retired as served (D7)",
			p, stored, ok, h.store.deliveryLog())
	}
	if !stored.ConfirmedAt.IsZero() {
		t.Fatalf("after the suspension the store holds %+v, want the task unconfirmed: the let-go took the confirmation back (D7)", stored)
	}
	before := len(h.prompts())
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	h.relaunched()

	wantTaskSentToTheNextProcess(h, doubt, deliver.Task, before)
	wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRestart)
	wantNoLine(h, ResentInDoubtLine)
}

// A let-go takes back a confirmation in doubt after a rebuild before it forgets the send, as it
// takes back a confirmation that rests on a send whose answer has not come (letGo, sendUnproven):
// left standing, that confirmation would be retired as served by the settle after the let-go, and
// a suspension that keeps the task would resume with nothing to send. The plan's trace row: D7,
// and the state table's rows "operator suspension, then resume" and "death of the process". Each
// row is a task in doubt after a daemon restart while its turn runs.
//
//   - operator suspension, then resume: the operator's suspension, held for the turn, lands at the
//     turn's end; the suspended claim still holds the task, unconfirmed, and after the operator's
//     resume one prompt of the task goes to the resumed process.
//   - death: the process dies in the turn, and the death takes the task back first (died,
//     interrupted), so D7 changes nothing there: the relaunch's delivery carries the task.
//
// Each row asserts the waits line once, at the restart's build, and no resend line: the task goes
// out again through the let-go's take-back, not the bound's.
func TestALetGoTakesARestoredDoubtBack(t *testing.T) {
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	t.Run("operator suspension, then resume", func(t *testing.T) { suspendedThenResumedInDoubt(t, deliver) })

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

// The outcome of a send that a rebuild forgot is moot for a delivery whose stored row holds its
// result (Delivery.Ran), as the outcome of a send that a result made moot is (fenceOutcome,
// sending.resulted): it adds no wait for a result that came already, and it takes back no
// confirmation that result backs. The plan's trace row: D8 (the readers of Delivery.Ran).
//
// Each row sends a task carrying news of the approved design through the gate (gateConn); a turn
// starts while the send waits there and confirms the task (confirmWhileTheSendWaits); the task's
// clean result comes while the claim still works, so the stored row holds Ran, which a task with
// news is written before D1 and after it; and then a claim write of another decision is refused
// (refuseAReady), so the machine is built again over that row with the send forgotten, as
// adoptingInDoubt forgets its gated adoption. Then the forgotten send lands.
//
//   - late acknowledgement: the send's acknowledgement adds no wait: the turn's end retires the
//     task, and one prompt went out in all.
//   - late busy refusal: the send's busy answer takes nothing back: the confirmation stands, the
//     turn's end retires the task, and no second prompt goes out.
//
// Neither row logs either of R2's lines: the stored result backs the confirmation.
func TestAForgottenSendsLateOutcomeIsMootForADeliveryThatRan(t *testing.T) {
	withNews := RequestDeliver{Claim: testToken, Task: queuedTask, News: []byte(queuedNews)}
	// ranWithItsSendForgotten is the fixture each row starts from. It answers the harness, the
	// gate the forgotten send still waits at, and the task's delivery id.
	ranWithItsSendForgotten := func(t *testing.T) (*harness, *gatedConn, string) {
		t.Helper()
		h, s := refusingHarness(t, queuedClaim())
		h.reach(StateReady)
		gated := gateConn(h)
		id := confirmWhileTheSendWaits(h, gated, withNews)
		// The send still waits at the gate, so no decision here waits for it.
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
			gated.release <- struct{}{} // the forgotten send's prompt goes through, and so does any later one
		}
		h.settle(h.m)

		wantWindowAnswer(t, "the turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the turn's end the claim holds %+v, want %s retired: its stored result backs the confirmation, and the forgotten send's acknowledgement waits on no result (D8)",
				p, id)
		}
		h.advance(pastTheWindowsBound)

		wantRetiredOnce(h, id, 1)
		wantNoLine(h, AwaitsResultLine)
	})

	t.Run("late busy refusal", func(t *testing.T) {
		h, gated, id := ranWithItsSendForgotten(t)
		gated.FailPrompt(busyRefusal())
		gated.release <- struct{}{} // the forgotten send is answered busy
		h.settle(h.m)
		gated.FailPrompt(nil)
		for range 4 {
			gated.release <- struct{}{} // any later prompt goes through
		}
		if p := h.claim().Pending; p == nil || p.ID != id || p.ConfirmedAt.IsZero() {
			t.Fatalf("after the forgotten send's busy answer the claim holds %+v, want %s still confirmed: its stored result backs the confirmation (D8)", p, id)
		}

		wantWindowAnswer(t, "the turn's end", h.handleQuiet(StreamTurnEnd{Claim: h.token}))
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the turn's end the claim holds %+v, want %s retired: its stored result backs the confirmation (D8)", p, id)
		}
		h.advance(pastTheWindowsBound)

		wantRetiredOnce(h, id, 1)
		wantNoLine(h, AwaitsResultLine)
	})
}

// workingInDoubt brings h to a task in doubt after a daemon restart while its turn runs: deliver's
// task is sent and acknowledged, a turn starts and confirms it, so the claim works, the daemon
// restarts with no shim connected, and the shim's hello finds the agent still streaming, so the
// claim works on in that turn (restartInTheTurn). It answers the delivery in doubt.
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

// idleInDoubt brings h to a task in doubt stored idle, with the daemon restarted and no shim yet
// connected: deliver's task is sent and acknowledged, a turn starts and confirms it and ends
// before its prompt's result (resultPending keeps the confirmed delivery), and the daemon
// restarts. It answers the delivery in doubt.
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

// toldInDoubt is workingInDoubt for a claim whose confirmation of the task told the record of an
// earlier let-go (EndedWork): the first process of deliver's task dies in its turn with a subagent
// reported, the relaunch sends the task behind that record's sentence, a turn starts and confirms
// that prompt, which marks the record told by it (confirmCarrying), and the daemon restarts with the
// agent still in the turn. It answers the delivery in doubt and the record as it stood untold, before
// that confirmation told it.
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

// Every row of the plan's state table, "a confirmation in doubt and each event", is a subtest here,
// named by its state and event: W is the claim working and the turn running, I0 the claim idle after
// a restart and before the shim's hello, I the claim idle or ready with the turn over and a shim
// connected, and any a stored delivery that holds Ran. Each asserts the plan's outcome from outside
// the machine: the prompts the connection took, the stored row, the claim's state, R2's two lines
// where the row implies them, and, at the newer task's arrival and at RetireStoppedTask, R3's record
// (EndedWork) gone back to untold with the next prompt carrying its sentence. A row that another
// test already holds (the trace names it) reuses that test's helper, so the table reads whole here.
func TestARestoredDoubtInEveryState(t *testing.T) {
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}

	// forgottenSendInDoubt confirms deliver's task while its gated send waits at the door, then
	// refuses a claim write of another decision, so the machine is built again over the stored
	// confirmation with that send forgotten, and the foreign turn ends: the task is in doubt, idle,
	// and the forgotten send still waits at the gate. No decision of the harness waits for it.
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
	// acknowledgedLate lets the forgotten send through the gate, and every later prompt too, so its
	// prompt is acknowledged inside the bound: the task's first prompt after the rebuild.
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

	t.Run("W/agent_end then the clean result", func(t *testing.T) { retiredAtItsLiveResult(t, deliver) })

	t.Run("W/agent_end, no result, the bound", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		doubt := restartedInDoubt(h, deliver)
		before := len(h.prompts())

		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})

	t.Run("W/the pending id's result that ran no turn (busy)", func(t *testing.T) {
		h := newHarness(t)
		doubt := workingInDoubt(h, deliver)
		before := len(h.prompts())

		h.must(StreamPromptResult{Claim: h.token, DeliveryID: doubt, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		taken, ok := h.store.delivery(h.token)
		if !ok || taken.ID == doubt || !taken.ConfirmedAt.IsZero() {
			t.Fatalf("after the busy result the store holds %+v (held %t), want the task taken back under a new id, unconfirmed", taken, ok)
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
		if !ok || taken.ID == doubt || !taken.ConfirmedAt.IsZero() {
			t.Fatalf("after the provider error the store holds %+v (held %t), want the task taken back under a new id, unconfirmed", taken, ok)
		}
		h.mustQuiet(StreamTurnEnd{Claim: h.token})

		// The ladder's first wait (promptRetryFirst) outlasts the doubt's bound: nothing goes out
		// at the bound, and the task goes out when the ladder's wait ends, as today.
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

	t.Run("W/a clean result naming an id the task held before a kept rotation", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(deliver)
		first := h.wantPrompts(1)[0].DeliveryID
		// The first prompt's wait runs out and the sweep sends the task again; the first prompt's
		// late turn confirms the task; the resend's busy refusal keeps that confirmation and moves
		// the id again (takeBackPending's kept branch).
		h.advance(testRPC)
		h.observe(runtime.Alive)
		resend := h.wantPrompts(2)[1].DeliveryID
		h.must(StreamTurnStart{Claim: h.token})
		h.wantState(StateWorking)
		h.must(StreamLateRefusal{Claim: h.token, DeliveryID: resend, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		doubt := h.pending().ID
		if doubt == first || doubt == resend {
			t.Fatalf("fixture: the kept rotation left the id %s, want one apart from %s and %s", doubt, first, resend)
		}
		wantStoredConfirmed(h, doubt)
		restartInTheTurn(h)
		before := len(h.prompts())

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantStillInDoubt(h, doubt, "the turn's end")
		h.mustQuiet(StreamPromptResult{Claim: h.token, DeliveryID: first, AgentInvoked: true})
		wantStillInDoubt(h, doubt, "a clean result naming the id before the rotation")
		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})

	t.Run("W/a second refused write", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim())
		doubt := h.workingOnATask(deliver.Task)
		wantStoredConfirmed(h, doubt)
		refuseAReady(h, s)
		wantStoredConfirmed(h, doubt)

		// The first read's write window must end before a claim write can reach the store and be
		// refused again.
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
		// The second process reports no work of its own: the subagent its relaunch's sentence names
		// is the first death's, which the doubtful confirmation had told and recordEnd takes back.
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

	t.Run("W/operator suspension, then resume", func(t *testing.T) { suspendedThenResumedInDoubt(t, deliver) })

	t.Run("I0/time passes past the bound", func(t *testing.T) {
		h := newHarness(t)
		doubt := idleInDoubt(h, deliver)
		before := len(h.prompts())

		// The bound is not armed before the hello: nothing is sent however long the shim is away.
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

		// While the agent streams the turn it was in, nothing is due: the claim waits for that
		// turn's end, whatever the clock does.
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

		h.connect() // the agent is in no turn: the hello's question ends the turn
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
		gated.release <- struct{}{} // the forgotten send is answered busy
		h.settle(h.m)
		gated.FailPrompt(nil)
		for range 4 {
			gated.release <- struct{}{} // any later prompt goes through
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

		// testRPC after the turn's end, with the write window still open: the bound is the
		// window's end, so nothing is taken back or sent yet.
		h.advance(pastARestartsBound)
		h.wantPrompts(before)
		wantStillInDoubt(h, doubt, "the bound's length inside the write window")
		wantNoLine(h, ResentInDoubtLine)

		// At the window's end the take-back's write lands and the task goes out under the new id.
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

		// The turn ends with the task's result still to come, so the hold waits for it
		// (stopWaitsForResult) rather than stopping the claim at the turn's end.
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.wantState(StateIdle)
		stops.wantStops(t)
		h.wantCalls("Suspend", 0)
		wantStillInDoubt(h, doubt, "the turn's end under the pause's hold")

		// At the bound the task is taken back and the resend line logged; nothing goes through the
		// pause's hold.
		h.advance(pastARestartsBound)
		stored, ok := h.store.delivery(h.token)
		if !ok || stored.ID == doubt || !stored.ConfirmedAt.IsZero() || deliveryRetired(h, doubt) {
			t.Fatalf("past the bound the store holds %+v (held %t, delivery writes %v), want %s taken back under a new id, unconfirmed",
				stored, ok, h.store.deliveryLog(), doubt)
		}
		wantSentAs(h, wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)[0], stored.ID)
		h.wantPrompts(before)
		h.wantState(StateIdle)

		// The pause's next stop stops the idle claim, owing the launch of the task it keeps.
		h.must(pauseStop(h.token, 7))
		h.wantState(StateSuspended)
		stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true})

		// After the resume the task goes out under the stored id, with no second resend line.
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
		if err := <-compacted; err != nil {
			t.Fatalf("compact: %v", err)
		}
		h.m.Wait()
		// The claim is idle again, and a bound that has passed is due at once.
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
		if !ok || stored.ID == doubt || !stored.ConfirmedAt.IsZero() || deliveryRetired(h, doubt) {
			t.Fatalf("past the bound the store holds %+v (held %t, delivery writes %v), want %s taken back under a new id, unconfirmed",
				stored, ok, h.store.deliveryLog(), doubt)
		}
		wantSentAs(h, wantDoubtLines(h, ResentInDoubtLine, doubt, doubtByRestart)[0], stored.ID)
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
		h.wantEndedTold(false, "", "after the newer task retired the doubtful confirmation (R3)")
		sent := h.wantPrompts(before + 1)[before]
		if want := relaunchSentence(ended.inFrontOf(Delivery{}), true) + "\n\n" + newer.Task; sent.DeliveryID != newer.ID || sent.Message != want {
			t.Fatalf("the newer task went out as %+v, want %s carrying the untold record's sentence: %q (R3)", sent, newer.ID, want)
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
		h.wantEndedTold(false, "", "after RetireStoppedTask retired the doubtful confirmation (R3)")
		sent := h.wantPrompts(before + 1)[before]
		if !relaunchTask(sent.DeliveryID) || sent.Message != RelaunchSentence(ended) {
			t.Fatalf("after RetireStoppedTask the claim was sent %+v, want the daemon's own delivery of the untold record, %q (R3)", sent, RelaunchSentence(ended))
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

	t.Run("any/the stored delivery holds Ran", func(t *testing.T) {
		tasks := []struct {
			name    string
			deliver RequestDeliver
		}{
			{"with news", RequestDeliver{Claim: testToken, Task: queuedTask, News: []byte(queuedNews)}},
			{"without news", deliver},
		}
		for _, task := range tasks {
			t.Run(task.name+"/restart", func(t *testing.T) { storedResultThroughARestart(t, task.deliver) })
			t.Run(task.name+"/refused write", func(t *testing.T) { storedResultThroughARefusedWrite(t, task.deliver) })
		}
	})
}

// toldWhileTheSendWaits brings h to a confirmation in doubt that told the record of an earlier
// let-go (EndedWork), with the claim still working in the turn that made it and the task's prompt
// still waiting on its result: deliver's task is sent, a turn starts and confirms it, and its
// process dies in that turn with a subagent reported; the relaunched process's ready sends the task
// through the gate (gateConn) behind the record's sentence, and a turn starts while that prompt waits
// at the door, which is taken for the task's (turnAnswers) and confirms it, marking the record told
// by it (confirmCarrying), as confirmWhileTheSendWaits confirms; then the send's acknowledgement
// lands, so no send is in flight and the prompt waits on its result (awaitsResult). The gate lets
// every later prompt through. It answers the delivery in doubt and the record as it stood untold,
// before that confirmation told it.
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
	gated.release <- struct{}{} // the send's acknowledgement lands: the prompt waits on its result
	h.m.Wait()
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

// wantTheRecordToldAgain is the next prompt of a claim whose retirement of its task in doubt took
// back what that task's confirmation told, read from the end of the turn the retirement ran in: the
// first prompt after the first before carries the sentence of ended, the record as it stood untold.
// It is the daemon's own delivery of that record, which the retirement queues for a claim it leaves
// holding nothing (relaunchAfterDrop), or, where none went out at the turn's end, the task of
// returned, delivered then, behind the sentence (Delivery.message).
func wantTheRecordToldAgain(h *harness, ended EndedWork, before int, returned RequestDeliver) {
	h.t.Helper()
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if len(h.prompts()) == before {
		h.must(returned)
	}
	sent := h.prompts()
	if len(sent) <= before {
		h.t.Fatalf("after the retirement and the turn's end the claim was sent nothing, want the record's sentence (R3)")
	}
	next, behind := sent[before], relaunchSentence(ended.inFrontOf(Delivery{}), true)+"\n\n"+returned.Task
	if !(relaunchTask(next.DeliveryID) && next.Message == RelaunchSentence(ended)) && !(next.DeliveryID == returned.ID && next.Message == behind) {
		h.t.Fatalf("after the retirement the claim was sent %+v first, want the daemon's own delivery of the untold record, %q, or %s behind it, %q (R3)",
			next, RelaunchSentence(ended), returned.ID, behind)
	}
}

// A retirement of a pending task whose confirmation is in doubt takes back what that confirmation
// told: each record of what became of the agent's earlier work that it marked told
// (confirmCarrying) — the record of the last let-go (EndedWork) and the abandoned session
// (Abandoned) — goes back to untold, as at a let-go (untellInFlight, moveTelling), so the next
// prompt of the claim carries its sentence again. A confirmation a successful result of its prompt
// backs keeps the record told, and so does a record another delivery's confirmation told. The two
// retirements are queue's of a task a turn has taken, when a newer task arrives, and
// RetireStoppedTask's of a stopped phase's task (D6). The plan's trace rows: R3, "queue's
// retirement in doubt untells" (c-retire-untells (a)), "RetireStoppedTask's retirement in doubt
// untells" ((b)), "a result before the retirement keeps the record told" ((c)), "a retirement after
// a rebuild reads the restored doubt", "a refused retirement leaves both as they were" and
// "settle's suspended branch".
//
// Every row but the restart's makes the confirmation as toldWhileTheSendWaits does: a turn starts
// while the task's send waits for its answer and confirms the task, and then the send's
// acknowledgement lands, so the prompt waits on its result (awaitsResult) while the claim still
// works in that turn, where each retirement runs.
//
//   - queue: a newer task arrives and queue retires the taken task; the stored claim holds the
//     record untold and no delivery of the old id, and the newer task's prompt, at the turn's end,
//     opens with the record's sentence. EndedWork is that row for the record of the last let-go,
//     Abandoned for the abandoned session's, and "a record another delivery told" the control: an
//     earlier delivery's confirmation told the record, so the retirement leaves it told and the
//     newer prompt carries nothing.
//   - stopped phase: RetireStoppedTask retires the task (no send is in flight, so it answers no
//     ErrTaskSending); the stored claim holds the record untold, and the next prompt of the claim
//     carries its sentence, the daemon's own delivery of the record or the return's task.
//   - queue after the result, stopped phase after the result: the control of the two rows above.
//     The task's clean result comes while the claim still works, so the named retirement retires
//     it, not settle; the record stays told, and no prompt carries its sentence again.
//   - queue after a restart: R3 with R1. The confirmation told the record and the daemon restarts
//     in its turn (toldInDoubt), so the doubt is the one the build restores; a newer task arrives
//     while that turn runs: the record is untold, and the newer prompt carries the sentence.
//   - refused retirement: the store refuses RetireStoppedTask's write (RetireDelivery), so the
//     machine is built again over the row, which still holds the task and the record told by it;
//     the outbox row runs the retirement again once the window after the read has ended, and the
//     rebuilt machine untells and deletes in its one write, the retirement's.
//   - daemon suspension at the end of a doubtful turn: the daemon's suspension, held for the turn,
//     lands at its end, and settle's suspended branch retires the phase's task; the let-go untells
//     first (recordEnd), and the first prompt of the claim's next task carries the sentence.
func TestARetirementOfADoubtfulConfirmationTellsTheEarlierEndAgain(t *testing.T) {
	const run, stoppedEntry = 5, 3
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}
	newer := RequestDeliver{Claim: testToken, Task: "review the change", ID: "outbox:newer"}
	stopped := RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:3",
		Phase: phase.Implementing, Generation: run, Entry: stoppedEntry}
	returned := RequestDeliver{Claim: testToken, Task: "carry the implementation on after the wait", ID: "outbox:9",
		Phase: phase.Implementing, Generation: run, Entry: stoppedEntry + 1}
	// queueTheNewer delivers the newer task to a claim working in the turn that confirmed doubt,
	// and holds the store to queue's retirement of doubt in its place.
	queueTheNewer := func(h *harness, doubt string) {
		h.t.Helper()
		h.must(newer)
		if stored, ok := h.store.delivery(h.token); !deliveryRetired(h, doubt) || !ok || stored.ID != newer.ID {
			h.t.Fatalf("after the newer task arrived the store holds %+v (held %t, delivery writes %v), want %s retired and the newer task %s in its place",
				stored, ok, h.store.deliveryLog(), doubt, newer.ID)
		}
	}
	// retireTheStopped is RetireStoppedTask's retirement of the stopped phase's task, the outbox
	// running its retire_task row.
	retireTheStopped := func(h *harness, doubt string) {
		h.t.Helper()
		retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, run, stoppedEntry)
		h.settle(h.m)
		if err != nil || !retired || !deliveryRetired(h, doubt) {
			h.t.Fatalf("RetireStoppedTask answered %t, %v (delivery writes %v); want the stopped phase's task %s retired",
				retired, err, h.store.deliveryLog(), doubt)
		}
	}
	// wantTheNewerSent ends the turn the retirement ran in and holds the newer task's prompt to
	// want, the text it goes out with.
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

			h.wantEndedTold(false, "", "after the newer task retired the task whose confirmation was in doubt (R3)")
			wantTheNewerSent(h, before, relaunchSentence(ended.inFrontOf(Delivery{}), true)+"\n\n"+newer.Task)
		})

		t.Run("Abandoned", func(t *testing.T) {
			h := newHarness(t)
			h.abandonSession()
			h.registerFresh()
			gated := gateConn(h)
			doubt := confirmWhileTheSendWaits(h, gated, deliver)
			h.wantAbandonedToldBy(doubt, "fixture: once the turn that started while the task's send waited confirmed it")
			gated.release <- struct{}{} // the send's acknowledgement lands: the prompt waits on its result
			h.m.Wait()
			for range 4 {
				gated.release <- struct{}{}
			}
			if outstanding := h.outstanding(); !slices.Equal(outstanding, []string{doubt}) {
				t.Fatalf("fixture: the prompts waiting on a result are %v, want %s's", outstanding, doubt)
			}
			h.wantState(StateWorking)
			before := len(h.prompts())

			queueTheNewer(h, doubt)

			h.wantAbandonedToldBy("", "after the newer task retired the task whose confirmation was in doubt (R3)")
			wantTheNewerSent(h, before, abandonedTask(h.claim(), true)+newer.Task)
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
			h.m.Wait()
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

		h.wantEndedTold(false, "", "after RetireStoppedTask retired the task whose confirmation was in doubt (R3)")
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

		h.wantEndedTold(false, "", "after the newer task retired the task whose stored confirmation was in doubt (R3)")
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

		// The outbox row runs the retirement again once the window after the read has ended.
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
			t.Fatalf("the retry's retirement wrote the record of the earlier let-go told=%v by %q with the delete, want it untold in that same write: the rebuilt machine reads the stored confirmation as in doubt (R3)",
				e.Told, e.ToldBy)
		}
		h.wantEndedTold(false, "", "after the retry of the refused retirement (R3)")
		wantTheRecordToldAgain(h, ended, before, returned)
		wantDoubtLines(h, AwaitsResultLine, doubt, doubtByRefusedWrite)
		wantNoLine(h, ResentInDoubtLine)
	})

	t.Run("daemon suspension at the end of a doubtful turn", func(t *testing.T) {
		h := newHarness(t)
		doubt, ended := toldWhileTheSendWaits(h, stopped)
		// The relaunched process reports in the turn that nothing runs, so the suspension's let-go,
		// which cuts off no turn, records no end of its own (recordEnd), and the record stands as
		// the untelling leaves it.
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

// A confirmation in doubt that a stop took back at RequestStop (D7 of dispatch://INFRA-7658) stays
// pending unconfirmed on the retired claim. Once the issue leaves the phase that task was queued
// for, a newer task arriving on the claim — a production check look or a newer phase's start —
// drops that left-phase task in queue and takes its place rather than refusing ErrDeliveryPending.
// While the phase still holds, while a send of the left-phase task is in flight or a prompt of it
// waits on its result, or while the retirement of a dropped task is still owed, queue refuses
// ErrDeliveryPending and writes no newer task.
func TestAStoppedClaimDropsALeftPhaseTaskInDoubtForANewerStart(t *testing.T) {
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
		h.deps.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) { return holds.Load(), nil }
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
			t.Fatalf("after RequestStop the claim holds %+v and store %+v (held %t), want %s kept unconfirmed (D7)", p, stored, ok, doubt)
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
		if lines := h.logs.lines("the issue has left the phase the pending task was queued for; the newer task takes its place"); len(lines) != 1 {
			t.Errorf("drop log lines = %q, want one", lines)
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
		h.deps.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) { return holds.Load(), nil }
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
		h.m.Wait()
		h.conns.Register(h.token, h.conn)

		// Acknowledged, the prompt waits on its result: its turn is the session's next, and a newer
		// task sent now would be taken for that turn's.
		if got := h.outstanding(); !slices.Equal(got, []string{first.ID}) {
			t.Fatalf("control: after the acknowledgement the machine waits on %v, want %s", got, first.ID)
		}
		if err := h.handle(lookTask); !errors.Is(err, ErrDeliveryPending) {
			t.Fatalf("delivering while the left-phase task's prompt waits on its result = %v, want ErrDeliveryPending", err)
		}
		if p := h.pending(); p.ID != first.ID || deliveryRetired(h, first.ID) {
			t.Fatalf("pending while its prompt waits on its result = %+v (delivery writes %v), want %s kept", p, h.store.deliveryLog(), first.ID)
		}

		// Oh My Pi ran no turn for the prompt, so nothing of the task is left in the agent's hands.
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

		// The store is away: the left-phase task's retirement fails, and the rule owes it.
		owed := brokenConnection()
		h.store.fail("RetireDelivery", owed)
		if err := h.handle(lookTask); !errors.Is(err, owed) {
			t.Fatalf("delivering over the left-phase task while its retirement fails = %v, want the store's failure", err)
		}
		h.m.mu.Lock()
		retire := ""
		if h.m.owedWrite != nil {
			retire = h.m.owedWrite.retire
		}
		h.m.mu.Unlock()
		if p := h.claim().Pending; retire != doubt || p != nil {
			t.Fatalf("control: the failed retirement left %q owed and the claim holding %+v, want %s owed and nothing pending", retire, p, doubt)
		}

		// The repair at the head of the retry fails again, so the row still holds the task whose
		// retirement is owed, and a newer task written now would replace it there.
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
