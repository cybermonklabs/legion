package supervise

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func frameRefusal(c Claim) error {
	return fmt.Errorf("sandbox launch %s: %w", c.Token, &runtime.PromptTooLarge{Role: c.Role, Bytes: 1_100_000, Frame: 1_100_400})
}

func TestAPromptPastTheStartFrameFailsAWorkersClaimChargingNoLaunchFailure(t *testing.T) {
	t.Parallel()
	worker := queuedClaim()
	h := newHarnessOf(t, worker)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: frameRefusal(worker)})
	since := h.clock.Now()

	err := h.handle(RequestSpawn{Claim: worker.Token})

	var tooLarge *runtime.PromptTooLarge
	if !errors.As(err, &tooLarge) {
		t.Fatalf("spawn returned %v, want the runtime's PromptTooLarge", err)
	}
	h.wantState(StateFailed)
	h.wantCalls("Spawn", 1)
	h.wantBudgets(Budgets{})
	h.wantFailure(CauseLaunchRefused, "charged no launch failure", since)
	const sentence = "the implementer's system prompt is 1100000 bytes, and the start frame that carries it to its pod's launcher would be 1100400 bytes, larger than the 1048576 bytes a launcher reads in one frame"
	for name, got := range map[string]Claim{"the machine's claim": h.claim(), "the stored claim": h.store.load(worker.Token)} {
		if !strings.Contains(got.Failure, sentence) || !strings.Contains(got.LastStartFailure, sentence) {
			t.Errorf("%s fails with %q after the last start failure %q, want both to name %q", name, got.Failure, got.LastStartFailure, sentence)
		}
		if got.State != StateFailed || got.Budgets != (Budgets{}) {
			t.Errorf("%s is %s with budgets %+v, want failed with nothing charged", name, got.State, got.Budgets)
		}
	}
}

func TestAnArchitectWhosePromptIsPastTheStartFrameWaitsOutTheHourAndIsLaunchedAgain(t *testing.T) {
	t.Parallel()
	architect := rootClaim()
	h := newHarnessOf(t, architect)
	limit := testLimits().LaunchFailures
	refusals := make([]fake.SpawnResult, limit)
	for i := range refusals {
		refusals[i] = fake.SpawnResult{Err: frameRefusal(architect)}
	}
	h.rt.ScriptSpawn(refusals...)

	if err := h.handle(RequestSpawn{Claim: architect.Token}); !errors.As(err, new(*runtime.PromptTooLarge)) {
		t.Fatalf("spawn returned %v, want the runtime's PromptTooLarge", err)
	}

	for name, got := range map[string]Claim{"the machine's claim": h.claim(), "the stored claim": h.store.load(architect.Token)} {
		if got.State != StateLaunching || got.FailureCause != "" {
			t.Fatalf("%s is %s with failure cause %q after %d refused prompts, want it launching: R49, failed wanted attempts retry with "+
				"increasing delay to the existing cap, and architects do not exhaust while the issue runs", name, got.State, got.FailureCause, limit)
		}
		if got.Budgets.LaunchFailures != limit || !strings.Contains(got.LastStartFailure, "the architect's system prompt is 1100000 bytes") {
			t.Fatalf("%s charges %d launch failures after the last start failure %q, want the %d refused prompts charged as failed launches",
				name, got.Budgets.LaunchFailures, got.LastStartFailure, limit)
		}
	}
	h.wantCalls("Spawn", limit)
	h.advance(time.Hour)
	h.wantCalls("Spawn", limit+1)
	h.wantState(StateLaunching)
}
