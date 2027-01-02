package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAnAcknowledgementThatLandsInsideItsOwnTurnStillAwaitsItsResult(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the send", gated.entered)

	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	p := h.pending()
	if p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the turn that started first to have confirmed it", p)
	}

	h.mustQuiet(StreamTurnEnd{Claim: testToken})
	if h.claim().Pending == nil {
		t.Fatal("an agent_end its prompt's result had not followed retired the task")
	}
	h.must(StreamPromptResult{Claim: testToken, DeliveryID: p.ID, AgentInvoked: true})
	if got := h.claim().Pending; got != nil {
		t.Fatalf("pending %+v after the prompt's result, want it retired", *got)
	}
}

func TestABackgroundResultsTurnIsNotTheTasksTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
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

			h.mustQuiet(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			h.wantState(StateIdle)

			if h.claim().Pending == nil {
				t.Fatal("the background result's turn took the task: the claim holds none, and the role is never prompted for it again")
			}
			sent := h.wantPrompts(1)[0]
			if sent.Message != "implement the plan" {
				t.Fatalf("the prompt is %+v, want the task", sent)
			}
			if prompted == 0 && h.pending().DeliveredAt.IsZero() {
				t.Fatal("the turn's end sent the task but the claim does not hold it as delivered")
			}

			h.must(StreamTurnStart{Claim: testToken})
			if got := h.claim().ServingRun(); got != 7 {
				t.Fatalf("during the task's turn the claim serves run %d, want the task's 7", got)
			}
			if got := h.claim().ServingEntry(""); got != 1 {
				t.Fatalf("during the task's turn the claim serves entry %d, want the task's 1", got)
			}
			delivery := h.pending().ID
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			if p := h.claim().Pending; p == nil {
				t.Fatal("the task retired at an agent_end its prompt's result had not followed")
			}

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
			h.wantPrompts(1)
		})
	}
}

func TestATasksTurnRetiresItOnceWhicheverOfItsEndAndItsResultComesFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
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

func TestAPromptThatRanNoTurnIsChargedNothingWhenItsResultSaysSo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7})
	first := h.wantPrompts(1)[0].DeliveryID

	h.must(StreamPromptResult{Claim: testToken, DeliveryID: first, AgentInvoked: false, Error: "the command ran locally",
		Outcome: runtime.OutcomeNoTurnRun})

	h.wantBudgets(Budgets{})
	p := h.pending()
	if p.ID != first {
		t.Fatalf("the task went back as %s, want its own id %s: one task keeps one delivery id", p.ID, first)
	}
	if p.DeliveredAt.IsZero() {
		t.Error("the task lost its read mark: the agent took the prompt, so it may have read it")
	}
	if _, awaiting := h.m.timers[TimerTurn]; awaiting {
		t.Error("the wait for a turn that will never start is still armed")
	}
}

func TestAPromptAbortedBeforeItStartedIsChargedNothingAndItsTaskIsSentAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		drop func(t *testing.T, h *harness, gated *gatedConn, dropped StreamPromptResult)
	}{
		{name: "read after the acknowledgement", drop: func(_ *testing.T, h *harness, gated *gatedConn, dropped StreamPromptResult) {
			gated.release <- struct{}{}
			h.settle(h.m)
			h.must(dropped)
			gated.release <- struct{}{}
			h.observe(runtime.Alive)
		}},
		{name: "read before the acknowledgement", drop: func(t *testing.T, h *harness, gated *gatedConn, dropped StreamPromptResult) {
			if err := h.m.Handle(h.ctx, dropped); err != nil {
				t.Fatal(err)
			}
			gated.release <- struct{}{}
			gated.release <- struct{}{}
			h.settle(h.m)
		}},
		{name: "read in the agent's own run, after the send went unanswered", drop: func(t *testing.T, h *harness, gated *gatedConn, dropped StreamPromptResult) {
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
				t.Fatal(err)
			}
			gated.FailPrompt(unansweredPrompt)
			gated.release <- struct{}{}
			h.settle(h.m)
			gated.FailPrompt(nil)
			gated.release <- struct{}{}
			h.must(dropped)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			notices := tellAnsweredNoticesOf(h)
			h.deps.Limits.PromptFailures = 1
			h.restart()
			h.reach(StateReady)
			gated := newGatedConn()
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 7}); err != nil {
				t.Fatal(err)
			}
			task := waitFor(t, "the send", gated.entered)

			tc.drop(t, h, gated, StreamPromptResult{Claim: testToken, DeliveryID: task, SendID: gated.lastSend().ID,
				Status: shimwire.PromptStatusAborted, Outcome: runtime.OutcomeNoTurnRun, Generation: h.generation()})

			if sent := gated.Prompts(); len(sent) != 2 || sent[1].DeliveryID != task || sent[1].SendID == sent[0].SendID {
				t.Fatalf("prompts = %+v, want the dropped send and a new send of %s", sent, task)
			}
			if p := h.pending(); p.ID != task || !p.ConfirmedAt.IsZero() || p.AnsweredFailures != 0 {
				t.Fatalf("pending after the abort = %+v, want the task waiting with no failed answer", p)
			}
			if told := notices.notices(); len(told) != 0 {
				t.Fatalf("notices = %q, want none", told)
			}
			h.wantBudgets(Budgets{})

			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})
			if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
				t.Fatalf("after the second send's turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

func TestAPromptAbortedInItsOwnTurnRetiresItsTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	task := h.pending().ID
	h.mustQuiet(StreamTurnEnd{Claim: testToken})

	h.must(StreamPromptResult{Claim: testToken, DeliveryID: task, AgentInvoked: true, Status: shimwire.PromptStatusAborted})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending after the abort of the task's own turn = %+v, want the task retired", p)
	}
	h.wantPrompts(1)
	h.wantBudgets(Budgets{})
}

func TestABusyResultOfAnAcknowledgedPromptIsChargedNothingAndItsTurnsEndSendsTheTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the catch-up", Generation: 7})

	for sent := 1; sent <= 4; sent++ {
		prompt := h.wantPrompts(base + sent)[base+sent-1]

		h.must(StreamPromptResult{Claim: testToken, DeliveryID: prompt.DeliveryID, AgentInvoked: false, Error: busyWords,
			Outcome: runtime.OutcomeAgentBusy})

		h.wantBudgets(Budgets{})
		h.wantCalls("Stop", 0)
		h.wantCalls("Resume", 0)
		if p := h.pending(); !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after busy result %d the task is %+v, want it waiting unread and unconfirmed", sent, p)
		}
		if _, awaiting := h.m.timers[TimerTurn]; awaiting {
			t.Fatalf("after busy result %d the wait for a turn of this prompt's is still armed", sent)
		}
		h.must(StreamTurnStart{Claim: testToken})
		if run := h.claim().ServingRun(); run != 0 {
			t.Fatalf("during that turn the claim serves run %d, want none: the agent never read the task", run)
		}
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
	}

	h.wantPrompts(base + 5)
	h.must(StreamTurnStart{Claim: testToken})
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("during the task's turn the claim serves run %d, want the task's 7", run)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the task's turn: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantBudgets(Budgets{})
	h.wantCalls("Stop", 0)
}

func TestAnAgentWhoseResultsRunNoTurnAndNameNoTurnOfItsOwnIsNotStopped(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the catch-up", Generation: 7})
	base := len(h.prompts()) - 1

	for sent := 1; sent <= 7; sent++ {
		prompt := h.wantPrompts(base + sent)[base+sent-1]
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: prompt.DeliveryID, AgentInvoked: false,
			Error: "No API key found for provider anthropic", Outcome: runtime.OutcomeNoTurnRun})
		h.wantBudgets(Budgets{})
		h.wantCalls("Stop", 0)
		h.observe(runtime.Alive)
	}

	h.wantCalls("Resume", 0)
	h.wantState(StateReady)
	if p := h.pending(); p.SendFailures != 7 {
		t.Fatalf("pending %+v, want the seven answered failures counted on the task", p)
	}
}

func TestATurnWhoseWorkEndedInAProviderErrorDoesNotRetireItsTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	failed := h.pending()
	if failed.ConfirmedAt.IsZero() {
		t.Fatal("the task's own turn did not confirm it")
	}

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
	case kept.ID != failed.ID:
		t.Errorf("the kept task went back as %s, want its own id %s: one task keeps one delivery id", kept.ID, failed.ID)
	case kept.DeliveredAt.IsZero():
		t.Error("the kept task lost its read mark: the turn ran, so the agent read it")
	}
	h.wantBudgets(Budgets{})

	h.advance(30 * time.Second)
	if sent := h.wantPrompts(2)[1]; !strings.HasSuffix(sent.Message, "implement the plan") {
		t.Fatalf("sent %+v, want the same task again after the first step of the ladder", sent)
	}
}
