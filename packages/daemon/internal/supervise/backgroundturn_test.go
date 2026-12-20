package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Oh My Pi's agent_start can land before the answer to the prompt that caused it, so the
// acknowledgement arrives in a turn that has already confirmed the delivery. The prompt is still
// outstanding then (ackedInTurn), and the turns that follow are still only its own once its
// result says so: without that, the ordering alone would decide whether a role's background
// result could take its task.
func TestAnAcknowledgementThatLandsInsideItsOwnTurnStillAwaitsItsResult(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the send", gated.entered)

	// The turn's start beats the prompt's answer, and confirms the delivery; the answer follows.
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	gated.release <- struct{}{}
	h.m.Wait()
	p := h.pending()
	if p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the turn that started first to have confirmed it", p)
	}

	// A turn ends — the role's own background result's, for all the daemon knows — and the task
	// is not retired on it.
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	if h.claim().Pending == nil {
		t.Fatal("an agent_end its prompt's result had not followed retired the task")
	}
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: p.ID, AgentInvoked: true})
	if got := h.claim().Pending; got != nil {
		t.Fatalf("pending %+v after the prompt's result, want it retired", *got)
	}
}

// Background work is on for every role, so Oh My Pi wakes a settled session with its own
// background result and starts a turn the daemon never prompted. That turn's agent_start carries
// no delivery id — Oh My Pi's own never does — and its agent_end names no prompt either, so both
// look exactly like the turn the daemon's task is waiting for. Only the prompt's own result says
// which turn was the prompt's (omp://rpc.md: agent_end "carries no prompt identity, so correlate
// prompts through `prompt_result`"), and it arrives on the heels of that turn's agent_end.
//
// The two orders the daemon can see this in are the two cases here, and they are not the same
// question. Before the send, the turn is simply the claim working: the task waits for the turn's
// end, which sends it. After the prompt was acknowledged, the daemon is waiting for *its* task's
// turn, and the background result's is the one that starts; the task's own turn is the one after
// it, because Oh My Pi's follow-up queue dequeues one delivery group per drain (omp://rpc.md,
// "Mode semantics"). Either way the role is prompted exactly once, works the task in a turn that
// serves its run and its entry, and the task is retired only when its prompt's work is over.
func TestABackgroundResultsTurnIsNotTheTasksTurn(t *testing.T) {
	for _, tc := range []struct {
		name string
		// start brings the claim to the moment the background result's turn begins, and answers
		// how many prompts the role has had by then.
		start func(h *harness) int
	}{
		{name: "before the daemon sends the task", start: func(h *harness) int {
			h.conns.Remove(h.token)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
			h.wantPrompts(0)
			h.conns.Register(h.token, h.conn)
			return 0
		}},
		{name: "after the task's prompt was acknowledged", start: func(h *harness) int {
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
			h.wantPrompts(1)
			if p := h.pending(); p.DeliveredAt.IsZero() {
				t.Fatalf("pending %+v, want the prompt acknowledged", p)
			}
			return 1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			prompted := tc.start(h)

			// The background result's turn: an agent_start the daemon did not prompt, and an
			// agent_end with no prompt_result behind it (mustQuiet).
			h.mustQuiet(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			h.wantState(StateIdle)

			if h.claim().Pending == nil {
				t.Fatal("the background result's turn took the task: the claim holds none, and the role is never prompted for it again")
			}
			// Whichever order it came in, the task has now been prompted exactly once: the send
			// before the turn, or the one the turn's end made.
			sent := h.wantPrompts(1)[0]
			if sent.Message != "implement the plan" {
				t.Fatalf("the prompt is %+v, want the task", sent)
			}
			if prompted == 0 && h.pending().DeliveredAt.IsZero() {
				t.Fatal("the turn's end sent the task but the claim does not hold it as delivered")
			}

			// The task's own turn, the one after the background result's.
			h.must(StreamTurnStart{Claim: testToken})
			if got := h.claim().ServingRun(); got != 7 {
				t.Fatalf("during the task's turn the claim serves run %d, want the task's 7", got)
			}
			if got := h.claim().ServingEntry(); got != 1 {
				t.Fatalf("during the task's turn the claim serves entry %d, want the task's 1", got)
			}
			delivery := h.pending().ID
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			if p := h.claim().Pending; p == nil {
				t.Fatal("the task retired at an agent_end its prompt's result had not followed")
			}

			// Oh My Pi says the prompt's work is over: that turn was its own, and the task's life
			// ends with it.
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: delivery, AgentInvoked: true})

			if p := h.claim().Pending; p != nil {
				t.Fatalf("pending %+v after the task's prompt ended, want it retired", *p)
			}
			if stored := h.store.load(testToken); stored.ServingGeneration != 7 || stored.ServedEntry != 1 {
				t.Fatalf("the stored claim serves run %d entry %d, want 7 and 1",
					stored.ServingGeneration, stored.ServedEntry)
			}
			if _, ok := h.store.delivery(testToken); ok {
				t.Error("the store still holds the delivery whose prompt ended")
			}
			// The role was prompted for this task exactly once, whichever order it came in.
			h.wantPrompts(1)
		})
	}
}

// The ordinary turn, with no background work in it: the task's own turn ends and its result
// follows it, as Oh My Pi writes the two (the harness's own turn end carries the result,
// resultAfterTurn), and the delivery retires once. The result is what retires it, so a result
// that beats its turn's end — the two are milliseconds apart on one stream — retires it just the
// same, from the end that follows.
func TestATasksTurnRetiresItOnceWhicheverOfItsEndAndItsResultComesFirst(t *testing.T) {
	for _, tc := range []struct {
		name string
		// finish ends the task's turn and its prompt, in this case's order.
		finish func(h *harness, delivery string)
	}{
		{name: "the turn ends, then its result", finish: func(h *harness, _ string) {
			h.must(StreamTurnEnd{Claim: testToken})
		}},
		{name: "the result comes first", finish: func(h *harness, delivery string) {
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: delivery, AgentInvoked: true})
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
			h.must(StreamTurnStart{Claim: testToken})
			if h.pending().ConfirmedAt.IsZero() {
				t.Fatal("the task's own turn did not confirm it")
			}

			tc.finish(h, h.pending().ID)

			h.wantState(StateIdle)
			if p := h.claim().Pending; p != nil {
				t.Fatalf("pending %+v, want the task retired", *p)
			}
			if stored := h.store.load(testToken); stored.ServingGeneration != 7 {
				t.Fatalf("the stored claim serves run %d, want 7", stored.ServingGeneration)
			}
			h.wantPrompts(1)
			h.wantBudgets(Budgets{})
		})
	}
}

// A prompt Oh My Pi took and ran no turn for at all is the definitive form of what the wait for
// the turn otherwise only times out on: the task goes back to waiting, keeping its read mark,
// and the prompt is charged like any other that came to nothing.
func TestAPromptThatRanNoTurnIsChargedWhenItsResultSaysSo(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7})
	first := h.wantPrompts(1)[0].DeliveryID

	h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: false, Error: "the command ran locally",
		Outcome: runtime.OutcomeNoTurnRun})

	h.wantBudgets(Budgets{PromptFailures: 1})
	p := h.pending()
	if p.ID == first {
		t.Fatal("the task kept the id of the prompt that ran no turn; a retry under it is an echo the shim answers")
	}
	if p.DeliveredAt.IsZero() {
		t.Error("the task lost its read mark: the agent took the prompt, so it may have read it")
	}
	if _, awaiting := h.m.timers[TimerTurn]; awaiting {
		t.Error("the wait for a turn that will never start is still armed")
	}
}

// An abort can end a prompt's work at two points, and Oh My Pi's result tells them apart. One
// that dropped the prompt before its admission — while it waited behind a run the agent started
// itself — reports `agentInvoked: false, status: "aborted"`, which the stream mints as
// OutcomePromptAborted: the agent never read the task and refused nothing, so the task goes back
// unread, charged nothing, under a new id, and the next sweep sends it again. Where the wait for
// that prompt's turn had already run out, that wait's charge stands and the result takes back only
// the read mark the wait kept. One that stopped the prompt's own turn reports `agentInvoked: true`
// and mints no outcome: the agent read and worked the task, so its result retires it, as every
// turn that ran does.
func TestAResultAnAbortEndedKeepsATaskItDroppedBeforeItsAdmissionAndRetiresOneWhoseTurnRan(t *testing.T) {
	t.Run("dropped before its admission", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7})
		first := h.wantPrompts(1)[0].DeliveryID

		h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: false, Outcome: runtime.OutcomePromptAborted})

		h.wantBudgets(Budgets{})
		p := h.pending()
		switch {
		case p.ID == first:
			t.Fatal("the task kept the id of the dropped prompt; a retry under it is an echo the shim answers")
		case !p.DeliveredAt.IsZero():
			t.Error("the task kept its read mark: the abort dropped the prompt before the agent read it")
		case !p.ConfirmedAt.IsZero():
			t.Error("the task is confirmed: no turn ran it")
		}
		if _, awaiting := h.m.timers[TimerTurn]; awaiting {
			t.Error("the wait for a turn that will never start is still armed")
		}

		h.observe(runtime.Alive) // the sweep sends it again
		if sent := h.wantPrompts(2)[1]; sent.DeliveryID != h.pending().ID || sent.Message != "implement the plan" {
			t.Fatalf("sent %+v, want the task again under its pending id %s", sent, h.pending().ID)
		}
		h.wantBudgets(Budgets{})
	})
	t.Run("dropped before its admission, after its wait ran out", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7})
		first := h.wantPrompts(1)[0].DeliveryID
		h.advance(testRPC) // the wait for its turn runs out, charged, and the task keeps its read mark
		h.wantBudgets(Budgets{PromptFailures: 1})

		h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: false, Outcome: runtime.OutcomePromptAborted})

		h.wantBudgets(Budgets{PromptFailures: 1})
		if p := h.pending(); p.ID == first || !p.DeliveredAt.IsZero() {
			t.Fatalf("pending %+v, want the task under a new id with its read mark gone: the abort dropped the prompt before the agent read it", p)
		}
	})
	t.Run("its own turn stopped", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7})
		h.must(StreamTurnStart{Claim: testToken})
		delivery := h.pending().ID
		h.mustQuiet(StreamTurnEnd{Claim: testToken})

		h.must(StreamPromptResult{Claim: testToken, DeliveryID: delivery, AgentInvoked: true})

		if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
			t.Fatalf("after the stopped turn's result: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
		}
		h.wantPrompts(1)
		h.wantBudgets(Budgets{})
	})
}

// An earlier worker image's Oh My Pi answers a prompt it acknowledged with a result that ran no
// turn and names a turn of its own, by the busy code, which the stream mints as OutcomeAgentBusy.
// That is the busy answer `refused` and `lateRefused` already read, arriving on the third path a
// prompt can fail on, and it says the agent is working rather than refusing the work.
// Charged, it drove a
// loop in production: a relaunch resumes the session, the resume starts a turn, the next task
// meets that turn, three such answers retire the claim, and the retirement launches again — a
// full session resume per cycle, five of them in three minutes on one root. The task waits
// unread, charged nothing, and the turn's end sends it.
func TestABusyResultOfAnAcknowledgedPromptIsChargedNothingAndItsTurnsEndSendsTheTask(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the catch-up", Generation: 7})

	for sent := 1; sent <= 4; sent++ {
		prompt := h.wantPrompts(base + sent)[base+sent-1]

		h.must(StreamPromptResult{Claim: testToken, DeliveryID: prompt.DeliveryID, AgentInvoked: false, Error: busyWords,
			Outcome: runtime.OutcomeAgentBusy})

		h.wantBudgets(Budgets{})
		h.wantCalls("Suspend", 0)
		h.wantCalls("Resume", 0)
		if p := h.pending(); !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after busy result %d the task is %+v, want it waiting unread and unconfirmed", sent, p)
		}
		if _, awaiting := h.m.timers[TimerTurn]; awaiting {
			t.Fatalf("after busy result %d the wait for a turn of this prompt's is still armed", sent)
		}
		h.must(StreamTurnStart{Claim: testToken}) // the turn Oh My Pi said it was already in
		if run := h.claim().ServingRun(); run != 0 {
			t.Fatalf("during that turn the claim serves run %d, want none: the agent never read the task", run)
		}
		h.mustQuiet(StreamTurnEnd{Claim: testToken}) // its end sends the task again
	}

	h.wantPrompts(base + 5)
	h.must(StreamTurnStart{Claim: testToken}) // the task's own turn
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the task's turn the claim serves run %d, want the task's 7", run)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the task's turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantBudgets(Budgets{})
	h.wantCalls("Suspend", 0)
}

// The control: an agent that answers nothing at all is still retired. Its results run no turn
// and name no turn of its own — a prompt answered locally, a provider that refused before any
// turn began — so each is charged, and the budget ends in the retirement and the relaunch it
// always did.
func TestAnAgentWhoseResultsRunNoTurnAndNameNoTurnOfItsOwnIsStillRetired(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	unresponsive := h.locator()
	h.must(RequestDeliver{Claim: testToken, Task: "the catch-up", Generation: 7})
	base := len(h.prompts()) - 1

	for sent := 1; sent <= 3; sent++ {
		prompt := h.wantPrompts(base + sent)[base+sent-1]
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: prompt.DeliveryID, AgentInvoked: false,
			Error: "No API key found for provider anthropic", Outcome: runtime.OutcomeNoTurnRun})
		if sent < 3 {
			h.wantBudgets(Budgets{PromptFailures: sent})
			h.wantCalls("Suspend", 0)
			h.observe(runtime.Alive) // the sweep re-sends it
		}
	}

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != unresponsive {
		t.Errorf("suspended %+v, want the unresponsive process", suspend.Locator)
	}
	h.wantCalls("Resume", 1)
	h.wantBudgets(Budgets{PromptRetires: 1})
	h.wantState(StateLaunching)
}

// A turn whose work ended in a provider error is still that prompt's turn: Oh My Pi reports the
// failure in the prompt_result (`status: "error"` and its error object, shimwire.PromptError).
// The task is not retired on it (dispatch://INFRA-956 R2): the work the turn was given is still
// owed, so the task goes back to waiting and the same session is prompted with it again. The
// claim used to go idle holding nothing, and only an edit of the daemon's store gave the work
// back. providererror_test.go holds the ladder, the decision and the notice at
// providerErrorRunTold; this case holds the one line of promptResulted that stopped retiring.
func TestATurnWhoseWorkEndedInAProviderErrorDoesNotRetireItsTask(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	failed := h.pending()
	if failed.ConfirmedAt.IsZero() {
		t.Fatal("the task's own turn did not confirm it")
	}

	// Oh My Pi's order: the turn's agent_end, then the result that names the prompt it ran and
	// how that work ended.
	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	h.must(StreamPromptResult{
		Claim: testToken, DeliveryID: failed.ID, AgentInvoked: true, Error: "429 Too Many Requests", HTTPStatus: 429,
	})

	h.wantState(StateIdle)
	kept := h.pending()
	switch {
	case kept.Task != "implement the plan":
		t.Fatalf("pending %+v, want the task the failed turn worked kept", kept)
	case !kept.ConfirmedAt.IsZero():
		t.Error("the kept task is still confirmed; its turn is over and the next prompt is a new one")
	case kept.ID == failed.ID:
		t.Error("the kept task kept the id of the prompt that failed; a retry under it is an echo the shim answers")
	case kept.DeliveredAt.IsZero():
		t.Error("the kept task lost its read mark: the turn ran, so the agent read it")
	}
	// The agent ran the turn and answered for it; nothing about the provider's failure is the
	// prompt's, so no budget is charged.
	h.wantBudgets(Budgets{})

	h.advance(30 * time.Second)
	if sent := h.wantPrompts(2)[1]; !strings.HasSuffix(sent.Message, "implement the plan") {
		t.Fatalf("sent %+v, want the same task again after the first step of the ladder", sent)
	}
}
