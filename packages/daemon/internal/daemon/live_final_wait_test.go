// A fact's read of its agents' totals marks a live launch's final totals as on the way
// (workflow.FactPendingFinals) where the shim refused the read because the harness exited, or where
// the launch's connection was gone and the stream's pump has taken its frames. A step's end awaits
// such a launch and counts its late final totals (workflow's stepSpans). A read that merely ran out
// its bound marks nothing: a timeout is not proof the harness exited, and awaiting a launch that
// still runs would count calls it makes after the step's end. The planner's machine records its
// process at generation 2, so the launch the mark names is still live.
package daemon

import (
	"context"
	"testing"
	"time"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// liveFinalLaunch is the live launch the planner's machine records a process at (newTotalsWalk).
var liveFinalLaunch = record.LaunchKey{Claim: totalsPlanner, Generation: 2}

func TestAFactMarksALiveLaunchWhoseFinalTotalsAreOnTheWay(t *testing.T) {
	t.Parallel()
	// A read the shim refuses because the harness exited is followed by the launch's final totals.
	// Here they are already kept, so the read goes on at once and marks the live launch.
	t.Run("a read refused as the harness exited marks the launch", func(t *testing.T) {
		refused := func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{}, &stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
		}
		walk := newTotalsWalk(t, refused)
		// The final totals the refused read follows are kept while the claim still records the
		// process at generation 2.
		walk.sup.finals.begin(liveFinalLaunch)()
		reads, pending := walk.w.readTotals(t.Context(), []claim.Token{totalsPlanner})
		if _, _, ok := readOf(reads, totalsPlanner); ok {
			t.Fatalf("the refused read gave totals %+v, want none", reads)
		}
		if !pending[liveFinalLaunch] {
			t.Fatalf("the refused-exited read did not mark the live launch's final totals on the way: %+v", pending)
		}
	})
	// The final write remains held beyond the fact's bound while the machine still records the
	// launch. The fact must carry that launch to the step end even though the write has not landed.
	t.Run("a live launch's held final is marked when the bound ends", func(t *testing.T) {
		refused := func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{}, &stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
		}
		walk := newTotalsWalk(t, refused)
		end := walk.sup.finals.begin(liveFinalLaunch)
		t.Cleanup(end)
		type result struct {
			reads   workflow.FactReads
			pending workflow.FactPendingFinals
		}
		done := make(chan result, 1)
		go func() {
			reads, pending := walk.w.readTotals(t.Context(), []claim.Token{totalsPlanner})
			done <- result{reads, pending}
		}()
		testwait.Receive(t, "the wait for the held final", walk.waits())
		if !envoytestwait.Holds(5*time.Second, time.Millisecond, func() bool { return readBoundsArmed(walk.clock) == 1 }) {
			t.Fatal("the fact armed no bound while waiting for the final")
		}
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the bound ran %d timers, want one", fired)
		}
		got := testwait.Receive(t, "the fact after its bound ended", done)
		machine, ok := walk.sup.supervisedMachine(totalsPlanner)
		if !ok || machine.View().Locator == nil {
			t.Fatal("the planner no longer records the launch as live")
		}
		if !got.pending[liveFinalLaunch] {
			t.Fatalf("the live launch with a held final was not marked pending: %+v", got.pending)
		}
	})
	// The connection is already gone and its final write began before the read. The pass mark
	// cannot answer before the held write exhausts the bound, but that begun write still proves
	// that the harness exited.
	t.Run("a gone launch with a write begun before the read is marked at the bound", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		walk.sup.streamPassed = func() <-chan struct{} { return make(chan struct{}) }
		end := walk.sup.finals.begin(liveFinalLaunch)
		t.Cleanup(end)
		done := make(chan workflow.FactPendingFinals, 1)
		go func() {
			_, pending := walk.w.readTotals(t.Context(), []claim.Token{totalsPlanner})
			done <- pending
		}()
		testwait.Receive(t, "the wait for the held final", walk.waits())
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the bound ran %d timers, want one", fired)
		}
		pending := testwait.Receive(t, "the fact after its bound ended", done)
		if !pending[liveFinalLaunch] {
			t.Fatalf("the gone launch with a begun final was not marked pending: %+v", pending)
		}
	})
	// A connected launch answers its live read, but its final write began before the read and is
	// still under way at the bound. The fact keeps the live totals and marks the launch too, since
	// the begun write proves a final frame is on the way.
	t.Run("a connected launch whose final write began before the read is marked too", func(t *testing.T) {
		walk := newTotalsWalk(t, func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{Generation: 2}, nil
		})
		end := walk.sup.finals.begin(liveFinalLaunch)
		t.Cleanup(end)
		type result struct {
			reads   workflow.FactReads
			pending workflow.FactPendingFinals
		}
		done := make(chan result, 1)
		go func() {
			reads, pending := walk.w.readTotals(t.Context(), []claim.Token{totalsPlanner})
			done <- result{reads, pending}
		}()
		testwait.Receive(t, "the wait for the launch's begun final", walk.waits())
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the bound ran %d timers, want one", fired)
		}
		got := testwait.Receive(t, "the fact after its bound ended", done)
		if _, _, ok := readOf(got.reads, totalsPlanner); !ok {
			t.Fatalf("the live read gave no totals: %+v", got.reads)
		}
		if !got.pending[liveFinalLaunch] {
			t.Fatalf("the connected launch's begun final was not marked pending: %+v", got.pending)
		}
	})
	// A launch with no connection waits for the final totals the stream read, once the pump has
	// taken its frames. That launch is marked too.
	t.Run("a launch with no connection the pump passed is marked", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		asked, passed := make(chan struct{}), make(chan struct{})
		walk.sup.streamPassed = func() <-chan struct{} { close(asked); return passed }
		type result struct {
			reads   workflow.FactReads
			pending workflow.FactPendingFinals
		}
		done := make(chan result, 1)
		go func() {
			reads, pending := walk.w.readTotals(t.Context(), []claim.Token{totalsPlanner})
			done <- result{reads, pending}
		}()
		testwait.Receive(t, "the fact's ask for the stream's mark", asked)
		end := walk.sup.finals.begin(liveFinalLaunch)
		close(passed)
		testwait.Receive(t, "the fact's wait for the final totals", walk.waits())
		end()
		got := testwait.Receive(t, "the fact's read once the final totals were kept", done)
		if !got.pending[liveFinalLaunch] {
			t.Fatalf("a gone connection the pump passed did not mark the live launch's final totals on the way: %+v", got.pending)
		}
	})
	// A read that never answers ends at its bound. A timeout is not a refusal, so no final totals
	// are marked on the way: the launch may still run.
	t.Run("a read that times out at its bound marks nothing", func(t *testing.T) {
		started := make(chan struct{})
		blocked := func(ctx context.Context) (runtime.LaunchTotals, error) {
			close(started)
			<-ctx.Done()
			return runtime.LaunchTotals{}, context.Cause(ctx)
		}
		walk := newTotalsWalk(t, blocked)
		type result struct {
			reads   workflow.FactReads
			pending workflow.FactPendingFinals
		}
		done := make(chan result, 1)
		go func() {
			reads, pending := walk.w.readTotals(t.Context(), []claim.Token{totalsPlanner})
			done <- result{reads, pending}
		}()
		testwait.Receive(t, "the planner's read to start", started)
		if !envoytestwait.Holds(5*time.Second, time.Millisecond, func() bool { return readBoundsArmed(walk.clock) == 1 }) {
			t.Fatalf("%d bounds armed while the read waits, want one", readBoundsArmed(walk.clock))
		}
		walk.clock.advance(streamDrainBound)
		walk.clock.fire(streamDrainBound)
		got := testwait.Receive(t, "the fact's read after its bound fired", done)
		if len(got.pending) != 0 {
			t.Fatalf("a read that ran out its bound marked %+v on the way, want nothing: a timeout does not prove the harness exited", got.pending)
		}
	})
}
