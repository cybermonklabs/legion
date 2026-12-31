package supervise

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const movedTree = "LEGION-300"

// holdStarts holds each start the runtime is asked for, a spawn or a resume, until finish: started tells its
// arrival, and cut its cancellation.
func holdStarts(t *testing.T, h *harness) (started chan struct{}, cut chan error, finish func()) {
	t.Helper()
	started, cut = make(chan struct{}, 4), make(chan error, 4)
	release := make(chan struct{})
	finish = sync.OnceFunc(func() { close(release) })
	t.Cleanup(finish)
	hold := func(ctx context.Context) error {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			cut <- context.Cause(ctx)
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	h.rt.OnSpawn, h.rt.OnResume = hold, hold
	return started, cut, finish
}

// endTheDecidedRun ends the claim's run that decided was decided on and puts the claim in tree, where its next run
// starts.
func endTheDecidedRun(t *testing.T, h *harness, tree string) {
	t.Helper()
	h.must(RequestEnd{Claim: h.token})
	h.wantState(StateQueued)
	if tree != h.claim().Tree {
		if err := h.m.Retree(h.ctx, tree); err != nil {
			t.Fatalf("move the claim to tree %s: %v", tree, err)
		}
	}
}

// startTheNextRun starts the claim's run after the end's and walks it to ready. The first run's delivery stays
// pending across that run's end, for the next run to take, so the walk asks for no second delivery: one would be
// refused with ErrDeliveryPending.
func startTheNextRun(t *testing.T, h *harness) {
	t.Helper()
	h.reach(StateReady)
}

func TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		tree string
	}{
		{"the claim moved to another tree and runs there", movedTree},
		{"the claim runs a new generation in its tree", "LEGION-208"},
	} {
		t.Run(tc.name+": the end reaches the machine after the new run started", func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			decided := RequestEnd{Reason: "the run the end was decided on ends"}.Of(h.claim())
			endTheDecidedRun(t, h, tc.tree)
			startTheNextRun(t, h)
			after := h.claim()
			stops := len(h.calls("Stop"))
			if err := h.m.Handle(h.ctx, decided); !errors.Is(err, ErrEndOutdated) {
				t.Fatalf("the late end = %v, want ErrEndOutdated", err)
			}
			if c := h.claim(); c.State != after.State || c.Generation != after.Generation || c.Tree != tc.tree || len(h.calls("Stop")) != stops {
				t.Fatalf("the claim is %s at generation %d in tree %s after %d more stops; want the run after the end's run %s at generation %d in tree %s, and no stop",
					c.State, c.Generation, c.Tree, len(h.calls("Stop"))-stops, after.State, after.Generation, tc.tree)
			}
		})
		t.Run(tc.name+": the end reaches the new run's start in flight", func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			decided := RequestEnd{Reason: "the run the end was decided on ends"}.Of(h.claim())
			endTheDecidedRun(t, h, tc.tree)
			started, cut, finish := holdStarts(t, h)
			spawned := make(chan error, 1)
			go func() { spawned <- h.m.Handle(h.ctx, RequestSpawn{Claim: h.token}) }()
			testwait.ReceiveWithin(t, helperWait(t), "the new run's start at the runtime", "the spawn must reach the runtime", started)
			ended := make(chan error, 1)
			go func() { ended <- h.m.Handle(h.ctx, decided) }()
			select {
			case cause := <-cut:
				t.Fatalf("the end decided on the run before cut the start of the run after it short (%v)", cause)
			case err := <-ended:
				if !errors.Is(err, ErrEndOutdated) {
					t.Fatalf("the late end = %v, want ErrEndOutdated before it cut the start in flight", err)
				}
			case <-time.After(helperWait(t)):
				t.Fatal("the late end neither was refused nor cut the start in flight")
			}
			finish()
			if err := testwait.ReceiveWithin(t, helperWait(t), "the new run's start", "the runtime was released", spawned); err != nil {
				t.Fatalf("the start of the run after the end's = %v, want it run to its end", err)
			}
			if c := h.claim(); c.State != StateLaunching || c.Tree != tc.tree || c.Generation != decided.run.generation+1 || h.m.stoppedAStart() {
				t.Fatalf("the claim is %s at generation %d in tree %s, want the run after the end's launching at generation %d in tree %s and no start stopped",
					c.State, c.Generation, c.Tree, decided.run.generation+1, tc.tree)
			}
		})
	}
	t.Run("the end reaches a start that has not yet written its generation and began after the end's run ended", func(t *testing.T) {
		t.Parallel()
		h := newBareHarness(t)
		type begun struct {
			starting context.Context
			ends     func()
			ended    error
			stops    int
		}
		var armed atomic.Bool
		gap := make(chan begun, 1)
		h.deps.BeforeStartCut = func(ctx context.Context, _ RequestEnd) {
			if !armed.CompareAndSwap(true, false) {
				return
			}
			ended := h.m.Handle(ctx, RequestEnd{Claim: h.token, Reason: "another stop ends the run first"})
			starting, ends := h.m.startable(h.ctx)
			gap <- begun{starting, ends, ended, len(h.calls("Stop"))}
		}
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateIdle)
		decided := RequestEnd{Reason: "the run the end was decided on ends"}.Of(h.claim())
		armed.Store(true)
		err := h.m.Handle(h.ctx, decided)
		var again begun
		select {
		case again = <-gap:
		default:
			t.Fatalf("the end (%v) never came between its first check and its cut, so this case tests nothing", err)
		}
		defer again.ends()
		if again.ended != nil {
			t.Fatalf("the other stop of the end's run = %v, want it done", again.ended)
		}
		if !errors.Is(err, ErrEndOutdated) {
			t.Fatalf("the end that met a start of the generation after its own = %v, want ErrEndOutdated", err)
		}
		if cause := context.Cause(again.starting); cause != nil {
			t.Fatalf("the end cut short, by %v, a start that had not written its generation; want that start in flight", cause)
		}
		if c := h.claim(); c.State != StateQueued || len(h.calls("Stop")) != again.stops {
			t.Fatalf("the claim is %s with %d more stops, want it queued by the other stop and nothing more stopped", c.State, len(h.calls("Stop"))-again.stops)
		}
	})
	// An end decided on a run still cuts a start that replaces that run while it goes on, as every end did before ends
	// named their run, so the run's next process gets no turn before the end.
	t.Run("the end reaches a start that has not yet written its generation and replaces the end's run", func(t *testing.T) {
		t.Parallel()
		h := newBareHarness(t)
		var armed atomic.Bool
		gap := make(chan context.Context, 1)
		h.deps.BeforeStartCut = func(context.Context, RequestEnd) {
			if !armed.CompareAndSwap(true, false) {
				return
			}
			starting, ends := h.m.startable(h.ctx)
			t.Cleanup(ends)
			gap <- starting
		}
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		h.reach(StateIdle)
		decided := RequestEnd{Reason: "the run the end was decided on ends"}.Of(h.claim())
		armed.Store(true)
		err := h.m.Handle(h.ctx, decided)
		var starting context.Context
		select {
		case starting = <-gap:
		default:
			t.Fatalf("the end (%v) never came between its first check and its cut, so this case tests nothing", err)
		}
		if err != nil {
			t.Fatalf("the end of the run a start in flight replaces = %v, want it done", err)
		}
		if starting.Err() == nil {
			t.Fatal("the end left the start that replaces its run in flight; want it cut, as an end cut it before ends named their run")
		}
		h.wantState(StateQueued)
	})
}

func TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch(t *testing.T) {
	t.Parallel()
	t.Run("the relaunch starts its process before the end reaches the machine, and that process gets no turn", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		decided := RequestEnd{Reason: "the run ends"}.Of(h.claim())
		finish, _, dying := startInTheRuntime(t, h)
		finish()
		if err := testwait.ReceiveWithin(t, helperWait(t), "the relaunch decision", "the runtime was released", dying); err != nil {
			t.Fatalf("the relaunch = %v, want its process started", err)
		}
		relaunched := h.claim()
		if relaunched.State != StateLaunching || relaunched.Locator == nil || relaunched.Generation == decided.run.generation {
			t.Fatalf("after the relaunch the claim is %s at generation %d with process %+v; want a new process launching, so this case tests something",
				relaunched.State, relaunched.Generation, relaunched.Locator)
		}
		if err := h.m.Handle(h.ctx, decided); err != nil {
			t.Fatalf("the end decided on the run the relaunch replaced = %v, want it to end the relaunched process", err)
		}
		if c := h.claim(); c.State != StateQueued || c.Locator != nil {
			t.Fatalf("the claim is %s with process %+v, want the relaunched process ended before its first turn and the claim queued", c.State, c.Locator)
		}
	})
	t.Run("the relaunch fails, and the end is still carried out", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		decided := RequestEnd{Reason: "the run ends"}.Of(h.claim())
		h.rt.OnResume = func(context.Context) error { return errors.New("the runtime refused the relaunch") }
		h.rt.OnSpawn = h.rt.OnResume
		relaunch := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
		if err := h.m.Handle(h.ctx, decided); err != nil {
			t.Fatalf("the end decided on the run the failed relaunch (%v) replaced = %v, want it carried out", relaunch, err)
		}
		if c := h.claim(); !c.RunsNothing() {
			t.Fatalf("the claim is %s at generation %d after the end, want it to run nothing", c.State, c.Generation)
		}
	})
}

func TestAnEndDecidedOnTheRunTheClaimHoldsEndsIt(t *testing.T) {
	t.Parallel()
	t.Run("the claim runs the end's run", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		if err := h.m.Handle(h.ctx, RequestEnd{Reason: "the run ends"}.Of(h.claim())); err != nil {
			t.Fatalf("the end of the run it was decided on = %v, want it done", err)
		}
		h.wantState(StateQueued)
	})
	t.Run("the end's run is the start in flight", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		_, cut, dying := startInTheRuntime(t, h)
		inFlight := h.m.Published()
		h.m.startMu.Lock()
		inFlight.Generation = h.m.startGeneration // the view publishes the start's generation once the start lets the lock go
		h.m.startMu.Unlock()
		if inFlight.Generation < 2 {
			t.Fatalf("the start in flight names generation %d, want the one it wrote after the first run's", inFlight.Generation)
		}
		decided := RequestEnd{Reason: "the run ends"}.Of(inFlight)
		ended := make(chan error, 1)
		go func() { ended <- h.m.Handle(h.ctx, decided) }()
		testwait.ReceiveWithin(t, helperWait(t), "the launch cancellation", "the end did not cut the start it was decided on", cut)
		testwait.ReceiveWithin(t, helperWait(t), "the relaunch decision", "the end cut the start", dying)
		if err := testwait.ReceiveWithin(t, helperWait(t), "the end decision", "the relaunch has ended", ended); err != nil {
			t.Fatalf("the end decided on the start in flight = %v, want it done", err)
		}
		h.wantState(StateQueued)
	})
	t.Run("an end of any run ends the run after a move", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		endTheDecidedRun(t, h, movedTree)
		startTheNextRun(t, h)
		if err := h.m.Handle(h.ctx, RequestEnd{Claim: h.token, Reason: "the project pauses"}.AnyRun()); err != nil {
			t.Fatalf("the end of any run = %v, want it done", err)
		}
		h.wantState(StateQueued)
	})
}
