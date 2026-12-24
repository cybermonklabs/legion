package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOnlyTheTurnBoundLeavesTheTaskMarkedAsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		refuse func(h *harness, delivery string)
		read   bool
	}{
		{
			name:   "no turn within the bound",
			refuse: func(h *harness, _ string) { h.advance(2 * testRPC) },
			read:   true,
		},
		{
			name: "refused in a turn of the agent's own",
			refuse: func(h *harness, delivery string) {
				h.must(StreamLateRefusal{Claim: testToken, DeliveryID: delivery, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			},
		},
		{
			name: "refused with no turn running",
			refuse: func(h *harness, delivery string) {
				h.must(StreamLateRefusal{Claim: testToken, DeliveryID: delivery, Error: "No API key found for provider anthropic",
					Outcome: runtime.OutcomePromptRefused})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			base := len(h.prompts())

			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			sent := h.wantPrompts(base + 1)[base]
			if p := h.pending(); p.DeliveredAt.IsZero() {
				t.Fatalf("pending after the acknowledgement = %+v, want it marked delivered", p)
			}

			tc.refuse(h, sent.DeliveryID)

			if p := h.pending(); p.DeliveredAt.IsZero() == tc.read {
				t.Fatalf("pending after %s = %+v, want DeliveredAt set = %t", tc.name, p, tc.read)
			}
		})
	}
}

func TestARefusalAfterTheBoundStillTakesTheTaskBackUnread(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())

	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	sent := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)
	queued := h.pending()
	if queued.DeliveredAt.IsZero() || queued.ID != sent.DeliveryID {
		t.Fatalf("pending after the bound = %+v, want it marked read under its id %s", queued, sent.DeliveryID)
	}

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: sent.DeliveryID,
		Error: "No API key found for provider anthropic"})

	after := h.pending()
	if !after.DeliveredAt.IsZero() {
		t.Fatalf("pending after the late refusal = %+v, want the delivered mark gone", after)
	}
	if after.ID != queued.ID {
		t.Fatalf("pending id = %s after the late refusal, want the id the bound queued, %s", after.ID, queued.ID)
	}
	if budgets := h.claim().Budgets; budgets.PromptFailures != 1 {
		t.Fatalf("prompt failures = %d after the late refusal, want the bound's one", budgets.PromptFailures)
	}
}

func TestTheRunAClaimServes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	opened := time.Date(2026, 9, 20, 8, 0, 0, 0, time.UTC)
	look := CheckLook{Look: 2, OpenedAt: opened}
	firstLook := CheckLook{Look: 1, OpenedAt: opened}
	for _, tc := range []struct {
		name    string
		claim   Claim
		serving uint64
		entry   int64
		look    CheckLook
	}{
		{name: "no task, no run", claim: Claim{}},
		{name: "a run served, no task", claim: Claim{ServingGeneration: 4, ServedEntry: 4}, serving: 4, entry: 4},
		{
			name: "the task whose turn is running",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, Entry: 5, DeliveredAt: at, ConfirmedAt: at}},
			serving: 5, entry: 5,
		},
		{
			name:    "a first task the agent may have read",
			claim:   Claim{Pending: &Delivery{Generation: 5, Entry: 5, DeliveredAt: at}},
			serving: 5, entry: 5,
		},
		{
			name: "an unread task on a claim already serving a run",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, Entry: 5, DeliveredAt: at}},
			serving: 4, entry: 4,
		},
		{
			name: "an unread look task on a claim that already serves a run",
			claim: Claim{ServingGeneration: 4, ServedEntry: 3, Pending: &Delivery{
				Generation: 4, CheckLook: firstLook, DeliveredAt: at}},
			serving: 4, entry: 3,
		},
		{
			name: "an unread look task on a claim that already serves a look",
			claim: Claim{ServingGeneration: 5, ServedEntry: 4, ServingCheckLook: firstLook, Pending: &Delivery{
				Generation: 5, CheckLook: look, DeliveredAt: at}},
			serving: 5, entry: 4, look: firstLook,
		},
		{
			name:    "a first look task the agent may have read",
			claim:   Claim{Pending: &Delivery{Generation: 5, CheckLook: look, DeliveredAt: at}},
			serving: 5, look: look,
		},
		{
			name:    "a task the agent refused, which it never read",
			claim:   Claim{Pending: &Delivery{Generation: 5, Entry: 5, Prompted: true}},
			serving: 0,
		},
		{
			name: "an operator's task, which belongs to no run and no entry",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				DeliveredAt: at, ConfirmedAt: at}},
			serving: 4, entry: 4,
		},
		{
			name: "a resume's task, whose turn is running: a run of its own, the entry it had",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, DeliveredAt: at, ConfirmedAt: at}},
			serving: 5, entry: 4,
		},
		{
			name: "a claim upgraded in place: a run served, no entry either side",
			claim: Claim{ServingGeneration: 4, Pending: &Delivery{
				Generation: 4, DeliveredAt: at, ConfirmedAt: at}},
			serving: 4,
		},
		{
			name: "a look's task, whose turn is running: its own run and look, the entry it had",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, CheckLook: look, DeliveredAt: at, ConfirmedAt: at}},
			serving: 5, entry: 4, look: look,
		},
		{
			name:    "a look served, and the turn that follows its task's: still that look's",
			claim:   Claim{ServingGeneration: 5, ServedEntry: 4, ServingCheckLook: look},
			serving: 5, entry: 4, look: look,
		},
		{
			name: "a phase task on a claim left serving a look: the confirmed look stays on the claim",
			claim: Claim{ServingGeneration: 5, ServedEntry: 4, ServingCheckLook: look, Pending: &Delivery{
				Generation: 6, Entry: 6, Phase: phase.Testing, DeliveredAt: at, ConfirmedAt: at}},
			serving: 6, entry: 6, look: look,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.claim.ServingRun(); got != tc.serving {
				t.Fatalf("ServingRun() = %d, want %d", got, tc.serving)
			}
			if got := tc.claim.ServingEntry(tc.claim.Role); got != tc.entry {
				t.Fatalf("ServingEntry(%q) = %d, want %d", tc.claim.Role, got, tc.entry)
			}
			if got := tc.claim.ServingCheck(); got != tc.look {
				t.Fatalf("ServingCheck() = %+v, want %+v", got, tc.look)
			}
		})
	}
}

func TestTheRetroRunAClaimServes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	opened := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	look := CheckLook{Look: 2, OpenedAt: opened}
	for _, tc := range []struct {
		name  string
		claim Claim
		retro RetroRun
		look  CheckLook
	}{
		{name: "no task, no retro", claim: Claim{}},
		{name: "a retro served, no task", claim: Claim{ServingGeneration: 4, ServingRetroRun: 4}, retro: 4},
		{
			name: "the retro's task, whose turn is running",
			claim: Claim{ServingGeneration: 4, ServedEntry: 4, Pending: &Delivery{
				Generation: 5, RetroRun: 5, DeliveredAt: at, ConfirmedAt: at}},
			retro: 5,
		},
		{
			name:  "a first retro task the agent may have read",
			claim: Claim{Pending: &Delivery{Generation: 5, RetroRun: 5, DeliveredAt: at}},
			retro: 5,
		},
		{
			name: "an unread retro task on a claim that already serves a run",
			claim: Claim{ServingGeneration: 4, ServedEntry: 3, Pending: &Delivery{
				Generation: 4, RetroRun: 4, DeliveredAt: at}},
		},
		{
			name: "an unread retro task on a claim that already serves a retro",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 4, Pending: &Delivery{
				Generation: 5, RetroRun: 5, DeliveredAt: at}},
			retro: 4,
		},
		{
			name:  "a retro task the agent refused, which it never read",
			claim: Claim{Pending: &Delivery{Generation: 5, RetroRun: 5, Prompted: true}},
		},
		{
			name: "an operator's task on a claim left serving a retro: the retro goes on",
			claim: Claim{ServingGeneration: 4, ServingRetroRun: 4, Pending: &Delivery{
				DeliveredAt: at, ConfirmedAt: at}},
			retro: 4,
		},
		{
			name: "a phase task, whose turn is running, on a claim left serving a retro: the retro goes with the phase work",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 5, Pending: &Delivery{
				Generation: 6, Entry: 6, Phase: phase.Testing, DeliveredAt: at, ConfirmedAt: at}},
		},
		{
			name: "a phase task queued behind a retro's turn: the retro's marker stands, the phase task is not taken yet",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 5, Pending: &Delivery{
				Generation: 5, Entry: 6, Phase: phase.Implementing, DeliveredAt: at}},
			retro: 5,
		},
		{
			name: "a look's task, whose turn is running, on a claim left serving a retro: the look takes the retro back",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 5, Pending: &Delivery{
				Generation: 5, CheckLook: look, DeliveredAt: at, ConfirmedAt: at}},
			look: look,
		},
		{
			name: "the retro's task, whose turn is running, on a claim left serving a look: the look stays on the claim",
			claim: Claim{ServingGeneration: 5, ServingCheckLook: look, Pending: &Delivery{
				Generation: 5, RetroRun: 5, DeliveredAt: at, ConfirmedAt: at}},
			retro: 5, look: look,
		},
		{
			name: "a retro task queued behind a look's turn: the look's marker stands, the retro's task is not taken yet",
			claim: Claim{ServingGeneration: 5, ServingCheckLook: look, Pending: &Delivery{
				Generation: 5, RetroRun: 5, DeliveredAt: at}},
			look: look,
		},
		{
			name: "a look's task queued behind a retro's turn: the retro's marker stands, the look's task is not taken yet",
			claim: Claim{ServingGeneration: 5, ServingRetroRun: 5, Pending: &Delivery{
				Generation: 5, CheckLook: look, DeliveredAt: at}},
			retro: 5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.claim.ServingRetro(); got != tc.retro {
				t.Fatalf("ServingRetro() = %d, want %d", got, tc.retro)
			}
			if got := tc.claim.ServingCheck(); got != tc.look {
				t.Fatalf("ServingCheck() = %+v, want %+v", got, tc.look)
			}
		})
	}
}

func TestAnAnswerToAGivenUpPromptNeitherMovesNorChargesTheTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)

	h.observe(runtime.Alive)
	resent := h.pending()
	if prompts := h.prompts(); len(prompts) != base+2 || prompts[base+1].DeliveryID != resent.ID {
		t.Fatalf("prompts = %+v, want the task sent again under %s", prompts, resent.ID)
	}
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request"})

	if p := h.pending(); p.ID != resent.ID {
		t.Fatalf("pending id = %s after the old prompt's refusal, want the send in flight's %s", p.ID, resent.ID)
	}
	if budgets := h.claim().Budgets; budgets.PromptFailures != 1 {
		t.Fatalf("prompt failures = %d, want the one the bound charged", budgets.PromptFailures)
	}
}

func TestAStaleRefusalLeavesARunningTurnsRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)

	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the re-send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the re-send's turn started = %+v, want it confirmed", p)
	}

	if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request",
		SendID: first.SendID}); err != nil {
		t.Fatal(err)
	}

	if p := h.pending(); p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the stale refusal = %+v, want the running turn's confirmation kept and the given-up prompt's mark gone", p)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d, want the running turn's 7", run)
	}

	gated.FailPrompt(busyRefusal())
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if p := h.pending(); !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the re-send was refused = %+v, want it neither confirmed nor marked", p)
	}
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("the claim serves run %d after the re-send was refused, want none", run)
	}
}

func TestAGivenUpPromptsRefusalLeavesTheSendInFlightToItsOwnAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)

	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the next send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID,
		Error: "the model provider refused the request", SendID: first.SendID}); err != nil {
		t.Fatal(err)
	}
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if sent := gated.Prompts(); len(sent) != 1 || sent[0].DeliveryID != first.DeliveryID {
		t.Fatalf("prompts through the next connection = %+v, want the task once", sent)
	}
	if p := h.pending(); p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the next send's acknowledgement = %+v, want it marked read", p)
	}
	if !h.armed(TimerTurn) {
		t.Fatal("the next send's acknowledgement armed no wait for its turn")
	}
	h.wantBudgets(Budgets{PromptFailures: 1})
}

func TestAnOldRefusalHandledAfterTheNextSendsAcknowledgementLeavesItsMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)

	h.observe(runtime.Alive)
	acknowledged := h.pending()
	if acknowledged.DeliveredAt.IsZero() || acknowledged.ID != first.DeliveryID {
		t.Fatalf("pending after the next send = %+v, want it acknowledged under the task's one id", acknowledged)
	}
	if next := h.wantPrompts(base + 2)[base+1]; next.SendID == first.SendID {
		t.Fatalf("the next send went under the first prompt's send %s: this test proves nothing", first.SendID)
	}

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request",
		SendID: first.SendID})

	if p := h.pending(); p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the old refusal = %+v, want the acknowledged send's mark kept", p)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d, want the acknowledged task's 7", run)
	}
	if !h.armed(TimerTurn) {
		t.Fatal("the old refusal disarmed the acknowledged send's wait for its turn")
	}
}

func TestAnOldRefusalHandledAfterARebuildLeavesTheAcknowledgedSendsConfirmation(t *testing.T) {
	t.Parallel()
	h, s := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: h.token, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)
	h.observe(runtime.Alive)
	if next := h.wantPrompts(base + 2)[base+1]; next.SendID == first.SendID {
		t.Fatalf("the next send went under the first prompt's send %s: this test proves nothing", first.SendID)
	}
	h.must(StreamTurnStart{Claim: h.token})
	wantStoredConfirmed(h, first.DeliveryID)
	refuseAReady(h, s)
	wantStoredConfirmed(h, first.DeliveryID)
	h.advance(testProbe)
	before := h.claim().Budgets

	h.must(StreamLateRefusal{Claim: h.token, DeliveryID: first.DeliveryID, Error: "the model provider refused the request",
		SendID: first.SendID})

	if p := h.pending(); p.ConfirmedAt.IsZero() || p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the old refusal = %+v, want the acknowledged send's confirmation and mark kept", p)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d, want the acknowledged task's 7", run)
	}
	if got := h.claim().Budgets; got != before {
		t.Fatalf("budgets after the old refusal = %+v, want them as before it, %+v", got, before)
	}
}

func TestAReplayedRefusalOfTheLostResendLeavesTheEarlierMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(1)[0]
	h.advance(2 * testRPC)
	h.conn.FailPrompt(errBoom)
	h.observe(runtime.Alive)
	resent := h.wantPrompts(2)[1]
	if p := h.pending(); p.ID != first.DeliveryID || p.DeliveredAt.IsZero() || resent.SendID == first.SendID {
		t.Fatalf("pending after the lost resend = %+v (resent as send %s), want the first prompt's mark standing", p, resent.SendID)
	}

	next := fake.NewConn()
	h.conns.Register(testToken, next)
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: resent.DeliveryID, Error: "Agent is busy", Replayed: true,
		ConnSequence: next.Sequence(), SendID: resent.SendID})

	if p := h.pending(); p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the replayed refusal = %+v, want the first prompt's mark standing", p)
	}
}

func TestTheGivenUpPromptsRefusalEndsTheWaitTheShimsAnswerArmed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first := h.wantPrompts(base + 1)[base]
	h.advance(2 * testRPC)

	h.observe(runtime.Alive)
	if !h.armed(TimerTurn) {
		t.Fatal("the shim's answer armed no wait for the prompt's turn: this test proves nothing")
	}
	second := h.wantPrompts(base + 2)[base+1]

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request",
		SendID: second.SendID})
	if p := h.pending(); !p.DeliveredAt.IsZero() || p.ID != first.DeliveryID {
		t.Fatalf("pending after the refusal = %+v, want %s waiting unread", p, first.DeliveryID)
	}
	if h.armed(TimerTurn) {
		t.Fatal("the wait the shim's answer armed for the refused prompt is still armed")
	}
	h.advance(testRPC)
	h.wantBudgets(Budgets{PromptFailures: 1})

	h.observe(runtime.Alive)
	if sent := h.wantPrompts(base + 3)[base+2]; sent.DeliveryID != first.DeliveryID {
		t.Fatalf("sent %+v at the sweep after the refusal, want the task again under %s", sent, first.DeliveryID)
	}
}

func TestAnOldProcessesRefusalLeavesTheNewSendsMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first, old := h.wantPrompts(base + 1)[base], h.conn.Sequence()
	h.advance(2 * testRPC)

	h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
	h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
	h.reach(StateReady)
	h.observe(runtime.Alive)
	if p := h.pending(); p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the relaunched send = %+v, want it acknowledged", p)
	}

	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request", ConnSequence: old})

	if p := h.pending(); p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the old process's refusal = %+v, want the new send's mark kept", p)
	}
}

func TestAnOldProcessesRefusalLeavesTheSendInFlightUnanswered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	first, old := h.wantPrompts(base + 1)[base], h.conn.Sequence()
	h.advance(2 * testRPC)
	h.wantBudgets(Budgets{PromptFailures: 1})

	h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
	h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
	gated := newGatedConn()
	h.conns.Register(testToken, gated)
	if err := h.m.Handle(h.ctx, StreamHello{Claim: testToken, Generation: h.generation()}); err != nil {
		t.Fatal(err)
	}
	h.register()
	if err := h.m.Handle(h.ctx, RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err != nil {
		t.Fatal(err)
	}
	if resent := waitFor(t, "the relaunched process's send", gated.entered); resent != first.DeliveryID {
		t.Fatalf("the relaunched process was sent %s, want the task under its id %s", resent, first.DeliveryID)
	}

	if err := h.m.Handle(h.ctx, StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID,
		Error: "the model provider refused the request", ConnSequence: old}); err != nil {
		t.Fatal(err)
	}
	if budgets := h.claim().Budgets; budgets.PromptFailures != 1 {
		t.Fatalf("prompt failures = %d after the old process's refusal, want the one the wait charged", budgets.PromptFailures)
	}

	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if p := h.pending(); p.ID != first.DeliveryID || p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the send's acknowledgement = %+v, want %s marked read by it", p, first.DeliveryID)
	}
}

func TestAnUnacknowledgedResendLeavesTheGivenUpPromptsRefusalToClearTheMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		confirmed bool
		resend    func(h *harness)
	}{
		{name: "the transport loses the re-send", resend: func(h *harness) {
			h.conn.FailPrompt(errBoom)
			h.observe(runtime.Alive)
		}},
		{name: "the agent refuses the re-send on arrival", resend: func(h *harness) {
			h.conn.RefusePrompt("the model provider refused the request")
			h.observe(runtime.Alive)
		}},
		{name: "the re-send's turn confirms it in flight, then the send is lost", confirmed: true, resend: func(h *harness) {
			gated := newGatedConn()
			gated.Conn.FailPrompt(errBoom)
			h.conns.Register(testToken, gated)
			if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
				h.t.Fatal(err)
			}
			waitFor(h.t, "the re-send", gated.entered)
			if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
				h.t.Fatal(err)
			}
			gated.release <- struct{}{}
			testwait.Returns(h.t, "the machine's decisions in flight to end", h.m.Wait)
		}},
		{name: "a relaunch, then the new process's send is lost", resend: func(h *harness) {
			h.conn.FailPrompt(errBoom)
			h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
			h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
			h.reach(StateReady)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			base := len(h.prompts())
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing, Generation: 7})
			first := h.wantPrompts(base + 1)[base]
			h.advance(2 * testRPC)

			tc.resend(h)
			if p := h.pending(); p.DeliveredAt.IsZero() || p.ConfirmedAt.IsZero() == tc.confirmed {
				t.Fatalf("pending after the lost re-send = %+v, want it under the given-up prompt's mark, confirmed %v", p, tc.confirmed)
			}

			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: "the model provider refused the request"})

			if p := h.pending(); !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
				t.Fatalf("pending after the given-up prompt's refusal = %+v, want its read mark and any confirmation gone", p)
			}
			if run := h.claim().ServingRun(); run != 0 {
				t.Fatalf("the claim serves run %d, want none: nobody read the task", run)
			}
		})
	}
}

func TestABusyRefusalWhoseWriteFailsLeavesTheTaskToBeSentAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	sent := h.wantPrompts(1)[0].DeliveryID
	h.must(StreamTurnStart{Claim: testToken})

	h.store.fail("PutDelivery", errBoom)
	if err := h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy}); err == nil {
		t.Fatal("the refusal reported success with the delivery write failing")
	}
	h.store.fail("PutDelivery", nil)
	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.claim().Pending; p == nil || h.claim().ServingGeneration != 0 {
		t.Fatalf("after the notice's turn: pending %+v serving run %d, want the task kept and no run served",
			p, h.claim().ServingGeneration)
	}
	h.wantPrompts(2)
}

func TestAnIdleRefusalWhoseWriteFailsDropsTheReadMark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	sent := h.wantPrompts(1)[0].DeliveryID

	h.store.fail("PutDelivery", errBoom)
	if err := h.handle(StreamLateRefusal{Claim: testToken, DeliveryID: sent, Error: "the model provider refused the request"}); err == nil {
		t.Fatal("the refusal reported success with the delivery write failing")
	}

	if p := h.pending(); !p.DeliveredAt.IsZero() {
		t.Fatalf("pending after the refusal = %+v, want the read mark gone", p)
	}
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("ServingRun() = %d after the refusal, want 0", run)
	}
}
