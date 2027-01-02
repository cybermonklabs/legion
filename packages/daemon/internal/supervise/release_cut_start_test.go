package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type findingRuntime struct {
	*fake.Runtime
	find func(claim.Token, uint64) (runtime.Locator, bool, error)
}

func (r *findingRuntime) FindTaskProcess(_ context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	return r.find(token, generation)
}

func TestALeftPodsClaimIsStoppedOnlyWithProofItsLaunchMadeNoProcess(t *testing.T) {
	t.Parallel()
	launching := queuedClaim()
	launching.State, launching.Generation = StateLaunching, 2
	silent := errors.New("the launcher of legion-LEGION-209-implementer has not reported its process in pod uid-1")
	for _, tc := range []struct {
		name   string
		claim  Claim
		answer func() (runtime.Locator, bool, error)
		want   string
	}{
		{name: "a launch whose launcher has not answered is not proven", claim: launching,
			answer: func() (runtime.Locator, bool, error) { return runtime.Locator{}, false, silent },
			want:   "its launch at generation 2 records no process, and the runtime could not say none runs: " + silent.Error()},
		{name: "a launch whose process the runtime holds is not proven", claim: launching,
			answer: func() (runtime.Locator, bool, error) { return runtime.Locator{Claim: testToken}, true, nil },
			want:   "its launch at generation 2 records no process, but the runtime holds a process of that generation"},
		{name: "a launch the runtime answers for with no process is proven", claim: launching,
			answer: func() (runtime.Locator, bool, error) { return runtime.Locator{}, false, nil }},
		{name: "a queued claim needs no proof", claim: queuedClaim(),
			answer: func() (runtime.Locator, bool, error) { return runtime.Locator{}, false, silent }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			var asked []uint64
			h.deps.Runtime = &findingRuntime{Runtime: h.rt, find: func(token claim.Token, generation uint64) (runtime.Locator, bool, error) {
				asked = append(asked, generation)
				return tc.answer()
			}}
			h.token = tc.claim.Token
			if _, err := h.store.PutClaim(h.ctx, tc.claim); err != nil {
				t.Fatal(err)
			}
			h.start(tc.claim)
			if got := h.m.UnprovenLaunch(h.ctx); got != tc.want {
				t.Fatalf("UnprovenLaunch = %q, want %q (the runtime was asked for generations %v)", got, tc.want, asked)
			}
		})
	}

	t.Run("a launch the release cut before any process is proven without asking the runtime", func(t *testing.T) {
		t.Parallel()
		h := newBareHarness(t)
		var asked []uint64
		h.deps.Runtime = &findingRuntime{Runtime: h.rt, find: func(_ claim.Token, generation uint64) (runtime.Locator, bool, error) {
			asked = append(asked, generation)
			return runtime.Locator{}, false, silent
		}}
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
		if _, cut := h.m.CutStartShort(1, "the project release leaves its pod"); !cut {
			t.Fatal("the release's cut did not reach the start in flight")
		}
		testwait.Receive(t, "the cut start", done)
		if got := h.m.UnprovenLaunch(h.ctx); got != "" || len(asked) != 0 {
			t.Fatalf("UnprovenLaunch after the release's cut = %q, asking the runtime for %v; want it proven by the cut alone", got, asked)
		}
	})

	t.Run("a launch another cause cut is not proven by the cut", func(t *testing.T) {
		t.Parallel()
		h := newBareHarness(t)
		h.deps.Runtime = &findingRuntime{Runtime: h.rt, find: func(claim.Token, uint64) (runtime.Locator, bool, error) {
			return runtime.Locator{}, false, silent
		}}
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
		if !h.m.stopStart("an end of the claim's session is waiting for its start", nil) {
			t.Fatal("the end did not reach the start in flight")
		}
		testwait.Receive(t, "the start the end cut", done)
		if got := h.m.UnprovenLaunch(h.ctx); !strings.Contains(got, silent.Error()) {
			t.Fatalf("UnprovenLaunch after a cut that was not the release's = %q, want the runtime's refusal", got)
		}
	})

	t.Run("a launch whose start reply was lost keeps its launch through the release's end, so the leave after a failed delete takes it as unproven", func(t *testing.T) {
		t.Parallel()
		h := newBareHarness(t)
		var asked []uint64
		h.deps.Runtime = &findingRuntime{Runtime: h.rt, find: func(_ claim.Token, generation uint64) (runtime.Locator, bool, error) {
			asked = append(asked, generation)
			return runtime.Locator{}, false, silent
		}}
		h.token = launching.Token
		if _, err := h.store.PutClaim(h.ctx, launching); err != nil {
			t.Fatal(err)
		}
		h.start(launching)
		endErr := h.m.Handle(h.ctx, RequestEnd{Claim: launching.Token, Reason: "the project release stops it to delete its pod", CutsTurn: true, ProjectRelease: true})
		if got := h.m.Claim(); got.State != StateLaunching || got.Locator != nil || got.ProjectReleaseStopped {
			t.Fatalf("the release's end (%v) left the claim %s with locator %+v and projectReleaseStopped %t, want it still launching at generation %d, since its Start was sent and the runtime could not say no process runs (asked for %v)",
				endErr, got.State, got.Locator, got.ProjectReleaseStopped, launching.Generation, asked)
		}
		if got := h.m.UnprovenLaunch(h.ctx); !strings.Contains(got, silent.Error()) {
			t.Fatalf("UnprovenLaunch after the release's end and a failed delete = %q, want the runtime's refusal, so the leave stops nothing", got)
		}
	})
}

type cutStartClears struct {
	tokens      []claim.Token
	generations []uint64
}

func (c *cutStartClears) clear(_ context.Context, token claim.Token, generation uint64) error {
	c.tokens, c.generations = append(c.tokens, token), append(c.generations, generation)
	return nil
}

func heldTaskStart(t *testing.T, h *harness, cut func(context.Context) error) (<-chan error, chan struct{}) {
	t.Helper()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	h.rt.OnSpawn = func(ctx context.Context) error {
		entered <- struct{}{}
		select {
		case <-ctx.Done():
			return cut(ctx)
		case <-release:
			return nil
		}
	}
	done := make(chan error, 1)
	go func() { done <- h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil) }()
	testwait.Receive(t, "the task start to reach the runtime", entered)
	return done, release
}

func cutBeforeAnyProcess(ctx context.Context) error {
	return runtime.NoProcessStarted(fmt.Errorf("wait for its role launcher: %w", ctx.Err()))
}

func cutAfterTheStartWentOut(ctx context.Context) error {
	return fmt.Errorf("start through its authenticated launcher: %w", ctx.Err())
}

func TestAProjectReleaseCutOfATaskStart(t *testing.T) {
	t.Parallel()
	const why = "the project release stops it to delete its pod"

	t.Run("its cut at the start's own generation records that the launch made no process", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, queuedClaim())
		done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
		if _, cut := h.m.CutStartShort(1, why); !cut {
			t.Fatal("the release's cut at generation 1 did not reach the start in flight at generation 1")
		}
		if err := testwait.Receive(t, "the cut start", done); !errors.Is(err, runtime.ErrNoProcessStarted) {
			t.Fatalf("the cut start returned %v, want the runtime's word that it made no process", err)
		}
		var clears cutStartClears
		settled, err := h.m.SettleCutStart(h.ctx, 1, clears.clear)
		if err != nil || !settled || len(clears.generations) != 1 || clears.generations[0] != 1 || clears.tokens[0] != h.token {
			t.Fatalf("SettleCutStart(1) = %t, %v, clearing %v of %v; want generation 1 of %s cleared once", settled, err, clears.generations, clears.tokens, h.token)
		}
	})

	t.Run("its cut at an older generation leaves the newer start running", func(t *testing.T) {
		t.Parallel()
		c := queuedClaim()
		c.Generation = 1
		h := newHarnessOf(t, c)
		done, release := heldTaskStart(t, h, cutBeforeAnyProcess)
		if _, cut := h.m.CutStartShort(1, why); cut {
			t.Fatal("the release's cut of the generation it read, 1, cut the newer start at generation 2")
		}
		select {
		case err := <-done:
			t.Fatalf("the newer start returned %v while the older generation's cut was refused, want it still in flight", err)
		case <-time.After(200 * time.Millisecond):
		}
		close(release)
		if err := testwait.Receive(t, "the newer start", done); err != nil {
			t.Fatalf("the newer start returned %v, want it started", err)
		}
		if got := h.m.Claim(); got.Generation != 2 || got.Locator == nil {
			t.Fatalf("the claim after the newer start is at generation %d with locator %+v, want generation 2 with its process", got.Generation, got.Locator)
		}
		var clears cutStartClears
		if settled, err := h.m.SettleCutStart(h.ctx, 1, clears.clear); settled || err != nil || len(clears.generations) != 0 {
			t.Fatalf("SettleCutStart(1) after the refused cut = %t, %v, clearing %v; want nothing settled", settled, err, clears.generations)
		}
	})

	t.Run("a start another cause cut leaves no evidence, even with no process made", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, queuedClaim())
		done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
		if !h.m.stopStart("an end of the claim's session is waiting for its start", nil) {
			t.Fatal("the end did not reach the start in flight")
		}
		testwait.Receive(t, "the start the end cut", done)
		var clears cutStartClears
		if settled, err := h.m.SettleCutStart(h.ctx, 1, clears.clear); settled || err != nil || len(clears.generations) != 0 {
			t.Fatalf("SettleCutStart(1) after a cut that was not the release's = %t, %v, clearing %v; want nothing settled", settled, err, clears.generations)
		}
	})

	t.Run("its cut after the start went out to the runtime leaves no evidence", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, queuedClaim())
		done, _ := heldTaskStart(t, h, cutAfterTheStartWentOut)
		if _, cut := h.m.CutStartShort(1, why); !cut {
			t.Fatal("the release's cut did not reach the start in flight")
		}
		if err := testwait.Receive(t, "the start cut after it went out", done); err == nil || errors.Is(err, runtime.ErrNoProcessStarted) {
			t.Fatalf("the start returned %v, want a failure that does not say it made no process", err)
		}
		var clears cutStartClears
		if settled, err := h.m.SettleCutStart(h.ctx, 1, clears.clear); settled || err != nil || len(clears.generations) != 0 {
			t.Fatalf("SettleCutStart(1) after a cut that came after the start went out = %t, %v, clearing %v; want nothing settled", settled, err, clears.generations)
		}
	})

	t.Run("its end reaches no start that began again at the same generation", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, queuedClaim())
		done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
		attempt, cut := h.m.CutStartShort(1, why)
		if !cut {
			t.Fatal("the release's cut at generation 1 did not reach the start in flight at generation 1")
		}
		testwait.Receive(t, "the cut start", done)
		again, ends := h.m.startable(h.ctx)
		defer ends()
		h.m.nameStart()
		endErr := h.m.Handle(h.ctx, RequestEnd{Claim: h.token, Reason: why, CutsTurn: true, ProjectRelease: true, StartAttempt: attempt})
		if err := context.Cause(again); err != nil {
			t.Fatalf("the release's end (%v) cut the second start at generation 1 by %v, want it in flight, since the release cut the start before it", endErr, err)
		}
		if got := h.m.Claim(); got.State != StateLaunching || got.ProjectReleaseStopped {
			t.Fatalf("the release's end (%v) left the claim %s with projectReleaseStopped %t, want the second start at generation 1 still launching", endErr, got.State, got.ProjectReleaseStopped)
		}
	})

	t.Run("its end reaches no start that began again before that start took its generation", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, queuedClaim())
		done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
		attempt, cut := h.m.CutStartShort(1, why)
		if !cut {
			t.Fatal("the release's cut at generation 1 did not reach the start in flight at generation 1")
		}
		testwait.Receive(t, "the cut start", done)
		again, ends := h.m.startable(h.ctx)
		defer ends()
		endErr := h.m.Handle(h.ctx, RequestEnd{Claim: h.token, Reason: why, CutsTurn: true, ProjectRelease: true, StartAttempt: attempt})
		if err := context.Cause(again); err != nil {
			t.Fatalf("the release's end (%v) cut a second start that had not yet taken its generation by %v, want it in flight, since the release cut the start before it", endErr, err)
		}
		if got := h.m.Claim(); got.State != StateLaunching || got.ProjectReleaseStopped {
			t.Fatalf("the release's end (%v) left the claim %s with projectReleaseStopped %t, want the second start still launching", endErr, got.State, got.ProjectReleaseStopped)
		}
	})

	for _, again := range []struct {
		name  string
		marks bool
	}{
		{"its end reaches no start that began again and took its generation after the end checked its attempt", true},
		{"its end reaches no start that began again after the end checked its attempt and has not yet taken its generation", false},
	} {
		t.Run(again.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			type begun struct {
				starting context.Context
				ends     func()
			}
			gap := make(chan begun, 1)
			h.deps.BeforeStartCut = func(context.Context, RequestEnd) {
				starting, ends := h.m.startable(h.ctx)
				if again.marks {
					h.m.nameStart()
				}
				gap <- begun{starting, ends}
			}
			if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())
			done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
			attempt, cut := h.m.CutStartShort(1, why)
			if !cut {
				t.Fatal("the release's cut at generation 1 did not reach the start in flight at generation 1")
			}
			testwait.Receive(t, "the cut start", done)
			endErr := h.m.Handle(h.ctx, RequestEnd{Claim: h.token, Reason: why, CutsTurn: true, ProjectRelease: true, StartAttempt: attempt})
			var second begun
			select {
			case second = <-gap:
			default:
				t.Fatalf("the release's end (%v) never came between its check of the start it names and its cut, so this case tests nothing", endErr)
			}
			defer second.ends()
			if err := context.Cause(second.starting); err != nil {
				t.Fatalf("the release's end (%v) cut the start that began after it checked its attempt, by %v; want that start in flight, since the release cut only the start before it", endErr, err)
			}
			if got := h.m.Claim(); got.State != StateLaunching || got.ProjectReleaseStopped {
				t.Fatalf("the release's end (%v) left the claim %s with projectReleaseStopped %t, want the start that began after its check still launching", endErr, got.State, got.ProjectReleaseStopped)
			}
		})
	}

	t.Run("its evidence settles no start that began again at the same generation", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, queuedClaim())
		done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
		if _, cut := h.m.CutStartShort(1, why); !cut {
			t.Fatal("the release's cut at generation 1 did not reach the start in flight at generation 1")
		}
		testwait.Receive(t, "the cut start", done)
		_, ends := h.m.startable(h.ctx)
		defer ends()
		h.m.nameStart()
		var clears cutStartClears
		if settled, err := h.m.SettleCutStart(h.ctx, 1, clears.clear); settled || err != nil || len(clears.generations) != 0 {
			t.Fatalf("SettleCutStart(1) with a second start at generation 1 = %t, %v, clearing %v; want nothing settled", settled, err, clears.generations)
		}
	})

	t.Run("its evidence proves no start that began again at the same generation", func(t *testing.T) {
		t.Parallel()
		h := newBareHarness(t)
		unanswered := errors.New("the launcher of the second start has not reported its process")
		h.deps.Runtime = &findingRuntime{Runtime: h.rt, find: func(claim.Token, uint64) (runtime.Locator, bool, error) {
			return runtime.Locator{}, false, unanswered
		}}
		if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
			t.Fatal(err)
		}
		h.start(queuedClaim())
		done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
		if _, cut := h.m.CutStartShort(1, why); !cut {
			t.Fatal("the release's cut at generation 1 did not reach the start in flight at generation 1")
		}
		testwait.Receive(t, "the cut start", done)
		_, ends := h.m.startable(h.ctx)
		defer ends()
		h.m.nameStart()
		if got := h.m.UnprovenLaunch(h.ctx); !strings.Contains(got, unanswered.Error()) {
			t.Fatalf("UnprovenLaunch of the second start at generation 1 = %q, want the runtime's refusal: the release's cut proved only the start before it", got)
		}
	})

	t.Run("its evidence clears no successor", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, queuedClaim())
		done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
		if _, cut := h.m.CutStartShort(1, why); !cut {
			t.Fatal("the release's cut did not reach the start in flight")
		}
		testwait.Receive(t, "the cut start", done)
		if released, err := h.m.ReleaseUnfinishedLaunchAt(h.ctx, 1); err != nil || !released {
			t.Fatalf("ReleaseUnfinishedLaunchAt(1) = %t, %v, want the cut launch queued", released, err)
		}
		h.rt.OnSpawn = nil
		if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil {
			t.Fatalf("the successor's start returned %v, want it started", err)
		}
		if got := h.m.Claim(); got.Generation != 2 || got.Locator == nil {
			t.Fatalf("the successor is at generation %d with locator %+v, want generation 2 with its process", got.Generation, got.Locator)
		}
		var clears cutStartClears
		for _, generation := range []uint64{1, 2} {
			if settled, err := h.m.SettleCutStart(h.ctx, generation, clears.clear); settled || err != nil {
				t.Fatalf("SettleCutStart(%d) with a live successor = %t, %v; want nothing settled", generation, settled, err)
			}
		}
		if len(clears.generations) != 0 {
			t.Fatalf("the settle cleared %v with a live successor, want nothing", clears.generations)
		}
	})
}

func TestAReleaseEndsAStartItCutWhileTheOldProcessStops(t *testing.T) {
	t.Parallel()
	const why = "the project release stops it to delete its pod"
	h := newHarness(t)
	h.launch()
	h.m.deps.PluginContract = 24
	h.m.deps.PluginRelaunchable = true
	h.rt.OnSpawn = func(ctx context.Context) error {
		if ctx.Err() != nil {
			return cutBeforeAnyProcess(ctx)
		}
		return nil
	}
	var attempt string
	stopped, cut := false, false
	h.rt.HoldStop(func(runtime.Locator) {
		if !stopped {
			stopped = true
			attempt, cut = h.m.CutStartShort(h.m.Published().Generation, why)
		}
	})
	answered, written, done := h.m.HandleAnswering(h.ctx, RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: 1,
	})
	testwait.Receive(t, "the early answer", answered)
	written()
	testwait.Receive(t, "the relaunch's decision to end", done)
	if !cut {
		t.Fatal("the release's cut did not reach the relaunch while it stopped the old process")
	}

	endErr := h.m.Handle(h.ctx, RequestEnd{Claim: h.token, Reason: why, CutsTurn: true, ProjectRelease: true, StartAttempt: attempt})
	if c := h.m.Claim(); c.State != StateQueued || !c.ProjectReleaseStopped {
		t.Fatalf("the release's end (%v) left the claim %s with projectReleaseStopped %t; want it queued and stopped by the release, since the end names the start the release cut",
			endErr, c.State, c.ProjectReleaseStopped)
	}
}

func TestAReleaseEndsAStartItCutWhileItWaitedForItsPod(t *testing.T) {
	t.Parallel()
	const why = "the project release stops it to delete its pod"
	h := podHarness(t, "")
	first, second := h.endedPodRole(claim.RoleArchitect), h.endedPodRole(claim.RoleImplementer)
	h.runs(second)
	replaced := *second.m.View().Claim.Locator
	h.mustPostTo(first.m, RequestSpawn{Claim: first.token, Exempt: true})
	h.wantStarts(first.token, 1)
	var attempt string
	stopped, cut := false, false
	h.rt.HoldStop(func(runtime.Locator) {
		if !stopped {
			stopped = true
			attempt, cut = second.m.CutStartShort(second.m.Published().Generation, why)
		}
	})
	h.parks(second, RuntimeObservation{Observation: runtime.Observation{Locator: replaced, Kind: runtime.StaleAddress, At: h.clock.Now()}}, 1)
	if !cut {
		t.Fatal("the release's cut did not reach the relaunch while it stopped the old process at its pod's gate")
	}

	h.loadEnds(first)
	h.wantGrantedStart(second, 2)
	endErr := h.postTo(second.m, RequestEnd{Claim: second.token, Reason: why, CutsTurn: true, ProjectRelease: true, StartAttempt: attempt})
	if c := second.m.Claim(); c.State != StateQueued || !c.ProjectReleaseStopped {
		t.Fatalf("the release's end (%v) left the claim %s with projectReleaseStopped %t; want it queued and stopped by the release, since the start its pod's gate let out is the one the release cut",
			endErr, c.State, c.ProjectReleaseStopped)
	}
}
