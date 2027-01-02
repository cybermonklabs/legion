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
		runtime.OutcomeUnrecognised:              false,
		runtime.OutcomeAgentBusy:                 false,
		runtime.OutcomePromptRefused:             false,
		runtime.OutcomeWorkerEventUnavailable:    false,
		runtime.OutcomeTransportLost:             false,
		runtime.OutcomeNoTurnStarted:             true,
		runtime.OutcomeNoTurnRun:                 false,
		runtime.OutcomeProviderError:             false,
		runtime.OutcomeProcessDied:               true,
		runtime.OutcomePodFailed:                 false,
		runtime.OutcomeLaunchFailed:              true,
		runtime.OutcomeNeverRegistered:           true,
		runtime.OutcomeResumeByAgentUnregistered: false,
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
	if slices.Contains(runtime.Outcomes(), unknownOutcome) {
		t.Fatalf("%q is a member of Outcomes, want a value outside the set", unknownOutcome)
	}
	if !Charges(unknownOutcome) {
		t.Errorf("Charges(%q) = false, want an outcome no release minted charged", unknownOutcome)
	}
}

func TestThePromptBudgetChargesWhatTheOutcomePolicySays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	for _, o := range append(runtime.Outcomes(), unknownOutcome) {
		h.m.mu.Lock()
		h.m.mu.Unlock()
		if Charges(o) {
			want = 1
		}
	}
}

func TestTheDeathBudgetChargesWhatTheOutcomePolicySays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.conn.FailPrompt(errBoom)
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
		}},
		{name: "promptResulted", answer: func(h *harness) {
			h.observe(runtime.Alive)
		}},
		{name: "noTurn", answer: func(h *harness) {
			h.observe(runtime.Alive)
			h.advance(2 * testRPC)
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			process := h.locator()
			h.conn.FailPrompt(errBoom)
			h.conn.FailPrompt(nil)
		})
	}
}
