package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// unansweredAt is the Sandbox runtime's runtime.ErrLauncherUnanswered for the roles container of
// pod, restarted restarts times, wrapped by what as the runtime wraps it.
func unansweredAt(what, pod string, restarts int32) error {
	return fmt.Errorf("%s %s: %w", what, testToken, &runtime.LauncherUnanswered{
		Pod: pod, Container: runtime.IssuePodContainer, Restarts: restarts, Waited: "its answer to launcher_stop", Err: context.DeadlineExceeded,
	})
}

// wantUnansweredLine fails t unless the machine wrote the unanswered launcher's line once, naming
// pod and the liveness probe that restarts its container, and holds the process it let go as one
// the runtime may have left running (stopUnconfirmed).
func wantUnansweredLine(t *testing.T, h *harness, pod string) {
	t.Helper()
	lines := h.logs.lines(launcherUnansweredLine)
	if len(lines) != 1 || !strings.Contains(lines[0], pod) || !strings.Contains(lines[0], "liveness probe") {
		t.Fatalf("logged %q, want the unanswered launcher's line once, naming pod %s and the liveness probe", lines, pod)
	}
	h.m.mu.Lock()
	unconfirmed := h.m.stopUnconfirmed
	h.m.mu.Unlock()
	if !unconfirmed {
		t.Fatal("the machine holds the unanswered stop as confirmed, want it unconfirmed")
	}
}

// The stop of an idle claim whose pod's launcher stays connected and leaves the release's stop
// unanswered (runtime.ErrLauncherUnanswered) retires the claim: the runtime has let the process go,
// and the restart the container's liveness probe makes ends it, so the stop is made and the claim's
// line says why. The control: an answered stop retires the claim as before, writing no such line,
// and a stop the runtime refuses for any other reason still changes nothing.
func TestAStopWhoseLauncherDoesNotAnswerRetiresTheClaim(t *testing.T) {
	t.Parallel()
	t.Run("unanswered", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		h.rt.FailRelease(unansweredAt("suspend", "pod-1", 2))
		h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})
		h.wantState(StateRetired)
		if loc := h.claim().Locator; loc != nil {
			t.Fatalf("the retired claim records %+v, want no process", loc)
		}
		wantUnansweredLine(t, h, "pod-1")
	})
	t.Run("answered", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})
		h.wantState(StateRetired)
		if lines := h.logs.lines(launcherUnansweredLine); len(lines) != 0 {
			t.Fatalf("an answered stop logged %q", lines)
		}
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		h.rt.FailRelease(errBoom)
		if err := h.handle(RequestStop{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, errBoom) {
			t.Fatalf("stop returned %v, want the runtime's refusal", err)
		}
		h.wantState(StateIdle)
	})
}

// A suspension whose stop its pod's launcher leaves unanswered is made: the claim is suspended,
// keeping its session, with the line naming the unanswered launcher; a stop refused for any other
// reason refuses the suspension, as before.
func TestASuspensionWhoseLauncherDoesNotAnswerSuspendsTheClaim(t *testing.T) {
	t.Parallel()
	t.Run("unanswered", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		h.rt.FailSuspend(unansweredAt("suspend", "pod-1", 0))
		h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
		h.wantState(StateSuspended)
		if c := h.claim(); c.Locator != nil || c.Session != session {
			t.Fatalf("the suspended claim records %+v and session %q, want no process and the session kept", c.Locator, c.Session)
		}
		wantUnansweredLine(t, h, "pod-1")
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		h.rt.FailSuspend(errBoom)
		if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, errBoom) {
			t.Fatalf("suspend returned %v, want the runtime's refusal", err)
		}
		h.wantState(StateIdle)
	})
}

// A launch the runtime refuses because its pod's launcher stayed connected and did not answer
// charges one launch failure for each run of the roles container it met: the first such refusal of
// a run is charged, as any refused launch is, and every later refusal of the same run, while the
// container's liveness probe restarts it, charges nothing and tries again at the probe interval. A
// container that the restart leaves still silent is a new run, and its first refusal is charged.
func TestALaunchLeftUnansweredIsChargedOncePerContainerIncarnation(t *testing.T) {
	t.Parallel()
	t.Run("one run's refusals", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		first, restarted := unansweredAt("launch", "pod-1", 0), unansweredAt("launch", "pod-1", 1)
		h.rt.ScriptSpawn(fake.SpawnResult{Err: first}, fake.SpawnResult{Err: first}, fake.SpawnResult{Err: first},
			fake.SpawnResult{Err: restarted}, fake.SpawnResult{Err: restarted})
		if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, runtime.ErrLauncherUnanswered) {
			t.Fatalf("spawn returned %v, want the unanswered launcher", err)
		}
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{LaunchFailures: 1})
		h.wantCalls("Spawn", 2)
		h.advance(testProbe)
		h.wantBudgets(Budgets{LaunchFailures: 1})
		h.wantCalls("Spawn", 3)
		h.advance(testProbe)
		h.wantBudgets(Budgets{LaunchFailures: 2})
		h.wantCalls("Spawn", 5)
		h.advance(testProbe)
		h.wantCalls("Spawn", 6)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{LaunchFailures: 2})
		if h.claim().Locator == nil {
			t.Fatal("the launch after the container's restart answered recorded no process")
		}
		if lines := h.logs.lines(launcherUnansweredRetryLine); len(lines) != 3 {
			t.Fatalf("logged %q, want the three uncharged refusals named", lines)
		}
	})
	t.Run("a new run each time", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.rt.ScriptSpawn(fake.SpawnResult{Err: unansweredAt("launch", "pod-1", 0)}, fake.SpawnResult{Err: unansweredAt("launch", "pod-1", 1)},
			fake.SpawnResult{Err: unansweredAt("launch", "pod-1", 2)})
		if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, runtime.ErrLauncherUnanswered) {
			t.Fatalf("spawn returned %v, want the last unanswered launcher", err)
		}
		h.wantState(StateFailed)
		h.wantBudgets(Budgets{LaunchFailures: 3})
		h.wantCalls("Spawn", 3)
	})
}
