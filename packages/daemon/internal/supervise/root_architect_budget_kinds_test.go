package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// wantArchitectLaunchedAgain wants a root architect that just spent the last of a failure budget kept by the
// supervisor and started once more: neither failed nor exhausted, in the machine or in the store, and one start
// past those it had. The states are compared as text so the check reads the same on a tree with no exhausted
// state.
func wantArchitectLaunchedAgain(t *testing.T, h *harness, budget string, starts int) {
	t.Helper()
	for _, c := range []struct {
		whose string
		claim Claim
	}{{"the claim", h.claim()}, {"the stored claim", h.store.load(h.token)}} {
		if state := string(c.claim.State); state == "failed" || state == "exhausted" || IsGone(c.claim.State) {
			t.Errorf("after the last of its %s, %s is %s with cause %q and failure %q, want it neither failed nor exhausted: the supervisor launches an architect again itself",
				budget, c.whose, state, c.claim.FailureCause, c.claim.Failure)
		}
	}
	h.wantStarts(h.token, starts+1)
	h.wantState(StateLaunching)
	h.wantNoFailure()
}

func TestARootArchitectIsLaunchedAgainWhenItsDeathsOrPromptRetirementsRunOut(t *testing.T) {
	t.Parallel()
	limits := testLimits()

	t.Run("deaths with work outstanding", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, rootClaim())
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "the task"})
		h.must(StreamTurnStart{Claim: h.token})
		// Each run stays up past launchFailureWindow before it dies, so the relaunches' failed launches of the hour,
		// which ready keeps, do not hold the architect; the deaths alone reach their limit.
		for death := 1; death < limits.LaunchFailures; death++ {
			h.clock.setNow(h.clock.Now().Add(launchFailureWindow + time.Minute))
			h.observe(runtime.Gone)
			h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: death})
			h.relaunched()
			h.must(StreamTurnStart{Claim: h.token})
			h.wantState(StateWorking)
		}
		starts := h.starts(h.token)

		h.clock.setNow(h.clock.Now().Add(launchFailureWindow + time.Minute))
		h.observe(runtime.Gone)

		// Machine.died charges this death (chargeDeath counts it, and the count reaches the limit), but an
		// architect does not exhaust, so chargeDeath reports nothing spent and died relaunches the architect
		// through relaunchDeath and relaunchAfterFailure, which charges the relaunch as one launch failure.
		wantArchitectLaunchedAgain(t, h, "deaths with work outstanding", starts)
		h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: limits.LaunchFailures})
		if p := h.claim().Pending; p == nil || p.Task != "the task" {
			t.Errorf("the relaunched architect holds pending %+v, want its task kept", p)
		}
	})

	t.Run("prompt retirements", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, rootClaim())
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "the task"})
		for retire := 1; retire < limits.PromptRetires; retire++ {
			for range limits.PromptFailures - 1 {
				h.advance(testRPC)
				h.observe(runtime.Alive)
			}
			h.advance(testRPC)
			h.wantBudgets(Budgets{PromptRetires: retire})
			h.relaunched()
		}
		for range limits.PromptFailures - 1 {
			h.advance(testRPC)
			h.observe(runtime.Alive)
		}
		h.wantBudgets(Budgets{PromptFailures: limits.PromptFailures - 1, PromptRetires: limits.PromptRetires - 1})
		starts := h.starts(h.token)
		stops := len(h.calls("Stop"))

		h.advance(testRPC)

		// Machine.chargePrompt retires the architect a last time, but an architect does not exhaust, so the
		// retirement is not its last: chargePrompt stops the retired process and starts the architect again
		// itself, through m.launch.
		wantArchitectLaunchedAgain(t, h, "prompt retirements", starts)
		h.wantCalls("Stop", stops+1)
		h.wantBudgets(Budgets{PromptRetires: limits.PromptRetires})
		if p := h.claim().Pending; p == nil || p.Task != "the task" {
			t.Errorf("the relaunched architect holds pending %+v, want its task kept", p)
		}
	})
}

// rootDeaths is how many times the architect of TestAnArchitectThatDiesAfterEachReadyIsNotLaunchedAgainWithoutBound dies.
const rootDeaths = 5

// An architect is launched again after every failure, since it does not exhaust, so the hold at launch_failure_limit
// failed launches within launchFailureWindow is the only bound on its relaunches. Ready keeps those failed launches
// until they are an hour old. So an architect that dies soon after each ready, here with its task's turn open, is
// held once its relaunches fill the hour, and one whose every run stayed up past the window is launched again
// after each death.
func TestAnArchitectThatDiesAfterEachReadyIsNotLaunchedAgainWithoutBound(t *testing.T) {
	t.Parallel()
	limits := testLimits()
	for _, tc := range []struct {
		name       string
		up         time.Duration
		relaunches int
	}{
		{name: "each run dies soon after its ready: held once the hour holds the limit", up: time.Minute, relaunches: limits.LaunchFailures - 1},
		{name: "control: each run stayed up past the window: launched again after each death", up: launchFailureWindow + time.Minute,
			relaunches: rootDeaths},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, rootClaim())
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "the task"})
			h.must(StreamTurnStart{Claim: h.token})
			relaunches := 0
			for death := 1; death <= rootDeaths; death++ {
				h.clock.setNow(h.clock.Now().Add(tc.up))
				starts := h.starts(h.token)
				h.observe(runtime.Gone)
				if h.starts(h.token) == starts {
					break
				}
				relaunches++
				h.relaunched()
				h.must(StreamTurnStart{Claim: h.token})
			}
			if got := h.claim(); relaunches != tc.relaunches {
				t.Errorf("an architect whose every run died %v after its ready was launched again %d times after up to %d deaths, want %d "+
					"with a launch failure limit of %d and a window of %v; the claim is %s with %d failed launches of the hour and budgets %+v",
					tc.up, relaunches, rootDeaths, tc.relaunches, limits.LaunchFailures, launchFailureWindow, got.State,
					len(launchFailuresWithin(got.LaunchFailureTimes, h.clock.Now())), got.Budgets)
			}
		})
	}
}
