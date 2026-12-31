package supervise

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// A release restart whose launch fails, where that failure fills the claim's launch-failure window, waits the window
// out. Where native task custody takes the claim during that wait, the restart gives back the start row it took, so a
// person's stop from before the restart holds again.
func TestAReleaseRestartThatWaitsOutItsLaunchFailuresGivesBackItsStartRowWhenCustodyTakesTheClaim(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	var held atomic.Bool
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
		return token == h.token && held.Load(), nil
	}
	h.restart()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	stopped := h.store.load(h.token)
	stopped.StoppedStartRow = stopped.LastStartRow + 7
	stopped.Budgets = Budgets{}
	stopped.LaunchFailureTimes = nil
	for range h.deps.Limits.LaunchFailures - 1 {
		stopped.LaunchFailureTimes = append(stopped.LaunchFailureTimes, h.clock.Now().Add(-time.Minute))
	}
	if _, err := h.store.PutClaim(h.ctx, stopped); err != nil {
		t.Fatal(err)
	}
	h.restart()
	before := h.claim()
	if !before.ProjectReleased() || !before.StopHolds() || len(before.LaunchFailureTimes) != h.deps.Limits.LaunchFailures-1 {
		t.Fatalf("fixture: the claim is %+v, want it released with a person's stop holding and one launch failure short of its window", before)
	}
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})
	h.rt.ScriptResume(fake.SpawnResult{Err: errBoom})
	start := ReleaseStart{Generation: before.Generation, Row: before.StoppedStartRow + 5}
	_ = h.handle(RequestSpawn{Claim: h.token, ReleaseStart: &start})
	if lines := h.logs.lines("launches failed launch_failure_limit times within the hour"); len(lines) != 1 {
		t.Fatalf("logged %v, want the restart's launch to wait out its launch-failure window once", lines)
	}
	if waiting := h.store.load(h.token); waiting.LastStartRow != start.Row || waiting.StopHolds() {
		t.Fatalf("while the window is waited out the store holds start row %d with the stop holding: %t, want the restart's row %d",
			waiting.LastStartRow, waiting.StopHolds(), start.Row)
	}

	held.Store(true)
	h.advance(time.Hour)
	after := h.store.load(h.token)
	if !after.ProjectReleased() || after.LastStartRow != before.LastStartRow || after.StoppedStartRow != before.StoppedStartRow ||
		!after.StopHolds() {
		t.Fatalf("custody that took the claim while its restart waited out the window left %+v, want it released with start row %d and the stop at %d holding",
			after, before.LastStartRow, before.StoppedStartRow)
	}
}
