package supervise

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// failedRun runs one claim's launches, each refused by the runtime, for the 15 minutes of
// LaunchFailuresFor (an actor's alert time), on a clock that each wait moves. It returns the wait
// before each launch after the first, as the machine slept it, and the count of failed launches
// that each wait came after, as the machine logged it.
func failedRun(t *testing.T) (waits []time.Duration, failures []int64) {
	t.Helper()
	h := newBareHarness(t)
	h.deps.Limits.LaunchFailuresFor = 15 * time.Minute
	h.clock.mu.Lock()
	h.clock.sleepRuns = true
	h.clock.mu.Unlock()
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	refusals := make([]fake.SpawnResult, 128)
	for i := range refusals {
		refusals[i] = fake.SpawnResult{Err: errBoom}
	}
	h.rt.ScriptSpawn(refusals...)
	if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("spawn of a claim whose every launch is refused = %v, want the runtime's last refusal", err)
	}
	h.wantState(StateExhausted)
	h.clock.mu.Lock()
	waits = slices.Clone(h.clock.slept)
	h.clock.mu.Unlock()
	for _, wait := range h.records.of("supervise: waiting before the next launch") {
		count, ok := wait.attr("launchFailures")
		if !ok {
			t.Fatalf("a logged wait names no count of failed launches: %+v", wait)
		}
		failures = append(failures, count.Int64())
	}
	if len(failures) != len(waits) {
		t.Fatalf("the machine slept %d waits and logged %d", len(waits), len(failures))
	}
	return waits, failures
}

// v-freeze-and-recovery-legion, the CI block: failed starts back off with jitter to a cap. Two
// runs of one failure sequence, every launch refused for the 15 minutes before the owner alerts,
// each schedule a wait before each launch after the first. In each run the wait after n failures
// lies in [step/2, step] with step = LaunchBackoff<<min(n-1, 5); so each wait before the cap is at
// least the one before it, the waits reach the cap, and none passes it. The two runs' waits
// differ at most places, by the jitter. The controls are plants of package backoff: with no
// jitter the two runs' waits are equal; with no cap a wait passes it.
func TestTwoRunsOfOneFailureSequenceScheduleDelaysThatGrowToTheCapAndDiffer(t *testing.T) {
	t.Parallel()
	const capped = testLaunchBackoff << 5
	first, firstFailures := failedRun(t)
	second, secondFailures := failedRun(t)
	for _, run := range []struct {
		name     string
		waits    []time.Duration
		failures []int64
	}{{"first", first, firstFailures}, {"second", second, secondFailures}} {
		if len(run.waits) < 8 {
			t.Fatalf("UNKNOWN: the %s run waited %d times (%v), too few to reach the cap after 6 failures", run.name, len(run.waits), run.waits)
		}
		reached := false
		for i, wait := range run.waits {
			n := run.failures[i]
			if wait > capped {
				t.Errorf("the %s run's wait %d after %d failures is %v, over the cap of %v", run.name, i+1, n, wait, capped)
			}
			if step := testLaunchBackoff << min(max(n-1, 0), 5); wait < step/2 || wait > step {
				t.Errorf("the %s run's wait %d after %d failures is %v, want between %v and %v", run.name, i+1, n, wait, step/2, step)
			}
			if i > 0 && n <= 6 && wait < run.waits[i-1] {
				t.Errorf("the %s run's wait %d after %d failures is %v, shorter than the wait %v before it, before the cap", run.name, i+1, n, wait, run.waits[i-1])
			}
			if i > 0 && n != run.failures[i-1]+1 {
				t.Errorf("the %s run's wait %d came after %d failures, and the one before after %d: want one more failure before each wait", run.name, i+1, n, run.failures[i-1])
			}
			reached = reached || n > 6 && wait >= capped/2
		}
		if !reached {
			t.Errorf("the %s run's waits %v never reached the cap of %v", run.name, run.waits, capped)
		}
	}
	shared := min(len(first), len(second))
	if !slices.Equal(firstFailures[:shared], secondFailures[:shared]) {
		t.Fatalf("the two runs' failure counts %v and %v differ, so they are not one failure sequence", firstFailures, secondFailures)
	}
	differ := 0
	for i := range shared {
		if first[i] != second[i] {
			differ++
		}
	}
	if differ*2 < shared {
		t.Errorf("the two runs' waits %v and %v differ at %d of %d places, want the jitter to make most of them differ", first, second, differ, shared)
	}
}
