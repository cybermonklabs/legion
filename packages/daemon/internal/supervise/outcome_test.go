package supervise

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const busyWords = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."

type mintedRefusal struct {
	outcome runtime.Outcome
	reason  string
}

func (r mintedRefusal) Error() string                   { return r.reason + ": " + runtime.ErrPromptRefused.Error() }
func (r mintedRefusal) Is(target error) bool            { return target == runtime.ErrPromptRefused }
func (r mintedRefusal) RefusalReason() string           { return r.reason }
func (r mintedRefusal) RefusalOutcome() runtime.Outcome { return r.outcome }
func busyRefusal() mintedRefusal {
	return mintedRefusal{outcome: runtime.OutcomeAgentBusy, reason: busyWords}
}
func outcomeRefusal(o runtime.Outcome) mintedRefusal {
	return mintedRefusal{outcome: o, reason: "refused as " + string(o)}
}

const unknownOutcome runtime.Outcome = "a word no release of the daemon has minted"

func TestChargesDecidesEveryOutcome(t *testing.T) {
	t.Parallel()
	want := map[runtime.Outcome]bool{
		runtime.OutcomeUnrecognised:               true,
		runtime.OutcomeAgentBusy:                  false,
		runtime.OutcomePromptRefused:              false,
		runtime.OutcomeWorkerEventUnavailable:     false,
		runtime.OutcomeTransportLost:              false,
		runtime.OutcomeNoTurnStarted:              true,
		runtime.OutcomeNoTurnRun:                  false,
		runtime.OutcomeProviderError:              false,
		runtime.OutcomeProcessDied:                true,
		runtime.OutcomeLaunchFailed:               true,
		runtime.OutcomeNeverRegistered:            true,
		runtime.OutcomeStalePlugin:                true,
		runtime.OutcomeEarlierReleaseProcessEnded: false,
		runtime.OutcomeResumeByAgentUnregistered:  false,
	}
	for _, o := range runtime.Outcomes() {
		charges, decided := want[o]
		if !decided {
			t.Errorf("outcome %q has no row in this test: decide whether it charges", o)
			continue
		}
		if got := Charges(o); got != charges {
			t.Errorf("Charges(%q) = %t, want %t", o, got, charges)
		}
	}
	if len(want) != len(runtime.Outcomes()) {
		t.Errorf("this test decides %d outcomes and Outcomes lists %d", len(want), len(runtime.Outcomes()))
	}
}

func TestAnOutcomeThePolicyDoesNotKnowIsCharged(t *testing.T) {
	t.Parallel()
	if slices.Contains(runtime.Outcomes(), unknownOutcome) {
		t.Fatalf("%q is a member of Outcomes, want a value outside the set", unknownOutcome)
	}
	for _, o := range []runtime.Outcome{"", unknownOutcome} {
		if !Charges(o) {
			t.Errorf("Charges(%q) = false, want an unknown outcome charged", o)
		}
	}

	h := newHarness(t)
	h.reach(StateReady)
	h.conn.FailPrompt(outcomeRefusal(unknownOutcome))
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	h.wantBudgets(Budgets{})
}

func TestThePromptBudgetChargesWhatTheOutcomePolicySays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	for _, o := range append(runtime.Outcomes(), unknownOutcome) {
		h.m.mu.Lock()
		err := h.m.chargePrompt(h.ctx, o)
		charged := h.m.claim.Budgets.PromptFailures
		h.m.claim.Budgets.PromptFailures = 0
		h.m.mu.Unlock()
		want := 0
		if Charges(o) {
			want = 1
		}
		if err != nil || charged != want {
			t.Errorf("chargePrompt(%q) counted %d prompt failures (error %v), want %d", o, charged, err, want)
		}
	}

	for _, o := range append(runtime.Outcomes(), unknownOutcome) {
		t.Run(string(o), func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.conn.FailPrompt(outcomeRefusal(o))
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			h.wantBudgets(Budgets{})
			if p := h.pending(); !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
				t.Fatalf("after a refused send the task is %+v, want it waiting unread", p)
			}
		})
	}
}

func TestTheDeathBudgetChargesWhatTheOutcomePolicySays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.conn.FailPrompt(errBoom)
	h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
	for _, o := range append(runtime.Outcomes(), unknownOutcome) {
		h.m.mu.Lock()
		before := h.m.claim.Budgets.Deaths
		h.m.claim.Budgets.Deaths = 0
		spent := h.m.chargeDeath(o)
		charged := h.m.claim.Budgets.Deaths
		h.m.claim.Budgets.Deaths = before
		h.m.mu.Unlock()
		want := 0
		if Charges(o) {
			want = 1
		}
		if charged != want || spent {
			t.Errorf("chargeDeath(%q) counted %d deaths (spent %t), want %d and not spent", o, charged, spent, want)
		}
	}
}

func TestTheLaunchBudgetChargesWhatTheOutcomePolicySays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	for _, o := range append(runtime.Outcomes(), unknownOutcome) {
		h.m.mu.Lock()
		h.m.claim.Budgets.LaunchFailures = 0
		spent := h.m.chargeLaunch(o)
		charged := h.m.claim.Budgets.LaunchFailures
		h.m.claim.Budgets.LaunchFailures = 0
		h.m.mu.Unlock()
		want := 0
		if Charges(o) {
			want = 1
		}
		if charged != want || spent {
			t.Errorf("chargeLaunch(%q) counted %d launch failures (spent %t), want %d and not spent", o, charged, spent, want)
		}
	}
}

func TestABusyAnswerOnEachPromptPathKeepsTheClaimAndTheTaskWaitsUnread(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name   string
		answer func(h *harness)
	}{
		{name: "refused", answer: func(h *harness) {
			h.conn.FailPrompt(busyRefusal())
			h.observe(runtime.Alive)
			h.conn.FailPrompt(nil)
		}},
		{name: "lateRefused", answer: func(h *harness) {
			h.observe(runtime.Alive)
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: busyWords,
				Outcome: runtime.OutcomeAgentBusy, ConnSequence: h.conn.Sequence()})
		}},
		{name: "promptResulted", answer: func(h *harness) {
			h.observe(runtime.Alive)
			h.must(StreamPromptResult{Claim: testToken, DeliveryID: h.pending().ID, AgentInvoked: false,
				Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		}},
		{name: "noTurn", answer: func(h *harness) {
			h.observe(runtime.Alive)
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: busyWords,
				Outcome: runtime.OutcomeAgentBusy, Replayed: true, ConnSequence: h.conn.Sequence()})
			h.advance(2 * testRPC)
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			process := h.locator()
			h.conn.FailPrompt(errBoom)
			h.must(RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
			h.conn.FailPrompt(nil)
			for answered := 1; answered <= testLimits().PromptFailures+1; answered++ {
				path.answer(h)
				h.wantBudgets(Budgets{})
				h.wantCalls("Suspend", 0)
				if p := h.pending(); !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
					t.Fatalf("after busy answer %d the task is %+v, want it waiting unread and unconfirmed", answered, p)
				}
				if loc := h.locator(); loc != process {
					t.Fatalf("after busy answer %d the claim runs %+v, want the process it had", answered, loc)
				}
				if run := h.claim().ServingRun(); run != 0 {
					t.Fatalf("after busy answer %d the claim serves run %d, want none: the agent never read the task", answered, run)
				}
			}
		})
	}
}
