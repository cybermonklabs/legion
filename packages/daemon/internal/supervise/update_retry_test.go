package supervise

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type retryArmClock struct {
	*fakeClock
	retryArms int
}

func (c *retryArmClock) AfterFuncKind(kind TimerKind, d time.Duration, f func()) Cancel {
	if kind == TimerPromptRetry {
		c.retryArms++
	}
	return c.AfterFunc(d, f)
}

func (c *retryArmClock) AtKind(kind TimerKind, at time.Time, f func()) Cancel {
	if kind == TimerPromptRetry {
		c.retryArms++
	}
	return c.At(at, f)
}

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
			arms := &retryArmClock{fakeClock: h.clock}
			h.m.deps.Clock = arms
			h.must(refusal)
			h.must(refusal)
			h.m.deps.Clock = arms.fakeClock
			stored := h.store.load(h.token)
			writes := h.store.deliveryLog()[beforeWrites:]
			wantArms := 0
			if name == "current" {
				wantArms = 1
			}
			if arms.retryArms != wantArms {
				t.Fatalf("the timely carried 429 and its replay armed the retry %d times; want %d", arms.retryArms, wantArms)
			}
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

func (r updateRetry) endRound() string {
	r.t.Helper()
	r.must(PodUpdateEnded{Claim: r.token, Round: testRound})
	return r.wantPrompts(2)[1].SendID
}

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

// TestACodexUpdateRetryCompletesOnlyByASendOfItsRevision holds the retry of the Codex phase
// assignment whose carried turn an update answer outdated: only a result of a send made at the
// retry's own revision completes it. Within one launch the daemon cannot tell a resend's own turn
// from the worker shim's replay of the send before it, which carries the resend's ID and the same
// frames, so after a further invalidation it records no completion rather than one that
// invalidation outdates, and the workflow gives the assignment again at the next ready.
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
	t.Run("the shim answers the marked retry's first send with the lost turn's completed result", func(t *testing.T) {
		delivery := askedDelivery
		delivery.PhaseAssignment, delivery.PhaseAssignmentEntry = true, delivery.Entry
		delivery.PlanTask = "repair"
		c := fixture(StateReady)
		c.Pending = nil
		c.SessionRun.Backend = runtime.BackendCodex
		h := newHarnessOf(t, c)
		h.conns.Register(h.token, h.conn)
		h.conn.FailPrompt(unansweredFrame)
		h.must(delivery)
		h.conn.FailPrompt(nil)
		first := h.wantPrompts(1)[0].SendID
		var shim shimwire.Dedupe
		if forward, _ := shim.DaemonFrame(shimwire.Prompt{ID: first, DeliveryID: delivery.ID}); !forward {
			t.Fatal("control: the shim did not forward the assignment's first send")
		}
		shim.AgentFrame(shimwire.Response{ID: first, Command: shimwire.TypePrompt, Success: true})
		shim.AgentFrame(shimwire.AgentStart{DeliveryID: delivery.ID})
		shim.AgentFrame(shimwire.AgentEnd{})
		shim.AgentFrame(shimwire.PromptResult{ID: first, AgentInvoked: true, Status: "completed", TurnSequence: 1})
		asked, err := h.m.AskTask(h.ctx, h.claim(), delivery.Generation, delivery.Phase, nil)
		if err != nil || asked.DeliveryID != delivery.ID {
			t.Fatalf("AskTask = %+v, %v; want %s", asked, err, delivery.ID)
		}
		h.must(StreamTurnStart{Claim: h.token})
		if err := h.m.AskCarried(h.ctx, h.claim(), delivery.ID); err != nil {
			t.Fatal(err)
		}
		assigned := h.store.load(h.token)
		h.openUpdate(testRound, testReasons)
		h.signalUpdate("c0ffee")
		answered := h.store.load(h.token)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
			Unprompted: true, Carried: delivery.ID, Refused: true, HTTPStatus: 429}
		h.must(refusal)
		h.advance(30 * time.Second)
		r := updateRetry{harness: h, delivery: delivery, assigned: assigned, answered: answered, refusal: refusal,
			answeredSend: first}
		retry := r.endRound()
		if p := r.claim().Pending; p == nil || p.UpdateRetryRevision == nil {
			t.Fatalf("control: the carried 429 left %+v; want the retry marked", p)
		}
		forward, frames := shim.DaemonFrame(shimwire.Prompt{ID: retry, DeliveryID: delivery.ID})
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
			t.Fatalf("control: the shim forwarded the retry %t and replayed %d results; want the lost turn's result under %s", forward, replayed, retry)
		}
		r.wantNoCompletion()
	})
	t.Run("the shim answers the marked retry's send with the lost turn's result after a daemon start", func(t *testing.T) {
		delivery := askedDelivery
		delivery.PhaseAssignment, delivery.PhaseAssignmentEntry = true, delivery.Entry
		delivery.PlanTask = "repair"
		c := fixture(StateReady)
		c.Pending = nil
		c.SessionRun.Backend = runtime.BackendCodex
		h := newHarnessOf(t, c)
		h.conns.Register(h.token, h.conn)
		h.conn.FailPrompt(unansweredFrame)
		h.must(delivery)
		h.conn.FailPrompt(nil)
		first := h.wantPrompts(1)[0].SendID
		var shim shimwire.Dedupe
		if forward, _ := shim.DaemonFrame(shimwire.Prompt{ID: first, DeliveryID: delivery.ID}); !forward {
			t.Fatal("control: the shim did not forward the assignment's first send")
		}
		shim.AgentFrame(shimwire.Response{ID: first, Command: shimwire.TypePrompt, Success: true})
		shim.AgentFrame(shimwire.AgentStart{DeliveryID: delivery.ID})
		shim.AgentFrame(shimwire.AgentEnd{})
		shim.AgentFrame(shimwire.PromptResult{ID: first, AgentInvoked: true, Status: "completed", TurnSequence: 1})
		asked, err := h.m.AskTask(h.ctx, h.claim(), delivery.Generation, delivery.Phase, nil)
		if err != nil || asked.DeliveryID != delivery.ID {
			t.Fatalf("AskTask = %+v, %v; want %s", asked, err, delivery.ID)
		}
		h.must(StreamTurnStart{Claim: h.token})
		if err := h.m.AskCarried(h.ctx, h.claim(), delivery.ID); err != nil {
			t.Fatal(err)
		}
		assigned := h.store.load(h.token)
		h.openUpdate(testRound, testReasons)
		h.signalUpdate("c0ffee")
		answered := h.store.load(h.token)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
			Unprompted: true, Carried: delivery.ID, Refused: true, HTTPStatus: 429}
		h.must(refusal)
		h.advance(30 * time.Second)
		r := updateRetry{harness: h, delivery: delivery, assigned: assigned, answered: answered, refusal: refusal,
			answeredSend: first}
		retry := r.endRound()
		r.restart()
		if p := r.claim().Pending; p == nil || p.UpdateRetryRevision == nil {
			t.Fatalf("control: the carried 429 left %+v; want the retry marked", p)
		}
		forward, frames := shim.DaemonFrame(shimwire.Prompt{ID: retry, DeliveryID: delivery.ID})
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
			t.Fatalf("control: the shim forwarded the retry %t and replayed %d results; want the lost turn's result under %s", forward, replayed, retry)
		}
		r.wantNoCompletion()
	})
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
	t.Run("the shim answers the retry's own send with the pre-update turn's completed result", func(t *testing.T) {
		delivery := askedDelivery
		delivery.PhaseAssignment, delivery.PhaseAssignmentEntry = true, delivery.Entry
		delivery.PlanTask = "repair"
		c := fixture(StateReady)
		c.Pending = nil
		c.SessionRun.Backend = runtime.BackendCodex
		h := newHarnessOf(t, c)
		h.conns.Register(h.token, h.conn)
		h.conn.FailPrompt(unansweredFrame)
		h.must(delivery)
		h.conn.FailPrompt(nil)
		first := h.wantPrompts(1)[0].SendID
		var shim shimwire.Dedupe
		if forward, _ := shim.DaemonFrame(shimwire.Prompt{ID: first, DeliveryID: delivery.ID}); !forward {
			t.Fatal("control: the shim did not forward the assignment's first send")
		}
		shim.AgentFrame(shimwire.Response{ID: first, Command: shimwire.TypePrompt, Success: true})
		shim.AgentFrame(shimwire.AgentStart{DeliveryID: delivery.ID})
		h.mustQuiet(StreamTurnStart{Claim: h.token})
		assigned := h.store.load(h.token)
		h.openUpdate(testRound, testReasons)
		h.signalUpdate("c0ffee")
		answered := h.store.load(h.token)
		shim.AgentFrame(shimwire.AgentEnd{})
		shim.AgentFrame(shimwire.PromptResult{ID: first, AgentInvoked: true, Status: "completed", TurnSequence: 1})
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		h.advance(testRPC)
		h.must(PodUpdateEnded{Claim: h.token, Round: testRound})
		h.observe(runtime.Alive)
		h.m.Wait()
		sent := h.prompts()
		retry := sent[len(sent)-1].SendID
		if len(sent) < 2 || retry == first {
			t.Fatalf("control: the task was sent %+v; want it sent again under a send of its own", sent)
		}
		r := updateRetry{harness: h, delivery: delivery, assigned: assigned, answered: answered, answeredSend: first}
		forward, frames := shim.DaemonFrame(shimwire.Prompt{ID: retry, DeliveryID: delivery.ID})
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
			t.Fatalf("control: the shim forwarded the retry %t and replayed %d results; want the first send's result under %s", forward, replayed, retry)
		}
		r.wantNoCompletion()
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
		after := r.claim().Pending.UpdateRetryAfter
		r.askedAndCarried()
		retry := r.refusedAgain(2)
		if got := r.claim().Pending.UpdateRetryAfter; got != after {
			t.Fatalf("a second refusal at the same revision moved the turn the retry stands after from %+v to %+v; want it kept, so a turn of that revision still completes the work",
				after, got)
		}
		r.turn()
		r.completed(retry, 13)
		r.wantCompletion(r.answered.WorkRevision)
	})
	t.Run("a refused write of the retry's send", func(t *testing.T) {
		r := updateRetryHeld(t)
		if err := r.m.ReleaseAnswered(r.ctx, "project-release:before-the-send"); err != nil {
			t.Fatal(err)
		}
		if c := r.store.load(r.token); c.WorkRevision != r.answered.WorkRevision+1 {
			t.Fatalf("control: the release answer left revision %d; want %d", c.WorkRevision, r.answered.WorkRevision+1)
		}
		r.store.fail("PutDelivery", errBoom)
		_ = r.handle(PodUpdateEnded{Claim: r.token, Round: testRound})
		r.wantPrompts(1)
		if p := r.claim().Pending; p == nil || p.PhaseAssignmentRevision != r.assigned.WorkRevision ||
			p.UpdateRetryRevision == nil || *p.UpdateRetryRevision != r.answered.WorkRevision {
			t.Fatalf("after the refused write of its send the retry holds %+v; want both of its stored revisions, %d and %d",
				p, r.answered.WorkRevision, r.assigned.WorkRevision)
		}
		r.store.fail("PutDelivery", nil)
		r.askedAndCarried()
		retry := r.refusedAgain(1)
		r.turn()
		r.completed(retry, 13)
		r.wantCompletion(r.answered.WorkRevision + 1)
	})
	t.Run("the retry sent again in the launch after a replacement", func(t *testing.T) {
		r := updateRetryHeld(t)
		first := r.endRound()
		before := r.generation()
		r.observe(runtime.Gone)
		r.relaunched()
		r.m.Wait()
		sent := r.prompts()
		last := sent[len(sent)-1]
		if r.generation() == before || last.DeliveryID != r.delivery.ID || last.SendID == first {
			t.Fatalf("control: generation %d (was %d) and last prompt %+v; want the retry sent again in a new launch",
				r.generation(), before, last)
		}
		r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
		r.mustQuiet(StreamTurnEnd{Claim: r.token})
		r.must(StreamPromptResult{Claim: r.token, Generation: r.generation(), DeliveryID: r.delivery.ID,
			SendID: last.SendID, TurnSequence: 1, AgentInvoked: true, Status: "completed"})
		r.wantCompletion(r.claim().WorkRevision)
	})
}

func updateRetryHeldBeforeTurnEnd(t *testing.T) updateRetry {
	t.Helper()
	h, delivery, assigned, answered := carriedAssignmentAnswered(t)
	refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: delivery.ID, Refused: true, HTTPStatus: 429}
	h.must(refusal)
	if p := h.store.load(h.token).Pending; p == nil || p.ID != delivery.ID || !p.ConfirmedAt.IsZero() || p.ProviderErrorRetries != 1 {
		t.Fatalf("the timely carried 429 before the turn's end stored %+v; want %s taken back for one retry", p, delivery.ID)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if p := h.store.load(h.token).Pending; p == nil || p.ID != delivery.ID {
		t.Fatalf("the end of the turn the daemon took the task back from stored %+v; want %s kept for its retry", p, delivery.ID)
	}
	h.advance(30 * time.Second)
	return updateRetry{harness: h, delivery: delivery, assigned: assigned, answered: answered, refusal: refusal,
		answeredSend: h.wantPrompts(1)[0].SendID}
}

// TestACodexUpdateRetryStandsAtTheAnswersRevisionInEitherOrder takes the carried assignment back in
// both orders the worker's two channels can take, since the turn's end travels on the shim's
// stream and the provider's refusal over HTTP: in each the retry stands at the answer's revision,
// the send of the turn the answer invalidated cannot settle it, and its own send completes it.
func TestACodexUpdateRetryStandsAtTheAnswersRevisionInEitherOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		held func(*testing.T) updateRetry
	}{
		{"the refusal before the turn's end", updateRetryHeldBeforeTurnEnd},
		{"the refusal after the turn's end", updateRetryHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.held(t)
			p := r.claim().Pending
			if p == nil || p.UpdateRetryRevision == nil || *p.UpdateRetryRevision != r.answered.WorkRevision ||
				p.PhaseAssignmentRevision != r.assigned.WorkRevision {
				t.Fatalf("the taken-back assignment holds %+v; want its retry marked at revision %d over assignment revision %d",
					p, r.answered.WorkRevision, r.assigned.WorkRevision)
			}
			retry := r.endRound()
			r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
			r.completed(r.answeredSend, 1)
			if c := r.wantNoCompletion(); c.Pending == nil || c.Pending.Ran {
				t.Fatalf("the send of the turn the update answer invalidated settled the retry: %+v", c.Pending)
			}
			r.mustQuiet(StreamTurnEnd{Claim: r.token})
			r.completed(retry, 3)
			r.wantCompletion(r.answered.WorkRevision)
		})
	}
}

func promptedAssignmentRefused(t *testing.T, backend runtime.Backend, round, release string) updateRetry {
	t.Helper()
	delivery := askedDelivery
	delivery.PhaseAssignment, delivery.PhaseAssignmentEntry = true, delivery.Entry
	delivery.PlanTask = "repair"
	c := fixture(StateReady)
	c.Pending = nil
	c.SessionRun.Backend = backend
	h := newHarnessOf(t, c)
	h.conns.Register(h.token, h.conn)
	h.must(delivery)
	first := h.wantPrompts(1)[0].SendID
	h.advance(testRPC)
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: delivery.ID})
	assigned := h.store.load(h.token)
	if p := assigned.Pending; p == nil || !p.PhaseAssignment || p.PhaseAssignmentRevision != assigned.WorkRevision || assigned.WorkRevision == 0 {
		t.Fatalf("the prompted assignment stored claim revision %d and delivery %+v; want the assignment at that revision", assigned.WorkRevision, p)
	}
	if round != "" {
		h.openUpdate(round, testReasons)
		h.signalUpdate("c0ffee")
	}
	if release != "" {
		if err := h.m.ReleaseAnswered(h.ctx, release); err != nil {
			t.Fatal(err)
		}
		if c := h.store.load(h.token); c.WorkRevision != assigned.WorkRevision+1 {
			t.Fatalf("control: the release answer left revision %d; want %d", c.WorkRevision, assigned.WorkRevision+1)
		}
	}
	answered := h.store.load(h.token)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, Generation: h.generation(), DeliveryID: delivery.ID, SendID: first,
		TurnSequence: 1, AgentInvoked: true, Status: "error", Error: "429 Too Many Requests", HTTPStatus: 429})
	if p := h.store.load(h.token).Pending; p == nil || p.ID != delivery.ID || p.ProviderErrorRetries != 1 {
		t.Fatalf("the prompt's 429 stored %+v; want %s kept for one retry", p, delivery.ID)
	}
	return updateRetry{harness: h, delivery: delivery, assigned: assigned, answered: answered, answeredSend: first}
}

func TestACodexPromptedTurnRefusedAfterTheUpdateAnswerRetriesAtTheNewRevision(t *testing.T) {
	r := promptedAssignmentRefused(t, runtime.BackendCodex, testRound, "")
	p := r.claim().Pending
	if p == nil || p.UpdateRetryRevision == nil || *p.UpdateRetryRevision != r.answered.WorkRevision ||
		p.PhaseAssignmentRevision != r.assigned.WorkRevision {
		t.Fatalf("the kept assignment holds %+v; want its retry marked at revision %d over assignment revision %d",
			p, r.answered.WorkRevision, r.assigned.WorkRevision)
	}
	r.advance(30 * time.Second)
	retry := r.endRound()
	r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
	r.completed(r.answeredSend, 1)
	if c := r.wantNoCompletion(); c.Pending == nil || c.Pending.Ran {
		t.Fatalf("the send of the prompted turn the update answer invalidated settled the retry: %+v", c.Pending)
	}
	r.mustQuiet(StreamTurnEnd{Claim: r.token})
	r.completed(retry, 2)
	r.wantCompletion(r.answered.WorkRevision)
}

func TestACodexPromptedTurnRefusedWithNoUpdateKeepsItsOwnRevision(t *testing.T) {
	r := promptedAssignmentRefused(t, runtime.BackendCodex, "", "")
	p := r.claim().Pending
	if p == nil || p.UpdateRetryRevision != nil || p.PhaseAssignmentRevision != r.assigned.WorkRevision {
		t.Fatalf("a refusal with no update answer holds %+v; want no retry mark and assignment revision %d",
			p, r.assigned.WorkRevision)
	}
	if err := r.fireNow(TimerPromptRetry); err != nil {
		t.Fatalf("the ladder's timer: %v", err)
	}
	r.m.Wait()
	retry := r.wantPrompts(2)[1].SendID
	if retry == "" || retry == r.answeredSend {
		t.Fatalf("the retry went out under %q; want a send of its own", retry)
	}
	r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
	r.mustQuiet(StreamTurnEnd{Claim: r.token})
	r.completed(r.answeredSend, 1)
	r.wantCompletion(r.assigned.WorkRevision)
}

// TestARestartAfterTheUpdateAnswerLeavesTheCarriedRetryToTheWorkflow pins what a daemon start
// between the update answer and the retry's send does, at either side of the carried turn's end.
// The ask's marks live in the machine, which a start builds afresh, so the timely carried refusal
// finds no ask of its own to take the task back from. The task is not lost: the workflow gives the
// assignment again at the next ready. This daemon keeps no record of a carried ask across a start.
func TestARestartAfterTheUpdateAnswerLeavesTheCarriedRetryToTheWorkflow(t *testing.T) {
	for _, beforeEnd := range []bool{true, false} {
		name := "the restart after the turn's end"
		if beforeEnd {
			name = "the restart before the turn's end"
		}
		t.Run(name, func(t *testing.T) {
			h, delivery, assigned, answered := carriedAssignmentAnswered(t)
			if !beforeEnd {
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
			}
			h.restart()
			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
				Unprompted: true, Carried: delivery.ID, Refused: true, HTTPStatus: 429}
			h.must(refusal)
			h.must(refusal)
			c := h.store.load(h.token)
			if c.WorkRevision != answered.WorkRevision || c.CompletedPhase.Session != "" || h.armed(TimerPromptRetry) {
				t.Fatalf("after the restart the timely carried 429 left revision %d, completion %+v and a retry armed %t; want the answer's revision, no completion and no retry",
					c.WorkRevision, c.CompletedPhase, h.armed(TimerPromptRetry))
			}
			if !beforeEnd {
				if c.Pending != nil {
					t.Fatalf("after the restart the 429 of the ended turn restored %+v; want nothing restored", c.Pending)
				}
				return
			}
			if p := c.Pending; p == nil || p.ID != delivery.ID || p.UpdateRetryRevision != nil ||
				p.PhaseAssignmentRevision != assigned.WorkRevision || p.ProviderErrorRetries != 0 {
				t.Fatalf("after the restart the 429 in the turn left %+v; want %s held as it stood, with no retry mark and no backoff",
					p, delivery.ID)
			}
		})
	}
}

func TestAPromptedTurnRefusedAfterAnotherInvalidationKeepsItsOwnRevision(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend runtime.Backend
		round   string
		release string
	}{
		{"an invalidation that is no update answer", runtime.BackendCodex, "", "project-release:fixture"},
		{"an update answer of a Claude Code session", runtime.BackendClaude, testRound, ""},
		{"an update answer of an Oh My Pi session", runtime.BackendOmp, testRound, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := promptedAssignmentRefused(t, tc.backend, tc.round, tc.release)
			p := r.claim().Pending
			if p == nil || p.UpdateRetryRevision != nil || p.PhaseAssignmentRevision != r.assigned.WorkRevision {
				t.Fatalf("the kept assignment holds %+v; want no retry mark and its own revision %d", p, r.assigned.WorkRevision)
			}
			if tc.round != "" {
				r.advance(30 * time.Second)
				r.must(PodUpdateEnded{Claim: r.token, Round: tc.round})
			} else if err := r.fireNow(TimerPromptRetry); err != nil {
				t.Fatalf("the ladder's timer: %v", err)
			}
			r.m.Wait()
			sent := r.prompts()
			retry := sent[len(sent)-1]
			if len(sent) != 2 || retry.DeliveryID != r.delivery.ID {
				t.Fatalf("the task went out as %+v; want one retry of %s", sent, r.delivery.ID)
			}
			if p := r.claim().Pending; p == nil || p.UpdateRetryRevision != nil || p.PhaseAssignmentRevision != r.assigned.WorkRevision {
				t.Fatalf("the retry's send left %+v; want its own revision %d, which the invalidation outdates", p, r.assigned.WorkRevision)
			}
			r.must(StreamTurnStart{Claim: r.token, DeliveryID: r.delivery.ID})
			r.mustQuiet(StreamTurnEnd{Claim: r.token})
			r.must(StreamPromptResult{Claim: r.token, Generation: r.generation(), DeliveryID: r.delivery.ID,
				SendID: retry.SendID, TurnSequence: 2, AgentInvoked: true, Status: "completed"})
			if c := r.wantNoCompletion(); c.Pending != nil {
				t.Fatalf("the retry's turn left %+v; want it retired, with the work the invalidation outdated uncompleted", c.Pending)
			}
		})
	}
}

// TestACodexCarriedRetryIsNotMarkedWhenAnotherInvalidationCameFirst keeps a carried assignment that
// a project release already outdated out of the retry the next update answer would otherwise stand
// for: the answer ends what its own turn may complete, and it cannot undo the release's word on the
// work. The retired take-back refuses such a carry through its ask's revision; the pending one and
// the daemon's own prompt refuse it here.
func TestACodexCarriedRetryIsNotMarkedWhenAnotherInvalidationCameFirst(t *testing.T) {
	for _, beforeEnd := range []bool{true, false} {
		name := "the refusal after the turn's end"
		if beforeEnd {
			name = "the refusal before the turn's end"
		}
		t.Run(name, func(t *testing.T) {
			delivery := askedDelivery
			delivery.PhaseAssignment, delivery.PhaseAssignmentEntry = true, delivery.Entry
			delivery.PlanTask = "repair"
			h := startCarriedTask(t, runtime.BackendCodex, delivery)
			assigned := h.store.load(h.token)
			if err := h.m.ReleaseAnswered(h.ctx, "project-release:fixture"); err != nil {
				t.Fatal(err)
			}
			h.openUpdate(testRound, testReasons)
			h.signalUpdate("c0ffee")
			if c := h.store.load(h.token); c.WorkRevision != assigned.WorkRevision+2 {
				t.Fatalf("control: the release and the answer left revision %d; want %d", c.WorkRevision, assigned.WorkRevision+2)
			}
			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
				Unprompted: true, Carried: delivery.ID, Refused: true, HTTPStatus: 429}
			if beforeEnd {
				h.must(refusal)
			}
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			if !beforeEnd {
				h.must(refusal)
			}
			if p := h.store.load(h.token).Pending; p != nil && p.UpdateRetryRevision != nil {
				t.Fatalf("the answer marked a carry the release had already outdated: %+v", p)
			}
			h.advance(30 * time.Second)
			h.must(PodUpdateEnded{Claim: h.token, Round: testRound})
			h.observe(runtime.Alive)
			h.m.Wait()
			sent := h.prompts()
			if len(sent) > 1 {
				last := sent[len(sent)-1]
				h.must(StreamTurnStart{Claim: h.token, DeliveryID: delivery.ID})
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				h.must(StreamPromptResult{Claim: h.token, Generation: h.generation(), DeliveryID: delivery.ID,
					SendID: last.SendID, TurnSequence: 3, AgentInvoked: true, Status: "completed"})
			}
			if c := h.store.load(h.token); c.CompletedPhase.Session != "" {
				t.Fatalf("the work the release outdated was recorded complete: %+v", c.CompletedPhase)
			}
		})
	}
}

// TestACodexCarriedRetryStandsThroughASecondRoundsAnswer keeps a carry eligible while every
// invalidation its work stands behind is an answer of a round of its own turn. It stands for the
// route a replacement takes: a worker replaced with its work intact moves no revision, so the new
// pod's round is another round whose answer meets the carry with the first answer's record. That
// route needs a replacement this fixture cannot make, so the two rounds here are a plugin round,
// which replaces no pod, and then the pod round.
func TestACodexCarriedRetryStandsThroughASecondRoundsAnswer(t *testing.T) {
	delivery := askedDelivery
	delivery.PhaseAssignment, delivery.PhaseAssignmentEntry = true, delivery.Entry
	delivery.PlanTask = "repair"
	h := startCarriedTask(t, runtime.BackendCodex, delivery)
	assigned := h.store.load(h.token)
	plugin := PluginRoundPrefix + "24"
	h.openUpdate(plugin, testReasons)
	h.signalUpdate("c0ffee")
	if first := h.store.load(h.token); first.WorkRevision != assigned.WorkRevision+1 {
		t.Fatalf("control: the first round's answer left revision %d; want %d", first.WorkRevision, assigned.WorkRevision+1)
	}
	h.must(PodUpdateEnded{Claim: h.token, Round: plugin})
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("deadbee")
	answered := h.store.load(h.token)
	if answered.WorkRevision != assigned.WorkRevision+2 || answered.Pending == nil ||
		answered.Pending.PhaseAssignmentRevision != assigned.WorkRevision {
		t.Fatalf("control: the second round's answer left revision %d and delivery %+v; want two invalidations over assignment revision %d",
			answered.WorkRevision, answered.Pending, assigned.WorkRevision)
	}
	refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
		Unprompted: true, Carried: delivery.ID, Refused: true, HTTPStatus: 429}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.must(refusal)
	p := h.store.load(h.token).Pending
	if p == nil || p.UpdateRetryRevision == nil || *p.UpdateRetryRevision != answered.WorkRevision ||
		p.UpdateRetryAfter != (RetryAfterTurn{Generation: h.generation(), Sequence: refusal.Sequence}) {
		t.Fatalf("after the two answers the carried 429 left %+v; want its retry marked at revision %d, standing after turn %d",
			p, answered.WorkRevision, refusal.Sequence)
	}
	h.advance(30 * time.Second)
	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})
	h.observe(runtime.Alive)
	h.m.Wait()
	sent := h.prompts()
	retry := sent[len(sent)-1]
	if len(sent) != 2 || retry.DeliveryID != delivery.ID {
		t.Fatalf("the retry went out as %+v; want one send of %s", sent, delivery.ID)
	}
	h.must(StreamTurnStart{Claim: h.token, DeliveryID: delivery.ID})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, Generation: h.generation(), DeliveryID: delivery.ID,
		SendID: retry.SendID, TurnSequence: 3, AgentInvoked: true, Status: "completed"})
	c := h.store.load(h.token)
	if c.Pending != nil || !c.CompletedPhase.Matches(c.Session, delivery.Generation, phase.Implementing, "repair", 2, answered.WorkRevision) {
		t.Fatalf("the retry's own turn left delivery %+v and completion %+v; want completion at revision %d",
			c.Pending, c.CompletedPhase, answered.WorkRevision)
	}
}

// TestACodexCarriedRetryStandsThroughARepeatedAnswerOfItsRound keeps the retry of a carry whose
// round is answered again while it is open. A round is its pod's, so a second answer of the same
// worker names the same round and the same work invalidation, which the claim has already taken.
func TestACodexCarriedRetryStandsThroughARepeatedAnswerOfItsRound(t *testing.T) {
	for _, beforeEnd := range []bool{true, false} {
		name := "the refusal after the turn's end"
		if beforeEnd {
			name = "the refusal before the turn's end"
		}
		t.Run(name, func(t *testing.T) {
			h, delivery, assigned, answered := carriedAssignmentAnswered(t)
			h.signalUpdate("deadbee")
			again := h.store.load(h.token)
			if again.WorkRevision != answered.WorkRevision || again.UpdateRound != answered.UpdateRound ||
				again.Pending == nil || again.Pending.PhaseAssignmentRevision != assigned.WorkRevision {
				t.Fatalf("the repeated answer of round %s left revision %d and delivery %+v; want the one invalidation the first answer made",
					again.UpdateRound, again.WorkRevision, again.Pending)
			}
			refusal := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 2,
				Unprompted: true, Carried: delivery.ID, Refused: true, HTTPStatus: 429}
			if beforeEnd {
				h.must(refusal)
			}
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			if !beforeEnd {
				h.must(refusal)
			}
			p := h.store.load(h.token).Pending
			if p == nil || p.UpdateRetryRevision == nil || *p.UpdateRetryRevision != answered.WorkRevision ||
				p.UpdateRetryAfter != (RetryAfterTurn{Generation: h.generation(), Sequence: refusal.Sequence}) {
				t.Fatalf("after the repeated answer the carried 429 left %+v; want its retry marked at revision %d, standing after turn %d",
					p, answered.WorkRevision, refusal.Sequence)
			}
			h.advance(30 * time.Second)
			h.must(PodUpdateEnded{Claim: h.token, Round: testRound})
			h.observe(runtime.Alive)
			h.m.Wait()
			sent := h.prompts()
			retry := sent[len(sent)-1]
			if len(sent) != 2 || retry.DeliveryID != delivery.ID {
				t.Fatalf("the retry went out as %+v; want one send of %s", sent, delivery.ID)
			}
			h.must(StreamTurnStart{Claim: h.token, DeliveryID: delivery.ID})
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.must(StreamPromptResult{Claim: h.token, Generation: h.generation(), DeliveryID: delivery.ID,
				SendID: retry.SendID, TurnSequence: 3, AgentInvoked: true, Status: "completed"})
			c := h.store.load(h.token)
			if c.Pending != nil || !c.CompletedPhase.Matches(c.Session, delivery.Generation, phase.Implementing, "repair", 2, answered.WorkRevision) {
				t.Fatalf("the retry's own turn left delivery %+v and completion %+v; want completion at revision %d",
					c.Pending, c.CompletedPhase, answered.WorkRevision)
			}
		})
	}
}
