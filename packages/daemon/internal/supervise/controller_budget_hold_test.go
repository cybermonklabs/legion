package supervise

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// controllerHoldLine is the line the supervisor logs where it holds the controller's launch in place of ending the
// controller's claim on a failure budget.
const controllerHoldLine = "supervise: the controller's failure budget ran out; the controller never ends on a failure budget, so its launch is held and it is launched again at until"

// holdHour is launchFailureWindow: the launch of a controller whose failure budget ran out is held this long after
// the failure that ran the budget out, or until the oldest of its launch failures within the hour is this old.
const holdHour = time.Hour

// budgetRunOut is one way a claim's failure budget runs out at testLimits: 3 launch failures, 3 deaths with work
// outstanding, or 2 prompt retirements of 3 prompt failures each.
type budgetRunOut struct {
	name string
	// drive runs the claim until the budget runs out and answers the time of the failure that ran it out.
	drive func(h *harness) time.Time
	// reason starts the sentence the budget that ran out ends a claim with, and the reason the controller's hold
	// names: a launch refused past the limit adds the runtime's refusal to it.
	reason string
	// starts is how many times the runtime was asked to start the claim up to that failure.
	starts int
	// budgets are the claim's budgets at that failure.
	budgets Budgets
}

// diesIdleAfterEachReady brings the claim to ready and kills its process idle a minute after each ready, 3 times:
// each death after ready inside the hour counts toward the launch failure limit.
func diesIdleAfterEachReady(h *harness) time.Time {
	h.t.Helper()
	h.reach(StateReady)
	for death := 1; death < 3; death++ {
		h.advance(time.Minute)
		h.observe(runtime.Gone)
		h.relaunched()
	}
	h.advance(time.Minute)
	at := h.clock.Now()
	h.observe(runtime.Gone)
	return at
}

// diesInATurnEachTime brings the claim into a turn of a task and kills its process in that turn, 3 times.
func diesInATurnEachTime(h *harness) time.Time {
	h.t.Helper()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task"})
	h.must(StreamTurnStart{Claim: h.token})
	for death := 1; death < 3; death++ {
		h.observe(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: h.token})
	}
	at := h.clock.Now()
	h.observe(runtime.Gone)
	return at
}

// promptsComeToNothing sends the claim a task whose prompts come to nothing, 3 to a run, over 2 runs.
func promptsComeToNothing(h *harness) time.Time {
	h.t.Helper()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "the task"})
	for range 2 {
		h.advance(testRPC)
		h.observe(runtime.Alive)
	}
	h.advance(testRPC)
	h.relaunched()
	for range 2 {
		h.advance(testRPC)
		h.observe(runtime.Alive)
	}
	at := h.clock.Now().Add(testRPC)
	h.advance(testRPC)
	return at
}

// launchesRefused has the runtime refuse the claim's first 3 launches, all at one time, before any ready.
func launchesRefused(h *harness) time.Time {
	h.t.Helper()
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})
	at := h.clock.Now()
	if err := h.handle(RequestSpawn{Claim: h.token}); !errors.Is(err, errBoom) {
		h.t.Fatalf("the spawn returned %v, want the runtime's last refusal", err)
	}
	return at
}

var budgetRunOuts = []budgetRunOut{
	{name: "each run dies idle a minute after its ready: its launch failures run out", drive: diesIdleAfterEachReady,
		reason: "launch failures ran out", starts: 3, budgets: Budgets{LaunchFailures: 3}},
	{name: "each run dies in a turn of its task: its deaths with work outstanding run out", drive: diesInATurnEachTime,
		reason: "deaths with work outstanding ran out", starts: 3, budgets: Budgets{LaunchFailures: 2, Deaths: 3}},
	{name: "its prompts come to nothing: its prompt retirements run out", drive: promptsComeToNothing,
		reason: "prompt retirements ran out", starts: 2, budgets: Budgets{PromptFailures: 3, PromptRetires: 2}},
	{name: "its launches are refused before any ready: its launch failures run out", drive: launchesRefused,
		reason: "launch failures ran out: ", starts: 3, budgets: Budgets{LaunchFailures: 3}},
}

// The project's controller never ends on a failure budget. Where a budget that ran out would end any other claim,
// the controller's claim stays: its launch is held for the hour after the failure that ran the budget out (or
// until the oldest of its launch failures within the hour is an hour old, which for launches refused all at once
// is the same time), the supervisor logs the hold with the budget that ran out and the time of the next launch, and
// at that time the controller is launched again. Nothing else would start it: the keeper, which launches the
// controller's claim under controller: daemon, retries only a failed controller.
func TestAControllerWhoseFailureBudgetRunsOutIsHeldAndLaunchedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range budgetRunOuts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, controllerClaim())
			at := tc.drive(h)
			until := at.Add(holdHour)

			got := h.claim()
			if got.State != StateLaunching || got.Locator != nil || got.Failure != "" || got.FailureCause != "" || !got.FailedAt.IsZero() {
				t.Fatalf("after %d starts the controller is %s over %+v with failure %q (cause %q) and budgets %+v, want it launching with no process "+
					"and no failure: its %s, and the controller never ends on a failure budget",
					h.starts(h.token), got.State, got.Locator, got.Failure, got.FailureCause, got.Budgets, tc.reason)
			}
			if stored := h.store.load(h.token); stored.State != StateLaunching || stored.Failure != "" || stored.FailureCause != "" {
				t.Fatalf("the store holds the controller %s with failure %q (cause %q), want it launching with no failure",
					stored.State, stored.Failure, stored.FailureCause)
			}
			h.wantStarts(h.token, tc.starts)
			h.wantBudgets(tc.budgets)
			if held := h.m.View().WakeWaiting; held == nil || held.Kind != WakeLaunchHeld || !held.At.Equal(until) {
				t.Fatalf("the controller's view names the wake %+v, want a %s wake due at %s, an hour after the failure that ran the budget out",
					held, WakeLaunchHeld, until)
			}
			lines := h.records.of(controllerHoldLine)
			if len(lines) != 1 || lines[0].level != slog.LevelError {
				t.Fatalf("the hold lines are %+v, want one at ERROR; log:\n%s", lines, h.logs.String())
			}
			reason, _ := lines[0].attr("reason")
			next, _ := lines[0].attr("until")
			if !strings.HasPrefix(reason.String(), tc.reason) || next.Kind() != slog.KindTime || !next.Time().Equal(until) {
				t.Fatalf("the hold line names reason %q and until %v, want a reason that starts %q and until %s", reason, next, tc.reason, until)
			}

			h.advance(until.Add(-time.Second).Sub(h.clock.Now()))
			h.wantStarts(h.token, tc.starts)
			h.wantState(StateLaunching)

			h.advance(time.Second)
			h.wantStarts(h.token, tc.starts+1)
			h.wantState(StateLaunching)
			h.wantNoFailure()
			if held := h.m.View().WakeWaiting; held != nil && held.Kind == WakeLaunchHeld {
				t.Fatalf("after the hour the controller's view still names the wake %+v, want its launch no longer held", held)
			}
		})
	}
}

// wantHeldPastBudget wants the controller's launch held until until with no failure, and its holds logged lines
// times, the last at ERROR naming until and a reason that starts reason.
func wantHeldPastBudget(h *harness, lines int, until time.Time, reason string) {
	h.t.Helper()
	if got := h.claim(); got.State != StateLaunching || got.Locator != nil || got.Failure != "" {
		h.t.Fatalf("the controller is %s over %+v with failure %q, want its launch held with no failure", got.State, got.Locator, got.Failure)
	}
	if held := h.m.View().WakeWaiting; held == nil || held.Kind != WakeLaunchHeld || !held.At.Equal(until) {
		h.t.Fatalf("the controller's view names the wake %+v, want a %s wake due at %s", held, WakeLaunchHeld, until)
	}
	logged := h.records.of(controllerHoldLine)
	if len(logged) != lines || logged[lines-1].level != slog.LevelError {
		h.t.Fatalf("the hold lines are %+v, want %d, the last at ERROR; log:\n%s", logged, lines, h.logs.String())
	}
	why, _ := logged[lines-1].attr("reason")
	next, _ := logged[lines-1].attr("until")
	if !strings.HasPrefix(why.String(), reason) || next.Kind() != slog.KindTime || !next.Time().Equal(until) {
		h.t.Fatalf("the hold line names reason %q and until %v, want a reason that starts %q and until %s", why, next, reason, until)
	}
}

// A controller whose launches fail before ready a minute apart fills its launch failure limit within the hour, so
// the hold past its budget ends when the oldest of those failures is an hour old, not an hour after the failure that
// ran the budget out. A launch refused at the end of that hold is held again, until the oldest failure still within
// the hour is an hour old.
func TestAControllerWhoseLaunchesFailBeforeReadyAMinuteApartIsHeldUntilTheOldestIsAnHourOld(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, controllerClaim())
	h.launch()
	for failure := 1; failure < 3; failure++ {
		h.observe(runtime.Gone)
		h.wantStarts(h.token, failure+1)
		h.advance(time.Minute)
	}
	h.observe(runtime.Gone)
	h.wantStarts(h.token, 3)

	// The launches failed at 12:00, 12:01 and 12:02: the hold ends when the 12:00 failure is an hour old.
	first := time.Date(2026, 9, 22, 13, 0, 0, 0, time.UTC)
	wantHeldPastBudget(h, 1, first, "launch failures ran out")

	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})
	h.advance(first.Sub(h.clock.Now()))
	h.wantStarts(h.token, 4)

	// The launch refused at 13:00 leaves the failures of 12:01, 12:02 and 13:00 within the hour: the hold ends when
	// the 12:01 failure is an hour old.
	second := time.Date(2026, 9, 22, 13, 1, 0, 0, time.UTC)
	wantHeldPastBudget(h, 2, second, "launch failures ran out")

	h.advance(second.Sub(h.clock.Now()))
	h.wantStarts(h.token, 5)
	h.wantState(StateLaunching)
	h.wantNoFailure()
}

// An operator's retry of a controller held past its failure budget launches it at once on fresh budgets: the hold
// is all that stands between the controller and its next launch. The retry is not refused for the keeper, which
// retries only a failed controller, and it does not drop the hold and leave the controller launching with nothing
// due.
func TestTheOperatorsRetryLaunchesAControllerHeldPastItsBudgetAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, controllerClaim())
	diesIdleAfterEachReady(h)
	if got := h.claim(); got.State != StateLaunching || got.Failure != "" {
		t.Fatalf("premise: the controller whose launch failures ran out is %s with failure %q, want it launching, held", got.State, got.Failure)
	}

	h.must(RequestAskedRetry{Claim: h.token, By: AskedByOperator})

	h.wantStarts(h.token, 4)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	if held := h.m.View().WakeWaiting; held != nil && held.Kind == WakeLaunchHeld {
		t.Fatalf("after the operator's retry the controller's view names the wake %+v, want its launch no longer held", held)
	}
}

// Control: a phase worker whose failure budget runs out the same ways still ends, with the budget's sentence, and
// its launch is not held: the controller's hold is the controller's alone.
func TestAWorkerWhoseFailureBudgetRunsOutStillEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range budgetRunOuts[:2] {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			at := tc.drive(h)

			h.wantState(StateExhausted)
			if got := h.claim(); !strings.HasPrefix(got.Failure, tc.reason) || got.FailedAt.Before(at) {
				t.Fatalf("the worker was exhausted with %q at %s, want %q at or after %s", got.Failure, got.FailedAt, tc.reason, at)
			}
			h.wantStarts(h.token, tc.starts)
			if lines := h.records.of(controllerHoldLine); len(lines) != 0 {
				t.Fatalf("the worker's failure logged the controller's hold %+v", lines)
			}
		})
	}
}

// Control: a controller that fails for a cause no failure budget counts, here a provider error that cannot clear,
// still fails and is not held. The operator's retry of it is still refused, and the keeper's retry (the workflow's
// RequestRetry) still launches it on fresh budgets.
func TestAControllerThatFailsForACauseNoBudgetCountsStaysFailedForTheKeeper(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, controllerClaim())
	h.reach(StateWorking)
	at := h.clock.Now()
	h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})

	h.wantState(StateFailed)
	h.wantFailure(CauseProviderError, "a provider error that cannot clear", at)
	if lines := h.records.of(controllerHoldLine); len(lines) != 0 {
		t.Fatalf("a failure no budget counts logged the controller's hold %+v", lines)
	}
	var refused *RefusedError
	if err := h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator}); !errors.As(err, &refused) || !errors.Is(err, ErrRetryNotTheController) {
		t.Fatalf("the operator's retry of the failed controller returned %v, want the controller refusal", err)
	}
	h.wantState(StateFailed)

	h.advance(time.Minute)
	h.must(RequestRetry{Claim: h.token})

	h.wantStarts(h.token, 2)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.wantNoFailure()
}
