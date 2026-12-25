package fake

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// DEL-3's case (scratch/core-deletions-3/del-3-work/experiment-start-report.md): the daemon ends
// the default planner task before the plan's task runs, and it requires the runtime to observe the
// process end (daemon/task_launch.go, supervise/machine.go's "the runtime has not observed the task
// process end"). A fake that answers Alive for a locator its own stop recorded leaves every such
// release unfinished, and the test that drives it passes for the wrong reason.
func TestAStoppedLocatorDoesNotProbeAlive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	token, err := claim.NewToken("legion", "LEGION-208", claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{Runtime: "fake", Claim: token, Incarnation: "1"}
	r := NewRuntime()
	if seen, err := r.Probe(ctx, loc); err != nil || seen.Kind != runtime.Alive {
		t.Fatalf("a running locator probes %+v, %v; want alive", seen, err)
	}
	if err := r.Stop(ctx, loc); err != nil {
		t.Fatalf("stop the locator: %v", err)
	}
	if seen, err := r.Probe(ctx, loc); err != nil || seen.Kind != runtime.Gone {
		t.Fatalf("a locator this runtime stopped probes %+v, %v; want gone: the daemon waits for the end of a process its own stop ended", seen, err)
	}
	other := runtime.Locator{Runtime: "fake", Claim: token, Incarnation: "2"}
	if seen, err := r.Probe(ctx, other); err != nil || seen.Kind != runtime.Alive {
		t.Fatalf("the next incarnation probes %+v, %v; want alive: the stop ended incarnation 1 alone", seen, err)
	}
	r.ScriptProbe(ProbeResult{Kind: runtime.Alive})
	if seen, err := r.Probe(ctx, loc); err != nil || seen.Kind != runtime.Alive {
		t.Fatalf("a scripted probe of a stopped locator answers %+v, %v; want the script's alive", seen, err)
	}
}
