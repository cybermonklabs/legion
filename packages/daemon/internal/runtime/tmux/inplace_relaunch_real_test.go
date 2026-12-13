package tmux

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A delivered Shutdown is owned by the shim, not by the daemon call that wrote it: halting that
// call and dropping the daemon side leaves the shim's own SIGTERM/SIGKILL timer to end the agent,
// and a later daemon observes the same saved target ended without sending anything.
func TestRealTmuxReachStopRemainsPendingAcrossDaemonDisconnect(t *testing.T) {
	r := newRig(t)
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-1", "LEGION-1", claim.RoleArchitect)
	loc, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	conn := r.stream.await(t, spec.Claim)
	if err := conn.Prompt(ctx, "ignore", "ignore SIGTERM"); err != nil {
		t.Fatal(err)
	}
	plan, err := r.rt.PrepareRelaunchStop(ctx, loc, claim.RoleArchitect, spec.Generation, runtime.BackendOmp, false, "attempt-tmux")
	if err != nil {
		t.Fatal(err)
	}
	plan, err = plan.WithDispatch("dispatch-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	halted, halt := context.WithCancel(ctx)
	type continued struct {
		finding runtime.RelaunchStopFinding
		err     error
	}
	done := make(chan continued, 1)
	go func() {
		finding, err := r.rt.ContinueRelaunchStop(halted, plan, true)
		done <- continued{finding, err}
	}()
	testwait.Eventually(t, "the original target's shutdown frame", func() bool { return conn.shutdowns.Load() == 1 })
	halt()
	first := testwait.Receive(t, "the halted stop call", done)
	if first.err == nil || first.finding.Kind == runtime.RelaunchStopEnded {
		t.Fatalf("halted stop = %+v, %v; want an unresolved call", first.finding, first.err)
	}
	before := len(r.recorded())
	r.stream.closeConn(spec.Claim)
	restarted := r.newRuntime()
	testwait.Eventually(t, "the shim's own grace to end the original target", func() bool {
		finding, err := restarted.ContinueRelaunchStop(ctx, plan, false)
		return err == nil && finding.Kind == runtime.RelaunchStopEnded && finding.Observation.Locator.Incarnation == loc.Incarnation
	})
	if hasKillPane(r.recorded()[before:]) {
		t.Fatal("the daemon killed the pane; the delivered shutdown alone must finish across the disconnect")
	}
	if conn.shutdowns.Load() != 1 {
		t.Fatalf("shutdown frames = %d, want the one delivered before the halt", conn.shutdowns.Load())
	}
}

// A connection registered for another generation never receives the original target's Shutdown:
// the stop goes to the original pane only after its PID/start-ticks incarnation verifies again.
func TestRealTmuxReachStopSendsNoShutdownOverAnotherGenerationsConnection(t *testing.T) {
	r := newRig(t)
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-2", "LEGION-2", claim.RoleArchitect)
	loc, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	conn := r.stream.await(t, spec.Claim)
	plan, err := r.rt.PrepareRelaunchStop(ctx, loc, claim.RoleArchitect, spec.Generation+1, runtime.BackendOmp, false, "attempt-other")
	if err != nil {
		t.Fatal(err)
	}
	plan, err = plan.WithDispatch("dispatch-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	finding, err := r.rt.ContinueRelaunchStop(ctx, plan, true)
	if err != nil || finding.Kind != runtime.RelaunchStopEnded {
		t.Fatalf("original-locator stop = %+v, %v", finding, err)
	}
	if conn.shutdowns.Load() != 0 {
		t.Fatalf("a connection of generation %d received %d shutdown frames for generation %d", spec.Generation, conn.shutdowns.Load(), spec.Generation+1)
	}
}
