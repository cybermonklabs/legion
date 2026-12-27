package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var askedDelivery = RequestDeliver{Claim: testToken, ID: "outbox:7", Task: "Implement the change.", Phase: phase.Implementing, Generation: 3, Entry: 2}

func promptNoTurnTook(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(askedDelivery)
	sent := h.wantPrompts(1)[0]
	h.advance(testRPC)
	if p := h.pending(); p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the wait for the turn ran out = %+v, want %s waiting, unconfirmed", p, askedDelivery.ID)
	}
	return h, sent.Message
}

func TestAnAskedTaskIsTheSessionsNextTurnAndIsSentNoMore(t *testing.T) {
	for _, order := range []string{"word before the turn", "word in the turn"} {
		t.Run(order, func(t *testing.T) {
			h, text := promptNoTurnTook(t)
			asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil)
			if err != nil || asked != (AskedTask{Task: text, DeliveryID: askedDelivery.ID}) {
				t.Fatalf("AskTask = %+v, %v; want the text the prompt carried, %q, under %s", asked, err, text, askedDelivery.ID)
			}

			h.observe(runtime.Alive)
			h.m.Wait()
			h.wantPrompts(1)

			if order == "word before the turn" {
				if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
					t.Fatalf("AskCarried: %v", err)
				}
				h.must(StreamTurnStart{Claim: h.token})
			} else {
				h.must(StreamTurnStart{Claim: h.token})
				if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
					t.Fatalf("AskCarried: %v", err)
				}
			}
			askedTurnRetiresTheTask(t, h)
		})
	}
}

func askedTurnRetiresTheTask(t *testing.T, h *harness) {
	t.Helper()
	if p := h.pending(); p.ID != askedDelivery.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("the turn the plugin started left %+v, want %s confirmed by it", p, askedDelivery.ID)
	}
	if run, entry := h.claim().ServingAt(askedDelivery.Generation, askedDelivery.Phase, claim.RoleImplementer); run != askedDelivery.Generation || entry != askedDelivery.Entry {
		t.Fatalf("in that turn the claim serves run %d entry %d, want the task's run %d entry %d", run, entry, askedDelivery.Generation, askedDelivery.Entry)
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatalf("end the turn: %v", err)
	}
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds %+v once that turn ended, want the task retired at its end", p)
	}
	if run, entry := h.claim().ServingAt(askedDelivery.Generation, askedDelivery.Phase, claim.RoleImplementer); run != askedDelivery.Generation || entry != askedDelivery.Entry {
		t.Fatalf("after that turn the claim serves run %d entry %d, want the task's run %d entry %d", run, entry, askedDelivery.Generation, askedDelivery.Entry)
	}
	h.observe(runtime.Alive)
	h.m.Wait()
	h.wantPrompts(1)
}

func TestARefusedAskedTurnEndsTheOwedRetirementOfTheTaskItTakesBack(t *testing.T) {
	h, _ := promptNoTurnTook(t)
	if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked.DeliveryID != askedDelivery.ID {
		t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
	}
	if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
		t.Fatalf("AskCarried: %v", err)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.store.fail("RetireDelivery", brokenConnection())
	_ = h.handle(StreamTurnEnd{Claim: h.token})
	h.m.mu.Lock()
	owed := h.m.owedWrite != nil && h.m.owedWrite.retire == askedDelivery.ID
	h.m.mu.Unlock()
	if !owed {
		t.Fatalf("control: the failed retirement of %s at the asked turn's end left no retirement owed", askedDelivery.ID)
	}
	refused := RequestTurnOutcome{Claim: h.token, Generation: h.claim().Generation, Sequence: 1, Refused: true,
		HTTPStatus: 429, Message: "rate limited", Unprompted: true, Carried: askedDelivery.ID}
	if err := h.handleQuiet(refused); err != nil {
		t.Fatalf("the refused report: %v", err)
	}
	h.m.mu.Lock()
	stillOwed := h.m.owedWrite != nil && h.m.owedWrite.retire != ""
	h.m.mu.Unlock()
	if stillOwed {
		t.Fatal("the take-back left the retirement of the task it restored owed; the repair would retire it")
	}
	h.store.fail("RetireDelivery", nil)
	h.observe(runtime.Alive)
	h.m.Wait()
	p := h.store.load(h.token).Pending
	if p == nil || p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the store holds %+v after the repair, want %s pending and unconfirmed", p, askedDelivery.ID)
	}
	if p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" || !h.armed(TimerPromptRetry) {
		t.Fatalf("after the repair the restored task holds retries %d and note %q, retry armed %t; want it on the ladder with its note",
			p.ProviderErrorRetries, p.ProviderErrorNote, h.armed(TimerPromptRetry))
	}
	if err := h.fireNow(TimerPromptRetry); err != nil {
		t.Fatalf("the ladder's timer: %v", err)
	}
	h.m.Wait()
	if prompts := h.prompts(); len(prompts) < 2 {
		t.Fatalf("the daemon sent %d prompts, want the restored task sent again at the ladder's timer", len(prompts))
	}
}

func TestARefusedAskedTurnTakesItsTaskBack(t *testing.T) {
	for _, tc := range []struct {
		name       string
		after      bool
		carried    string
		cleanFirst bool
	}{
		{"its own report in the turn", false, askedDelivery.ID, false},
		{"its own report after the turn's end", true, askedDelivery.ID, false},
		{"an unrelated late refusal in the turn", false, "", false},
		{"an unrelated late refusal after the turn's end", true, "", false},
		{"a refusal numbered before the asked turn's clean report", true, askedDelivery.ID, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, text := promptNoTurnTook(t)
			if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{Task: text, DeliveryID: askedDelivery.ID}) {
				t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
			}
			if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
				t.Fatalf("AskCarried: %v", err)
			}
			h.must(StreamTurnStart{Claim: h.token})
			if p := h.pending(); p.ID != askedDelivery.ID || p.ConfirmedAt.IsZero() {
				t.Fatalf("the asked turn left %+v, want %s confirmed by it", p, askedDelivery.ID)
			}
			refused := RequestTurnOutcome{Claim: h.token, Generation: h.claim().Generation, Sequence: 1, Refused: true,
				HTTPStatus: 429, Message: "rate limited", Unprompted: true, Carried: tc.carried}
			if !tc.after {
				if err := h.handleQuiet(refused); err != nil {
					t.Fatalf("the refused report: %v", err)
				}
			}
			if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
				t.Fatalf("end the asked turn: %v", err)
			}
			if tc.cleanFirst {
				clean := RequestTurnOutcome{Claim: h.token, Generation: h.claim().Generation, Sequence: 2, Unprompted: true, Carried: askedDelivery.ID}
				if err := h.handleQuiet(clean); err != nil {
					t.Fatalf("the clean report: %v", err)
				}
			}
			if tc.after {
				if err := h.handleQuiet(refused); err != nil {
					t.Fatalf("the refused report: %v", err)
				}
			}
			if tc.carried == "" || tc.cleanFirst {
				if p := h.claim().Pending; p != nil {
					t.Fatalf("after %s the claim holds %+v, want the task retired at the asked turn's end", tc.name, p)
				}
				h.observe(runtime.Alive)
				h.m.Wait()
				h.wantPrompts(1)
				return
			}
			p := h.claim().Pending
			if p == nil || p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
				t.Fatalf("after the refused asked turn the claim holds %+v, want %s pending and unconfirmed", p, askedDelivery.ID)
			}
			if p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" || !h.armed(TimerPromptRetry) {
				t.Fatalf("after the refused asked turn the task holds retries %d and note %q, retry armed %t; want it on the ladder with its note",
					p.ProviderErrorRetries, p.ProviderErrorNote, h.armed(TimerPromptRetry))
			}
			if err := h.fireNow(TimerPromptRetry); err != nil {
				t.Fatalf("the ladder's timer: %v", err)
			}
			h.m.Wait()
			if prompts := h.prompts(); len(prompts) < 2 {
				t.Fatalf("the daemon sent %d prompts, want the task sent again at the ladder's timer", len(prompts))
			}
		})
	}
}

func carriedTaskEnded(t *testing.T, backend runtime.Backend) *harness {
	t.Helper()
	h := startCarriedTask(t, backend, askedDelivery)
	askedTurnRetiresTheTask(t, h)
	return h
}

func startCarriedTask(t *testing.T, backend runtime.Backend, delivery RequestDeliver) *harness {
	t.Helper()
	c := fixture(StateReady)
	c.Pending = nil
	c.SessionRun.Backend = backend
	h := newHarnessOf(t, c)
	h.conns.Register(h.token, h.conn)
	h.must(delivery)
	h.wantPrompts(1)
	h.advance(testRPC)
	asked, err := h.m.AskTask(h.ctx, h.claim(), delivery.Generation, delivery.Phase, nil)
	if err != nil || asked.DeliveryID != delivery.ID || !strings.Contains(asked.Task, delivery.Task) {
		t.Fatalf("AskTask = %+v, %v; want task %q with delivery %s", asked, err, delivery.Task, delivery.ID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if err := h.m.AskCarried(h.ctx, h.claim(), asked.DeliveryID); err != nil {
		t.Fatalf("AskCarried: %v", err)
	}
	return h
}

// carriedAssignmentAnswered confirms phase assignment outbox:7 of plan task "repair" at entry 2 by
// a Codex session's asked and carried turn, and answers an update round in that turn, which
// invalidates what the turn does.
func carriedAssignmentAnswered(t *testing.T) (h *harness, delivery RequestDeliver, assigned, answered Claim) {
	t.Helper()
	delivery = askedDelivery
	delivery.PhaseAssignment, delivery.PhaseAssignmentEntry = true, delivery.Entry
	delivery.PlanTask = "repair"
	h = startCarriedTask(t, runtime.BackendCodex, delivery)
	assigned = h.store.load(h.token)
	if p := assigned.Pending; p == nil || p.ID != delivery.ID || p.ConfirmedAt.IsZero() ||
		!p.PhaseAssignment || p.PhaseAssignmentEntry != 2 || p.PhaseAssignmentRevision != assigned.WorkRevision ||
		assigned.WorkRevision == 0 {
		t.Fatalf("AskCarried stored claim revision %d and delivery %+v; want the confirmed phase assignment", assigned.WorkRevision, p)
	}
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")
	answered = h.store.load(h.token)
	if p := answered.Pending; answered.UpdateSignalledAt == nil || answered.UpdateHead != "c0ffee" ||
		answered.WorkRevision != assigned.WorkRevision+1 || p == nil || p.PhaseAssignmentRevision != assigned.WorkRevision {
		t.Fatalf("update answer stored head %q, revision %d and delivery %+v; want a recorded answer and an older assignment revision",
			answered.UpdateHead, answered.WorkRevision, p)
	}
	return h, delivery, assigned, answered
}

func TestCodexCarriedPhaseAssignmentAfterUpdateAnswer(t *testing.T) {
	for _, name := range []string{"current", "newer assignment", "phase completed", "clean outcome", "expired", "old generation", "unrelated invalidation"} {
		t.Run(name, func(t *testing.T) {
			h, delivery, assigned, answered := carriedAssignmentAnswered(t)
			round := testRound
			if name == "unrelated invalidation" {
				if err := h.m.ReleaseAnswered(h.ctx, "project-release:fixture"); err != nil {
					t.Fatal(err)
				}
				round = PodRound(testOtherPod)
				h.openUpdate(round, testReasons)
				h.signalUpdate("c0ffee")
				if c := h.store.load(h.token); c.WorkRevision != answered.WorkRevision+2 || c.UpdateRound != round {
					t.Fatalf("project release and new update left revision %d and round %s; want two further revisions and round %s",
						c.WorkRevision, c.UpdateRound, round)
				}
			}
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			if c := h.store.load(h.token); c.Pending != nil || c.CompletedPhase.Session != "" {
				t.Fatalf("the ended turn stored delivery %+v and completion %+v; want retirement without completion", c.Pending, c.CompletedPhase)
			}
			h.wantPrompts(1)

			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
				Unprompted: true, Carried: delivery.ID, Refused: true, HTTPStatus: 429}
			wantID, wantPrompts := "", 1
			switch name {
			case "newer assignment":
				next := delivery
				next.ID, next.Task, next.Entry, next.PhaseAssignmentEntry = "outbox:8", "Implement the revised change.", 3, 3
				h.must(next)
				wantID, wantPrompts = next.ID, 2
			case "phase completed":
				h.m.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
					return d.Entry != 2, nil
				}
			case "clean outcome":
				h.must(RequestTurnOutcome{Claim: h.token, Generation: refusal.Generation, Sequence: refusal.Sequence,
					Unprompted: true, Carried: delivery.ID})
			case "expired":
				h.advance(30 * time.Second)
			case "old generation":
				refusal.Generation--
			case "current":
				wantID, wantPrompts = delivery.ID, 2
			}
			beforeWrites := len(h.store.deliveryLog())
			h.must(refusal)
			h.must(refusal)
			stored := h.store.load(h.token)
			writes := h.store.deliveryLog()[beforeWrites:]
			if name == "current" {
				p := stored.Pending
				if p == nil || p.ID != delivery.ID || p.Task != delivery.Task || p.Entry != 2 || p.PlanTask != "repair" ||
					!p.PhaseAssignment || p.PhaseAssignmentEntry != 2 || p.PhaseAssignmentRevision != assigned.WorkRevision ||
					!p.ConfirmedAt.IsZero() || p.Ran ||
					p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" || stored.RefusedRun() != 1 ||
					len(writes) != 1 || writes[0] != "put "+delivery.ID || !h.armed(TimerPromptRetry) {
					t.Fatalf("the timely carried 429 and replay stored delivery %+v, refusal run %d and writes %v; want exactly one durable retry of %s",
						p, stored.RefusedRun(), writes, delivery.ID)
				}
				if stored.WorkRevision != answered.WorkRevision || stored.CompletedPhase.Session != "" || !stored.answeredOpenRound() {
					t.Fatalf("retry changed the update answer, its revision or task completion: %+v", stored)
				}
			} else if pendingID(stored.Pending) != wantID || len(writes) != 0 || h.armed(TimerPromptRetry) {
				t.Fatalf("the repeated 429 stored delivery %+v and writes %v; want %q and no retry", stored.Pending, writes, wantID)
			}

			h.advance(30 * time.Second)
			h.wantPrompts(1)
			h.must(PodUpdateEnded{Claim: h.token, Round: round})
			if sent := h.wantPrompts(wantPrompts); wantPrompts == 2 && sent[1].DeliveryID != wantID {
				t.Fatalf("round release sent %s, want %s", sent[1].DeliveryID, wantID)
			}
			h.observe(runtime.Alive)
			h.m.Wait()
			prompts := h.wantPrompts(wantPrompts)
			if name != "current" {
				return
			}
			if prompts[0].SendID == "" || prompts[1].SendID == "" || prompts[0].SendID == prompts[1].SendID {
				t.Fatalf("the two attempts must have different send IDs: %+v", prompts)
			}
			r := updateRetry{harness: h, delivery: delivery, answered: answered, refusal: refusal}
			r.turn()
			r.completed(prompts[1].SendID, 3)
			h.must(refusal)
			r.wantCompletion(answered.WorkRevision)
		})
	}
}

// updateRetry is phase assignment outbox:7 after its carried turn's update answer and timely
// carried 429: the daemon took it back for a retry, which the update round holds unsent.
type updateRetry struct {
	*harness
	delivery           RequestDeliver
	assigned, answered Claim
	refusal            RequestTurnOutcome
	answeredSend       string
}

func updateRetryHeld(t *testing.T) updateRetry {
	t.Helper()
	h, delivery, assigned, answered := carriedAssignmentAnswered(t)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: delivery.ID, Refused: true, HTTPStatus: 429}
	h.must(refusal)
	if p := h.store.load(h.token).Pending; p == nil || p.ID != delivery.ID || !p.ConfirmedAt.IsZero() || p.ProviderErrorRetries != 1 {
		t.Fatalf("the timely carried 429 stored %+v; want %s taken back for one retry", p, delivery.ID)
	}
	h.advance(30 * time.Second)
	return updateRetry{harness: h, delivery: delivery, assigned: assigned, answered: answered, refusal: refusal,
		answeredSend: h.wantPrompts(1)[0].SendID}
}

// endRound ends the update round and returns the send of the retry that the end lets go.
func (r updateRetry) endRound() string {
	r.t.Helper()
	r.must(PodUpdateEnded{Claim: r.token, Round: testRound})
	return r.wantPrompts(2)[1].SendID
}

// turn runs a turn that a send of the assignment started, to its end; its result is the caller's.
func (r updateRetry) turn() {
	r.t.Helper()
	r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
	r.mustQuiet(StreamTurnEnd{Claim: r.token})
}

func (r updateRetry) completed(send string, sequence uint64) {
	r.t.Helper()
	r.must(StreamPromptResult{Claim: r.token, Generation: r.refusal.Generation, DeliveryID: r.delivery.ID,
		SendID: send, TurnSequence: sequence, AgentInvoked: true, Status: "completed"})
}

func (r updateRetry) wantCompletion(revision WorkRevision) {
	r.t.Helper()
	c := r.store.load(r.token)
	if c.Pending != nil || !c.CompletedPhase.Matches(c.Session, r.delivery.Generation, phase.Implementing, "repair", 2, revision) {
		r.t.Fatalf("the store holds delivery %+v and completion %+v; want the assignment retired, completed at revision %d",
			c.Pending, c.CompletedPhase, revision)
	}
}

func (r updateRetry) wantNoCompletion() Claim {
	r.t.Helper()
	c := r.store.load(r.token)
	if c.CompletedPhase.Session != "" {
		r.t.Fatalf("the store holds completion %+v; want none", c.CompletedPhase)
	}
	return c
}

// askedAndCarried has the session ask for the pending retry and carry it in a turn of its own.
func (r updateRetry) askedAndCarried() {
	r.t.Helper()
	asked, err := r.m.AskTask(r.ctx, r.claim(), r.delivery.Generation, r.delivery.Phase, nil)
	if err != nil || asked.DeliveryID != r.delivery.ID {
		r.t.Fatalf("AskTask = %+v, %v; want %s", asked, err, r.delivery.ID)
	}
	r.must(StreamTurnStart{Claim: r.token})
	if err := r.m.AskCarried(r.ctx, r.claim(), r.delivery.ID); err != nil {
		r.t.Fatalf("AskCarried: %v", err)
	}
	r.mustQuiet(StreamTurnEnd{Claim: r.token})
	if c := r.store.load(r.token); c.Pending != nil || c.CompletedPhase.Session != "" {
		r.t.Fatalf("the asked turn's end stored delivery %+v and completion %+v; want retirement without completion", c.Pending, c.CompletedPhase)
	}
}

// refusedAgain reports a timely carried 429 of that asked turn twice; it must take the retry back
// once more, with one write and the ladder's timer, and the timer's send is returned.
func (r updateRetry) refusedAgain(sent int) string {
	r.t.Helper()
	again := r.refusal
	again.Sequence += 10
	before := len(r.store.deliveryLog())
	r.must(again)
	r.must(again)
	p, writes := r.store.load(r.token).Pending, r.store.deliveryLog()[before:]
	if p == nil || p.ID != r.delivery.ID || !p.ConfirmedAt.IsZero() || len(writes) != 1 || writes[0] != "put "+r.delivery.ID ||
		!r.armed(TimerPromptRetry) {
		r.t.Fatalf("a second timely carried 429 of the retry stored %+v with writes %v, retry armed %t; want %s taken back once more",
			p, writes, r.armed(TimerPromptRetry), r.delivery.ID)
	}
	if err := r.fireNow(TimerPromptRetry); err != nil {
		r.t.Fatalf("the ladder's timer: %v", err)
	}
	r.m.Wait()
	return r.wantPrompts(sent + 1)[sent].SendID
}

func TestACodexUpdateRetryCompletesOnlyByASendOfItsRevision(t *testing.T) {
	t.Run("the answered turn's send during the retry", func(t *testing.T) {
		r := updateRetryHeld(t)
		retry := r.endRound()
		r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
		r.completed(r.answeredSend, 1)
		if c := r.wantNoCompletion(); c.Pending == nil || c.Pending.Ran || c.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("the answered turn's result changed the retry in its turn: %+v", c.Pending)
		}
		r.mustQuiet(StreamTurnEnd{Claim: r.token})
		r.completed(retry, 3)
		r.wantCompletion(r.answered.WorkRevision)
	})
	t.Run("an earlier send at the retry's revision", func(t *testing.T) {
		r := updateRetryHeld(t)
		r.conn.FailPrompt(errBoom)
		lost := r.endRound()
		r.conn.FailPrompt(nil)
		r.observe(runtime.Alive)
		r.m.Wait()
		latest := r.wantPrompts(3)[2].SendID
		r.turn()
		r.completed(lost, 3)
		r.wantCompletion(r.answered.WorkRevision)
		r.completed(latest, 4)
		r.wantCompletion(r.answered.WorkRevision)
	})
	t.Run("a resend the worker shim answers with an invalidated send's result", func(t *testing.T) {
		r := updateRetryHeld(t)
		var shim shimwire.Dedupe
		r.conn.FailPrompt(errBoom)
		lost := r.endRound()
		if forward, _ := shim.DaemonFrame(shimwire.Prompt{ID: lost, DeliveryID: r.delivery.ID}); !forward {
			t.Fatal("control: the shim did not forward the first send of the retry")
		}
		shim.AgentFrame(shimwire.Response{ID: lost, Command: shimwire.TypePrompt, Success: true})
		shim.AgentFrame(shimwire.AgentStart{DeliveryID: r.delivery.ID})
		if err := r.m.ReleaseAnswered(r.ctx, "project-release:fixture"); err != nil {
			t.Fatal(err)
		}
		shim.AgentFrame(shimwire.AgentEnd{})
		shim.AgentFrame(shimwire.PromptResult{ID: lost, AgentInvoked: true, Status: "completed", TurnSequence: 3})
		r.conn.FailPrompt(nil)
		r.observe(runtime.Alive)
		r.m.Wait()
		latest := r.wantPrompts(3)[2].SendID
		forward, frames := shim.DaemonFrame(shimwire.Prompt{ID: latest, DeliveryID: r.delivery.ID})
		replayed := 0
		for _, frame := range frames {
			switch f := frame.(type) {
			case shimwire.AgentStart:
				r.must(StreamTurnStart{Claim: r.token, DeliveryID: f.DeliveryID})
			case shimwire.AgentEnd:
				r.mustQuiet(StreamTurnEnd{Claim: r.token})
			case shimwire.PromptResult:
				replayed++
				r.completed(f.ID, f.TurnSequence)
			}
		}
		if forward || replayed != 1 {
			t.Fatalf("control: the shim forwarded the resend %t and replayed %d results; want the first send's result under %s", forward, replayed, latest)
		}
		if c := r.wantNoCompletion(); c.WorkRevision != r.answered.WorkRevision+1 {
			t.Fatalf("the release answer left revision %d, want %d", c.WorkRevision, r.answered.WorkRevision+1)
		}
	})
	// The daemon cannot tell this resend's own turn from the shim's replay of the send before it:
	// both carry the new send ID and the same frames. It records no completion rather than one the
	// invalidation outdates, and the workflow gives the assignment again at the next ready.
	t.Run("a resend after an invalidation of a send whose fate is unknown", func(t *testing.T) {
		r := updateRetryHeld(t)
		r.conn.FailPrompt(errBoom)
		lost := r.endRound()
		if err := r.m.ReleaseAnswered(r.ctx, "project-release:fixture"); err != nil {
			t.Fatal(err)
		}
		r.conn.FailPrompt(nil)
		r.observe(runtime.Alive)
		r.m.Wait()
		latest := r.wantPrompts(3)[2].SendID
		if latest == lost || latest == "" {
			t.Fatalf("control: the resend has no send ID of its own: %q", latest)
		}
		r.turn()
		r.completed(latest, 4)
		if c := r.wantNoCompletion(); c.Pending != nil || c.WorkRevision != r.answered.WorkRevision+1 {
			t.Fatalf("the resend's own turn left delivery %+v at revision %d; want it retired unfinished at revision %d",
				c.Pending, c.WorkRevision, r.answered.WorkRevision+1)
		}
	})
	t.Run("an invalidation in the retry's turn", func(t *testing.T) {
		r := updateRetryHeld(t)
		retry := r.endRound()
		r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
		if err := r.m.ReleaseAnswered(r.ctx, "project-release:fixture"); err != nil {
			t.Fatal(err)
		}
		r.mustQuiet(StreamTurnEnd{Claim: r.token})
		r.completed(retry, 3)
		if c := r.wantNoCompletion(); c.Pending != nil || c.WorkRevision != r.answered.WorkRevision+1 {
			t.Fatalf("after the release's answer in the retry's turn the store holds delivery %+v at revision %d; want it retired at revision %d",
				c.Pending, c.WorkRevision, r.answered.WorkRevision+1)
		}
	})
	t.Run("a restart in the retry's turn", func(t *testing.T) {
		r := updateRetryHeld(t)
		retry := r.endRound()
		r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
		r.restart()
		r.mustQuiet(StreamTurnEnd{Claim: r.token})
		r.completed(retry, 3)
		r.wantCompletion(r.answered.WorkRevision)
		writes := len(r.store.deliveryLog())
		r.restart()
		r.completed(retry, 3)
		r.must(r.refusal)
		r.observe(runtime.Alive)
		r.m.Wait()
		r.wantPrompts(2)
		r.wantCompletion(r.answered.WorkRevision)
		if got := r.store.deliveryLog()[writes:]; len(got) != 0 {
			t.Fatalf("after another restart the replayed result and 429 wrote %v; want nothing", got)
		}
	})
	t.Run("a send record of an earlier daemon", func(t *testing.T) {
		r := updateRetryHeld(t)
		retry := r.endRound()
		r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
		r.store.mu.Lock()
		d := r.store.deliveries[r.token]
		for i, s := range d.IssuedSends {
			d.IssuedSends[i] = IssuedSend{Request: s.Request, Generation: s.Generation, Answered: s.Answered}
		}
		r.store.deliveries[r.token] = d
		r.store.mu.Unlock()
		r.restart()
		r.mustQuiet(StreamTurnEnd{Claim: r.token})
		r.completed(retry, 3)
		if c := r.wantNoCompletion(); c.Pending == nil || c.Pending.ID != r.delivery.ID {
			t.Fatalf("a result whose send record names no retry revision left %+v; want the retry held, uncompleted", c.Pending)
		}
	})
	t.Run("a result that names no send", func(t *testing.T) {
		r := updateRetryHeld(t)
		r.endRound()
		r.turn()
		r.completed("", 3)
		if c := r.wantNoCompletion(); c.Pending != nil {
			t.Fatalf("a result that names no send left %+v; want the retry's turn settled without completion", c.Pending)
		}
	})
	t.Run("a second carried refusal", func(t *testing.T) {
		r := updateRetryHeld(t)
		r.endRound()
		r.advance(testRPC)
		r.askedAndCarried()
		retry := r.refusedAgain(2)
		r.turn()
		r.completed(retry, 13)
		r.wantCompletion(r.answered.WorkRevision)
	})
	t.Run("a refused write of the retry's send", func(t *testing.T) {
		r := updateRetryHeld(t)
		r.store.fail("PutDelivery", errBoom)
		_ = r.handle(PodUpdateEnded{Claim: r.token, Round: testRound})
		r.wantPrompts(1)
		if p := r.claim().Pending; p == nil || p.PhaseAssignmentRevision != r.assigned.WorkRevision {
			t.Fatalf("after the refused write of its send the retry holds %+v; want its assignment revision %d as stored",
				p, r.assigned.WorkRevision)
		}
		r.store.fail("PutDelivery", nil)
		r.askedAndCarried()
		retry := r.refusedAgain(1)
		r.turn()
		r.completed(retry, 13)
		r.wantCompletion(r.answered.WorkRevision)
	})
}

func TestLateCodexCarriedRefusalRecoversTheTaskAfterTheNextStart(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendCodex)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)

	refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
		Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
	h.must(refusal)
	h.must(refusal)

	if p := h.store.load(h.token).Pending; p == nil || p.ID != askedDelivery.ID ||
		!p.ConfirmedAt.IsZero() || p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" {
		t.Fatalf("after the late 429 and its replay the store holds %+v, want %s unconfirmed and queued for one retry", p, askedDelivery.ID)
	}
	if c := h.claim(); c.ProviderErrorRun != 1 || !h.armed(TimerPromptRetry) {
		t.Fatalf("the run of provider errors is %d and the retry is armed %t, want one error and an armed retry",
			c.ProviderErrorRun, h.armed(TimerPromptRetry))
	}
	h.wantState(StateWorking)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(1)
	h.advance(promptRetryFirst)
	if got := h.wantPrompts(2)[1].DeliveryID; got != askedDelivery.ID {
		t.Fatalf("the retry sends %s, want %s", got, askedDelivery.ID)
	}
}

func TestLateCodexCarriedRefusalAfterNewsRecoversTheExactTask(t *testing.T) {
	for _, tc := range []struct {
		name string
		wake RequestDeliver
	}{
		{"design news", newsAloneTask(testToken, 8, askedDelivery.Generation, askedDelivery.Phase)},
		{"wait expiry", RequestDeliver{Claim: testToken, ID: "outbox:8", Row: 8, Generation: askedDelivery.Generation,
			Task: "Your declared wait has elapsed.", WaitID: "wait-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := carriedTaskEnded(t, runtime.BackendCodex)
			wakeErr := h.handle(tc.wake)
			if wakeErr != nil && !errors.Is(wakeErr, ErrDeliveryPending) {
				t.Fatalf("deliver %s: %v", tc.wake.ID, wakeErr)
			}

			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
				Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
			for range 2 {
				answer, err := h.m.HandleTurnOutcome(h.ctx, refusal)
				if err != nil || answer.Failed || answer.RefusedRun != 1 {
					t.Fatalf("the numbered 429 and its replay: %+v, %v; want one refused turn and no failure", answer, err)
				}
			}
			p := h.store.load(h.token).Pending
			if p == nil || p.ID != askedDelivery.ID || p.Task != askedDelivery.Task || p.Entry != askedDelivery.Entry ||
				p.Generation != askedDelivery.Generation || p.Phase != askedDelivery.Phase || !p.ConfirmedAt.IsZero() ||
				p.Ran || p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" {
				t.Fatalf("after the late 429 and its replay the store holds %+v, want the carried assignment recovered under %s with one retry", p, askedDelivery.ID)
			}
			if !errors.Is(wakeErr, ErrDeliveryPending) {
				t.Fatalf("initial delivery of %s returned %v, want it deferred", tc.wake.ID, wakeErr)
			}
			if err := h.handle(tc.wake); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("delivery of %s during backoff returned %v, want it deferred", tc.wake.ID, err)
			}
			h.wantNoFailure()
			h.wantBudgets(Budgets{})
			h.advance(29 * time.Second)
			h.wantPrompts(1)
			h.advance(time.Second)
			sent := h.wantPrompts(2)[1]
			if sent.DeliveryID != askedDelivery.ID || !strings.Contains(sent.Message, askedDelivery.Task) {
				t.Fatalf("the timer sent %+v, want the carried assignment %s", sent, askedDelivery.ID)
			}
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: sent.DeliveryID})
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(tc.wake)
			if sent := h.wantPrompts(3)[2]; sent.DeliveryID != tc.wake.ID {
				t.Fatalf("after the retry's turn the prompt names %s, want deferred delivery %s", sent.DeliveryID, tc.wake.ID)
			}
		})
	}
}

func TestCodexNewsCanProceedAfterCarriedRecoveryEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		settle func(*harness, RequestTurnOutcome) int
	}{
		{"the exact clean outcome", func(h *harness, r RequestTurnOutcome) int {
			h.must(RequestTurnOutcome{Claim: h.token, Generation: r.Generation, Sequence: 1,
				Unprompted: true, Carried: r.Carried})
			return 1
		}},
		{"a later clean outcome before the 429", func(h *harness, r RequestTurnOutcome) int {
			h.must(RequestTurnOutcome{Claim: h.token, Generation: r.Generation, Sequence: r.Sequence + 1, Unprompted: true})
			h.must(r)
			return 1
		}},
		{"genuine newer assignment", func(h *harness, _ RequestTurnOutcome) int {
			replacement := askedDelivery
			replacement.ID, replacement.Task, replacement.Entry = "outbox:9", "Implement the revised change.", askedDelivery.Entry+1
			h.must(replacement)
			if sent := h.wantPrompts(2)[1]; sent.DeliveryID != replacement.ID {
				h.t.Fatalf("the second prompt names %s, want the newer assignment %s", sent.DeliveryID, replacement.ID)
			}
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: replacement.ID})
			h.must(StreamTurnEnd{Claim: h.token})
			return 2
		}},
		{"the live phase ended", func(h *harness, _ RequestTurnOutcome) int {
			h.m.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				return d.ID != askedDelivery.ID, nil
			}
			return 1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := carriedTaskEnded(t, runtime.BackendCodex)
			news := newsAloneTask(h.token, 8, askedDelivery.Generation, askedDelivery.Phase)
			if err := h.handle(news); !errors.Is(err, ErrDeliveryPending) {
				t.Fatalf("initial news delivery returned %v, want it deferred until the carried task settles", err)
			}
			r := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
				Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
			sent := tc.settle(h, r)
			h.must(r)
			if h.armed(TimerPromptRetry) || h.claim().Pending != nil {
				t.Fatalf("after %s and the late 429 the claim holds %+v, retry armed %t; want no revived assignment",
					tc.name, h.claim().Pending, h.armed(TimerPromptRetry))
			}
			h.must(news)
			if got := h.wantPrompts(sent + 1)[sent].DeliveryID; got != news.ID {
				t.Fatalf("news went as %s, want %s", got, news.ID)
			}
		})
	}
}

func TestCodexNewsProceedsWhenTheCarriedOutcomeNeverArrives(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendCodex)
	news := newsAloneTask(h.token, 8, askedDelivery.Generation, askedDelivery.Phase)
	if err := h.handle(news); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("initial news delivery returned %v, want it deferred", err)
	}
	h.advance(29 * time.Second)
	if err := h.handle(news); !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("news at 29 seconds returned %v, want the carried outcome still awaited", err)
	}
	h.wantPrompts(1)
	h.advance(time.Second)
	h.must(news)
	if got := h.wantPrompts(2)[1].DeliveryID; got != news.ID {
		t.Fatalf("after 30 seconds the second prompt names %s, want the news %s", got, news.ID)
	}
	h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429})
	if p := h.pending(); p.ID != news.ID || h.armed(TimerPromptRetry) {
		t.Fatalf("after the expired 429 the claim holds %s, retry armed %t; want the news and no retry", p.ID, h.armed(TimerPromptRetry))
	}
}

func TestCodexCarriedRefusalKeepsEligibilityThroughThePhaseRead(t *testing.T) {
	for _, tc := range []struct {
		name      string
		arrival   time.Duration
		phaseRead time.Duration
		phaseLive bool
		wantReads int
		wantRetry bool
	}{
		{"read finishes before expiry", 28 * time.Second, time.Second, true, 1, true},
		{"live phase read crosses expiry", 29 * time.Second, 2 * time.Second, true, 1, true},
		{"phase ends during a read that crosses expiry", 29 * time.Second, 2 * time.Second, false, 1, false},
		{"report arrives at expiry", 30 * time.Second, 0, true, 0, false},
		{"report arrives after expiry", 31 * time.Second, 0, true, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := carriedTaskEnded(t, runtime.BackendCodex)
			h.advance(tc.arrival)
			enteredAt := h.clock.Now()
			reads := 0
			h.m.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				if d.ID != askedDelivery.ID || d.Phase != askedDelivery.Phase || d.Generation != askedDelivery.Generation || d.Entry != askedDelivery.Entry {
					t.Errorf("live phase read for %+v, want the exact carried assignment %s", d, askedDelivery.ID)
				}
				reads++
				if reads == 1 {
					h.clock.setNow(h.clock.Now().Add(tc.phaseRead))
				}
				return tc.phaseLive, nil
			}
			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
				Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
			report := func() {
				answer, err := h.m.HandleTurnOutcome(h.ctx, refusal)
				if err != nil || answer != (TurnOutcomeAnswer{RefusedRun: 1}) {
					t.Fatalf("numbered 429 report = %+v, %v; want one refusal and no claim failure", answer, err)
				}
			}
			report()
			if elapsed := h.clock.Now().Sub(enteredAt); reads != tc.wantReads || elapsed != tc.phaseRead {
				t.Fatalf("the report made %d phase reads in %s, want %d in %s", reads, elapsed, tc.wantReads, tc.phaseRead)
			}
			p := h.store.load(h.token).Pending
			if !tc.wantRetry {
				if p != nil || h.armed(TimerPromptRetry) {
					t.Fatalf("the refusal restored %+v, retry armed %t; want neither", p, h.armed(TimerPromptRetry))
				}
				h.advance(30 * time.Second)
				h.wantPrompts(1)
				return
			}
			if p == nil || p.ID != askedDelivery.ID || p.Task != askedDelivery.Task || p.Phase != askedDelivery.Phase ||
				p.Generation != askedDelivery.Generation || p.Entry != askedDelivery.Entry || !p.ConfirmedAt.IsZero() ||
				p.Ran || p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" {
				t.Fatalf("after the phase read the store holds %+v, want carried assignment %s with one retry", p, askedDelivery.ID)
			}

			h.advance(10 * time.Second)
			report()
			if c := h.store.load(h.token); reads != tc.wantReads || c.ProviderErrorRun != 1 || c.Pending == nil || c.Pending.ProviderErrorRetries != 1 {
				t.Fatalf("replay left %d phase reads, provider error run %d and %+v pending; want one read, one error and one retry", reads, c.ProviderErrorRun, c.Pending)
			}
			h.advance(19 * time.Second)
			h.wantPrompts(1)
			h.advance(time.Second)
			sent := h.wantPrompts(2)[1]
			if sent.DeliveryID != askedDelivery.ID || !strings.Contains(sent.Message, askedDelivery.Task) {
				t.Fatalf("the timer sent %+v, want carried assignment %s", sent, askedDelivery.ID)
			}
		})
	}
}

func TestACodexCarriedRefusalCanRetryAfterTheLivePhaseReadFails(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendCodex)
	readErr := errBoom
	h.m.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
		if d.ID != askedDelivery.ID {
			t.Fatalf("the live phase was checked for %s, want %s", d.ID, askedDelivery.ID)
		}
		return readErr == nil, readErr
	}
	r := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
	if _, err := h.m.HandleTurnOutcome(h.ctx, r); !errors.Is(err, errBoom) {
		t.Fatalf("the first outcome report returned %v, want the live phase read error", err)
	}
	if c := h.claim(); c.Pending != nil || c.RefusedRun() != 0 || c.ProviderErrorRun != 0 {
		t.Fatalf("the report with a failed phase read left %+v, refusal run %d, provider error run %d; want nothing applied",
			c.Pending, c.RefusedRun(), c.ProviderErrorRun)
	}
	readErr = nil
	h.must(r)
	h.must(r)
	if c := h.store.load(h.token); c.Pending == nil || c.Pending.ID != askedDelivery.ID || c.Pending.ProviderErrorRetries != 1 ||
		c.RefusedRun() != 1 || c.ProviderErrorRun != 1 {
		t.Fatalf("the retried report left %+v, refusal run %d, provider error run %d; want %s recovered once",
			c.Pending, c.RefusedRun(), c.ProviderErrorRun, askedDelivery.ID)
	}
}

func TestACodexCarriedRefusalKeepsItsBackoffWhenTheDeliveryWriteFails(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendCodex)
	refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}

	cut := brokenConnection()
	h.store.fail("PutDelivery", cut)
	for range 2 {
		if _, err := h.m.HandleTurnOutcome(h.ctx, refusal); !errors.Is(err, cut) {
			t.Fatalf("a report with the delivery write still failing returned %v, want %v", err, cut)
		}
		if c := h.store.load(h.token); c.Pending != nil || c.RefusedRun() != 0 {
			t.Fatalf("the failed write left %+v and refusal run %d, want neither stored", c.Pending, c.RefusedRun())
		}
	}
	h.store.fail("PutDelivery", nil)
	h.must(refusal)
	h.must(refusal)
	if c := h.store.load(h.token); c.Pending == nil || c.Pending.ID != askedDelivery.ID || c.Pending.ProviderErrorRetries != 1 ||
		c.RefusedRun() != 1 || c.ProviderErrorRun != 1 {
		t.Fatalf("after the write recovered the store holds %+v, refusal run %d, provider error run %d; want %s recovered once",
			c.Pending, c.RefusedRun(), c.ProviderErrorRun, askedDelivery.ID)
	}
	h.advance(29 * time.Second)
	h.wantPrompts(1)
	h.advance(time.Second)
	if got := h.wantPrompts(2)[1].DeliveryID; got != askedDelivery.ID {
		t.Fatalf("the timer sent %s, want %s", got, askedDelivery.ID)
	}
}

func TestAnOhMyPiCarriedAssignmentDoesNotDeferNewsAfterItsTurn(t *testing.T) {
	h := carriedTaskEnded(t, runtime.BackendOmp)
	news := newsAloneTask(h.token, 8, askedDelivery.Generation, askedDelivery.Phase)
	h.must(news)
	if got := h.wantPrompts(2)[1].DeliveryID; got != news.ID {
		t.Fatalf("the second prompt names %s, want news %s", got, news.ID)
	}
}

func TestLateCarriedRefusalAfterTheNextStartCannotRestoreSupersededWork(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend runtime.Backend
		before  func(*harness, *RequestTurnOutcome)
	}{
		{"later clean outcome", runtime.BackendCodex, func(h *harness, _ *RequestTurnOutcome) {
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2, Unprompted: true})
		}},
		{"the carried outcome already settled", runtime.BackendCodex, func(h *harness, r *RequestTurnOutcome) {
			h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
				Unprompted: true, Carried: askedDelivery.ID})
			r.Sequence = 2
		}},
		{"stopped phase", runtime.BackendCodex, func(h *harness, _ *RequestTurnOutcome) {
			if retired, err := h.m.RetireStoppedTask(h.ctx, askedDelivery.Phase, askedDelivery.Generation, askedDelivery.Entry); retired || err != nil {
				t.Fatalf("RetireStoppedTask = %t, %v; want no pending task to retire", retired, err)
			}
		}},
		{"wrong delivery", runtime.BackendCodex, func(_ *harness, r *RequestTurnOutcome) {
			r.Carried = "outbox:other"
		}},
		{"old generation", runtime.BackendCodex, func(_ *harness, r *RequestTurnOutcome) {
			r.Generation--
		}},
		{"replacement launch", runtime.BackendCodex, func(h *harness, r *RequestTurnOutcome) {
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.must(RequestEnd{Claim: h.token})
			h.m.deps.Specs = &profileSpecs{testSpecs: h.specs, backend: runtime.BackendCodex}
			h.launch()
			if c := h.claim(); c.Generation != r.Generation+1 || c.RecordedSessionBackend() != runtime.BackendCodex {
				h.t.Fatalf("replacement launch is generation %d on %q, want generation %d on Codex",
					c.Generation, c.RecordedSessionBackend(), r.Generation+1)
			}
			r.Generation = h.generation()
		}},
		{"duplicate sequence", runtime.BackendCodex, func(h *harness, r *RequestTurnOutcome) {
			first := *r
			first.Carried = ""
			h.must(first)
		}},
		{"new delivery", runtime.BackendCodex, func(h *harness, _ *RequestTurnOutcome) {
			newTask := askedDelivery
			newTask.ID, newTask.Entry = "outbox:8", askedDelivery.Entry+1
			h.must(newTask)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.wantPrompts(2)
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: newTask.ID})
			h.must(StreamTurnEnd{Claim: h.token})
		}},
		{"Oh My Pi", runtime.BackendOmp, func(_ *harness, _ *RequestTurnOutcome) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := carriedTaskEnded(t, tc.backend)
			h.must(StreamTurnStart{Claim: h.token})
			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
				Unprompted: true, Carried: askedDelivery.ID, Refused: true, HTTPStatus: 429}
			tc.before(h, &refusal)
			if p := h.claim().Pending; p != nil {
				t.Fatalf("before the 429 the claim holds %+v, want no pending task", p)
			}

			h.must(refusal)

			if p := h.store.load(h.token).Pending; p != nil || h.armed(TimerPromptRetry) {
				t.Fatalf("after the 429 the store holds %+v and the retry is armed %t, want neither", p, h.armed(TimerPromptRetry))
			}
			h.wantNoFailure()
		})
	}
}

func TestAnAskedTaskIsConfirmedByTheTurnItsAnswerCarriesAndNotByAnUnrelatedTurn(t *testing.T) {
	h, text := promptNoTurnTook(t)
	if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked.DeliveryID != askedDelivery.ID {
		t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the unrelated turn left %+v, want %s pending and unconfirmed", p, askedDelivery.ID)
	}
	if h.m.asked.delivery != askedDelivery.ID {
		t.Fatalf("in the unrelated turn the mark names %q, want %s: the daemon's sends stay held while it stands", h.m.asked.delivery, askedDelivery.ID)
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatalf("end the unrelated turn: %v", err)
	}
	if p := h.claim().Pending; p == nil || p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the end of the unrelated turn left %+v, want %s still pending and unconfirmed", p, askedDelivery.ID)
	}
	if h.m.asked.delivery != "" || h.m.asked.carried {
		t.Fatalf("after the unrelated turn the mark names %q (carried %t), want none: the daemon's sends go on", h.m.asked.delivery, h.m.asked.carried)
	}

	asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil)
	if err != nil || asked != (AskedTask{Task: text, DeliveryID: askedDelivery.ID}) {
		t.Fatalf("the second AskTask = %+v, %v; want the task again under %s", asked, err, askedDelivery.ID)
	}
	if err := h.m.AskCarried(h.ctx, h.claim(), askedDelivery.ID); err != nil {
		t.Fatalf("AskCarried: %v", err)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); p.ID != askedDelivery.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("the recovered turn left %+v, want %s confirmed by it", p, askedDelivery.ID)
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatalf("end the recovered turn: %v", err)
	}
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds %+v once the recovered turn ended, want the task retired at its end", p)
	}
}

func TestACarriedWordOfAClaimThatHasMovedSinceConfirmsNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale func(Claim) Claim
	}{
		{"an earlier launch", func(c Claim) Claim { c.Generation++; return c }},
		{"another session", func(c Claim) Claim { c.Session = "ses_other"; return c }},
		{"a rotated capability", func(c Claim) Claim { c.CapabilityHash = []byte("rotated"); return c }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := promptNoTurnTook(t)
			if tc.name == "another session" && h.claim().Session == "" {
				t.Fatal("the live claim records no session, so this case proves nothing")
			}
			if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked.DeliveryID != askedDelivery.ID {
				t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
			}
			if err := h.m.AskCarried(h.ctx, tc.stale(h.claim()), askedDelivery.ID); err != nil {
				t.Fatalf("AskCarried: %v", err)
			}
			h.must(StreamTurnStart{Claim: h.token})
			if p := h.pending(); p.ID != askedDelivery.ID || !p.ConfirmedAt.IsZero() {
				t.Fatalf("the word of %s confirmed %+v, want %s pending and unconfirmed", tc.name, p, askedDelivery.ID)
			}
		})
	}
}

func TestAForgetOfAClaimThatHasMovedSinceEndsNoMark(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale bool
	}{
		{"an earlier launch's forget", true},
		{"the live claim's own forget", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := promptNoTurnTook(t)
			if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked.DeliveryID != askedDelivery.ID {
				t.Fatalf("AskTask = %+v, %v; want %s", asked, err, askedDelivery.ID)
			}
			asker := h.claim()
			if tc.stale {
				asker.Generation++
			}
			h.m.ForgetAsk(asker, askedDelivery.ID)
			want := ""
			if tc.stale {
				want = askedDelivery.ID
			}
			if got := h.m.asked.delivery; got != want {
				t.Fatalf("after %s the mark names %q, want %q", tc.name, got, want)
			}
		})
	}
}

func TestAnAskedTaskThatStartsTheWorkingCopyNamesTheHeadItsStartNames(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	deliver := nextChangeTask()
	deliver.ID = "outbox:8"
	h.must(deliver)
	sent := h.wantPrompts(1)[0]
	h.advance(testRPC)
	asked, err := h.m.AskTask(h.ctx, h.claim(), deliver.Generation, deliver.Phase, nil)
	if want := (AskedTask{Task: sent.Message, DeliveryID: "outbox:8", Head: nextChangeAt.MergedHead}); err != nil || asked != want {
		t.Fatalf("AskTask = %+v, %v; want %+v", asked, err, want)
	}
	if !opensWith(asked.Task, startLine) {
		t.Fatalf("the answered text %q does not open with the start line %q", asked.Task, startLine)
	}
}

func TestAnAskIsAnsweredNothingWhereTheDaemonWouldNotSendTheTaskNow(t *testing.T) {
	t.Run("the wait for the prompt's turn is armed", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(askedDelivery)
		h.wantPrompts(1)
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask = %+v, %v; want nothing while the prompt's turn may still start", asked, err)
		}
	})
	t.Run("the claim is in a turn", func(t *testing.T) {
		h, _ := promptNoTurnTook(t)
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: askedDelivery.ID})
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask = %+v, %v; want nothing in a turn", asked, err)
		}
	})
	for _, tc := range []struct {
		name       string
		generation uint64
		at         phase.Phase
	}{
		{"another run", askedDelivery.Generation + 1, askedDelivery.Phase},
		{"another phase", askedDelivery.Generation, phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := promptNoTurnTook(t)
			if asked, err := h.m.AskTask(h.ctx, h.claim(), tc.generation, tc.at, nil); err != nil || asked != (AskedTask{}) {
				t.Fatalf("AskTask = %+v, %v; want nothing for a task of %s", asked, err, tc.name)
			}
			h.observe(runtime.Alive)
			h.m.Wait()
			h.wantPrompts(2)
		})
	}
}

func TestAnAskOfAClaimThatHasMovedSinceIsAnsweredNothingAndLeavesNoMark(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stale func(Claim) Claim
	}{
		{"an earlier launch", func(c Claim) Claim { c.Generation++; return c }},
		{"another session", func(c Claim) Claim { c.Session = "ses_other"; return c }},
		{"a rotated capability", func(c Claim) Claim { c.CapabilityHash = []byte("rotated"); return c }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := promptNoTurnTook(t)
			if tc.name == "another session" && h.claim().Session == "" {
				t.Fatal("the live claim records no session, so this case proves nothing")
			}
			if asked, err := h.m.AskTask(h.ctx, tc.stale(h.claim()), askedDelivery.Generation, askedDelivery.Phase, nil); err != nil || asked != (AskedTask{}) {
				t.Fatalf("AskTask of %s = %+v, %v; want nothing", tc.name, asked, err)
			}
			h.observe(runtime.Alive)
			h.m.Wait()
			h.wantPrompts(2)
		})
	}
}

func TestAnAskWhoseRequestIsDoneIsAnsweredNothingAndLeavesNoMark(t *testing.T) {
	t.Run("the turn that names no delivery", func(t *testing.T) {
		h, _ := promptNoTurnTook(t)
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, func() bool { return true }); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask of a gone asker = %+v, %v; want nothing", asked, err)
		}
		h.must(StreamTurnStart{Claim: h.token})
		if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
			t.Fatalf("end the turn: %v", err)
		}
		if p := h.claim().Pending; p == nil || p.ID != askedDelivery.ID {
			t.Fatalf("the claim holds %+v once a turn that names no delivery ended, want %s still pending: no ask's mark took the turn", p, askedDelivery.ID)
		}
	})
	t.Run("the sweep's finding", func(t *testing.T) {
		h, _ := promptNoTurnTook(t)
		if asked, err := h.m.AskTask(h.ctx, h.claim(), askedDelivery.Generation, askedDelivery.Phase, func() bool { return true }); err != nil || asked != (AskedTask{}) {
			t.Fatalf("AskTask of a gone asker = %+v, %v; want nothing", asked, err)
		}
		h.observe(runtime.Alive)
		h.m.Wait()
		h.wantPrompts(2)
	})
}
