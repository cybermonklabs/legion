package supervise

import (
	"context"
	"errors"
	"testing"
)

// launchingAt starts a machine over a claim whose launch at generation is unfinished: launching, with no locator.
func launchingAt(t *testing.T, generation uint64, binding string) *harness {
	t.Helper()
	h := newBareHarness(t)
	c := queuedClaim()
	c.State, c.Generation, c.NativeTaskStartBinding = StateLaunching, generation, binding
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func wantStillLaunching(t *testing.T, h *harness, generation uint64, why string) {
	t.Helper()
	for _, got := range []struct {
		where string
		claim Claim
	}{{"the machine", h.m.Claim()}, {"the store", h.store.load(testToken)}} {
		if got.claim.State != StateLaunching || got.claim.Generation != generation {
			t.Fatalf("%s holds the claim %s at generation %d, want it launching at %d: %s",
				got.where, got.claim.State, got.claim.Generation, generation, why)
		}
	}
}

func wantReleased(t *testing.T, h *harness, generation uint64) {
	t.Helper()
	if stored := h.store.load(testToken); stored.State != StateQueued || stored.Generation != generation {
		t.Fatalf("the store holds the claim %s at generation %d, want it queued at %d: the release is written",
			stored.State, stored.Generation, generation)
	}
}

// TestAReleaseAtAGenerationReleasesOnlyThatGeneration holds R44's exact release: a boot that found no process for
// generation N releases nothing once another recovery bound generation N+1, and releases N while N stands.
func TestAReleaseAtAGenerationReleasesOnlyThatGeneration(t *testing.T) {
	t.Parallel()
	t.Run("a stale generation: the claim stands at N+1, the release names N", func(t *testing.T) {
		t.Parallel()
		h := launchingAt(t, 2, "")
		if released, err := h.m.ReleaseUnfinishedLaunchAt(h.ctx, 1); err != nil || released {
			t.Fatalf("release at generation 1 of a claim at generation 2 = %t, %v; want false and no error", released, err)
		}
		wantStillLaunching(t, h, 2, "a release at an older generation writes nothing")
	})
	t.Run("the current generation", func(t *testing.T) {
		t.Parallel()
		h := launchingAt(t, 2, "")
		if released, err := h.m.ReleaseUnfinishedLaunchAt(h.ctx, 2); err != nil || !released {
			t.Fatalf("release at generation 2 of a claim at generation 2 = %t, %v; want it released", released, err)
		}
		wantReleased(t, h, 2)
	})
}

// TestAnUnboundTaskStartIsReleasedOnlyAtItsGenerationAndBinding holds R44's release of an unbound native task
// start: only the launch stamped with that binding at that generation, and only while it is still unbound.
func TestAnUnboundTaskStartIsReleasedOnlyAtItsGenerationAndBinding(t *testing.T) {
	t.Parallel()
	errRead := errors.New("the reservation read failed")
	for _, tc := range []struct {
		name       string
		generation uint64
		binding    string
		unbound    bool
		err        error
		released   bool
		asked      bool
	}{
		{name: "its generation and binding, still unbound", generation: 2, binding: "bind-a", unbound: true, released: true, asked: true},
		{name: "another binding", generation: 2, binding: "bind-b", unbound: true},
		{name: "no binding", generation: 2, binding: "", unbound: true},
		{name: "a stale generation", generation: 1, binding: "bind-a", unbound: true},
		{name: "its reservation already bound", generation: 2, binding: "bind-a", asked: true},
		{name: "the reservation read fails", generation: 2, binding: "bind-a", err: errRead, asked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := launchingAt(t, 2, "bind-a")
			asked := false
			released, err := h.m.ReleaseUnboundTaskStart(h.ctx, tc.generation, tc.binding, func(context.Context) (bool, error) {
				asked = true
				return tc.unbound, tc.err
			})
			if released != tc.released || !errors.Is(err, tc.err) || asked != tc.asked {
				t.Fatalf("release = %t, %v, reservation read %t; want %t, %v, read %t", released, err, asked, tc.released, tc.err, tc.asked)
			}
			if tc.released {
				wantReleased(t, h, 2)
			} else {
				wantStillLaunching(t, h, 2, "a refused release writes nothing")
			}
		})
	}
}

// TestALaunchOtherThanANativeTaskStartCarriesNoTaskStartBinding holds R44's stamp: each generation's launch writes
// its own binding, so the relaunch after a release no longer names the task start of the generation before it.
func TestALaunchOtherThanANativeTaskStartCarriesNoTaskStartBinding(t *testing.T) {
	t.Parallel()
	h := launchingAt(t, 2, "bind-a")
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
		t.Fatalf("release = %t, %v; want the unfinished launch released", released, err)
	}
	h.must(RequestSpawn{Claim: testToken})
	if c := h.m.Claim(); c.Generation != 3 || c.NativeTaskStartBinding != "" {
		t.Fatalf("after the relaunch the claim stands at generation %d naming task start binding %q, want generation 3 and none",
			c.Generation, c.NativeTaskStartBinding)
	}
}
