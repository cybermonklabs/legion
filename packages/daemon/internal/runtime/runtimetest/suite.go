package runtimetest

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Fixture gives each harness its own runtime and test agents. Spec must return
// the same claim for a role across generations, with a fresh boot token for each.
// AwaitStarted waits for the agent a spawn started and returns the harness that
// agent actually is, read from what the runtime launched, not from the request.
type Fixture struct {
	Runtime      runtime.Runtime
	Spec         func(role claim.Role, generation uint64) runtime.SpawnSpec
	AwaitStarted func(runtime.SpawnSpec, runtime.Locator) runtime.Backend
	CheckFrozen  func(context.Context, runtime.Locator, bool) error
	StopGrace    time.Duration
}

// Run checks the role lifecycle with each harness: start a tester and an implementer, stop the
// tester, replace it with a new incarnation of the same claim, fence the old incarnation, and
// freeze and thaw where the runtime implements runtime.Freezer. Controls checks that the same
// steps catch each planted fault. Call each from a top-level test of its own, so that a sharded
// target can run them in deadlines of their own.
func Run(t *testing.T, factory func(*testing.T, runtime.Backend) Fixture) {
	t.Helper()
	for _, backend := range []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude} {
		t.Run(string(backend), func(t *testing.T) {
			t.Parallel()
			lifecycle(t, factory(t, backend), backend, "")
		})
	}
}

// Controls requires Run's steps to fail at the intended assertion under each fault of controls.
// Each fault runs in a child process of this test binary, and the children run at the same time.
// In a child, -runtimetest.fault names the fault, and Controls runs the lifecycle with it.
func Controls(t *testing.T, factory func(*testing.T, runtime.Backend) Fixture) {
	t.Helper()
	planted := *suiteFault
	if planted != "" && !slices.ContainsFunc(controls, func(c control) bool { return c.fault == planted }) {
		t.Fatalf("unknown runtime suite control fault %q", planted)
	}
	for _, c := range controls {
		t.Run(c.fault, func(t *testing.T) {
			t.Parallel()
			switch planted {
			case "":
				checkSuiteControl(t, c.fault, c.backend, c.want)
			case c.fault:
				t.Run(string(c.backend), func(t *testing.T) {
					lifecycle(t, factory(t, c.backend), c.backend, c.fault)
				})
			}
		})
	}
}

func lifecycle(t *testing.T, f Fixture, backend runtime.Backend, fault string) {
	t.Helper()
	freezer, canFreeze := f.Runtime.(runtime.Freezer)
	if !canFreeze && f.CheckFrozen != nil {
		t.Fatal("fixture supplies CheckFrozen but its runtime does not implement Freezer")
	}
	f.Runtime = withFault(f.Runtime, fault)
	ctx := testwait.Context(t)
	first := spawn(t, ctx, f, backend, claim.RoleTester, 1)
	peer := spawn(t, ctx, f, backend, claim.RoleImplementer, 1)
	observeLive(t, ctx, f.Runtime, f.StopGrace, first, peer)

	stop(t, ctx, f.Runtime, first)
	awaitStopped(t, ctx, f.Runtime, first)
	next := spawn(t, ctx, f, backend, claim.RoleTester, 2)
	if first.Claim != next.Claim || first.Incarnation == next.Incarnation {
		t.Fatalf("replacement = %s/%s, want claim %s with a new incarnation (old %s)", next.Claim, next.Incarnation, first.Claim, first.Incarnation)
	}
	awaitStopped(t, ctx, f.Runtime, first)
	stop(t, ctx, f.Runtime, first)
	holdAlive(t, ctx, f.Runtime, f.StopGrace, "a stop of the replaced incarnation", next, peer)
	observeLive(t, ctx, f.Runtime, f.StopGrace, next, peer)
	if canFreeze {
		freezeAndThaw(t, ctx, f, freezer, next)
		holdAlive(t, ctx, f.Runtime, f.StopGrace, "a thaw", next, peer)
		observeLive(t, ctx, f.Runtime, f.StopGrace, next, peer)
	}
}

func freezeAndThaw(t *testing.T, ctx context.Context, f Fixture, freezer runtime.Freezer, loc runtime.Locator) {
	t.Helper()
	if f.CheckFrozen == nil {
		t.Fatal("runtime implements Freezer but the fixture cannot observe whether the place is frozen")
	}
	if err := freezer.Freeze(ctx, loc); err != nil {
		t.Fatalf("freeze place of %s: %v", loc.Claim, err)
	}
	frozenErr := f.CheckFrozen(ctx, loc, true)
	if err := freezer.Thaw(ctx, loc); err != nil {
		t.Fatalf("thaw place of %s: %v (frozen check: %v)", loc.Claim, err, frozenErr)
	}
	if frozenErr != nil {
		t.Fatalf("place of %s did not freeze: %v", loc.Claim, frozenErr)
	}
	if err := f.CheckFrozen(ctx, loc, false); err != nil {
		t.Fatalf("place of %s did not thaw: %v", loc.Claim, err)
	}
}

func spawn(t *testing.T, ctx context.Context, f Fixture, backend runtime.Backend, role claim.Role, generation uint64) runtime.Locator {
	t.Helper()
	spec := f.Spec(role, generation)
	spec.Backend = backend
	loc, err := f.Runtime.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("spawn %s generation %d: %v", role, generation, err)
	}
	if loc.Claim != spec.Claim || loc.Incarnation == "" {
		t.Fatalf("spawn %s generation %d: got locator %+v, want claim %s and a nonempty incarnation", role, generation, loc, spec.Claim)
	}
	if f.AwaitStarted == nil {
		t.Fatal("the fixture cannot report which harness its runtime started")
	}
	if started := f.AwaitStarted(spec, loc); started != backend {
		t.Fatalf("spawn %s generation %d started harness %s, want %s", role, generation, started, backend)
	}
	return loc
}

func stop(t *testing.T, ctx context.Context, rt runtime.Runtime, loc runtime.Locator) {
	t.Helper()
	if err := rt.Stop(ctx, loc); err != nil {
		t.Fatalf("stop %s/%s: %v", loc.Claim, loc.Incarnation, err)
	}
}

func awaitStopped(t *testing.T, ctx context.Context, rt runtime.Runtime, loc runtime.Locator) {
	t.Helper()
	testwait.Until(t, "probe of stopped incarnation "+loc.Incarnation, func() (runtime.Observation, bool) {
		obs, err := rt.Probe(ctx, loc)
		if err != nil {
			t.Fatalf("probe stopped %s/%s: %v", loc.Claim, loc.Incarnation, err)
		}
		if !reflect.DeepEqual(obs.Locator, loc) {
			t.Fatalf("probe relabelled stopped %s/%s as %s/%s", loc.Claim, loc.Incarnation, obs.Locator.Claim, obs.Locator.Incarnation)
		}
		return obs, obs.Kind == runtime.Gone || obs.Kind == runtime.NotRecordedProcess
	})
}

// observeLive waits for each locator's Alive report, then keeps reading the watch through the
// runtime's stop grace, so a stale report sent just after the expected ones is still checked.
func observeLive(t *testing.T, ctx context.Context, rt runtime.Runtime, grace time.Duration, locators ...runtime.Locator) {
	t.Helper()
	watch, cancel := context.WithCancel(ctx)
	defer cancel()
	out, err := rt.Observe(watch)
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	want, pending := make(map[claim.Token]runtime.Locator), make(map[claim.Token]string)
	for _, loc := range locators {
		want[loc.Claim] = loc
		pending[loc.Claim] = loc.Incarnation
	}
	for len(pending) != 0 {
		select {
		case <-ctx.Done():
			t.Fatalf("observe did not report live locators %v: %v", pending, ctx.Err())
		case obs, ok := <-out:
			if !ok {
				t.Fatalf("observe closed before reporting live locators %v", pending)
			}
			if checkLiveObservation(t, want, obs) {
				delete(pending, obs.Locator.Claim)
			}
		}
	}
	settled := time.NewTimer(grace)
	defer settled.Stop()
	for observing := true; observing; {
		select {
		case <-ctx.Done():
			t.Fatalf("observe after the live reports: %v", ctx.Err())
		case <-settled.C:
			observing = false
		case obs, ok := <-out:
			if !ok {
				t.Fatalf("observe closed within the stop grace after reporting the live locators")
			}
			checkLiveObservation(t, want, obs)
		}
	}
	cancel()
	for {
		select {
		case <-ctx.Done():
			t.Fatalf("observe did not close after cancellation: %v", ctx.Err())
		case obs, ok := <-out:
			if !ok {
				return
			}
			checkLiveObservation(t, want, obs)
		}
	}
}

func checkLiveObservation(t *testing.T, want map[claim.Token]runtime.Locator, obs runtime.Observation) bool {
	t.Helper()
	loc, watching := want[obs.Locator.Claim]
	if !watching {
		t.Fatalf("observe reported an unknown claim %s", obs.Locator.Claim)
	}
	if obs.Kind != runtime.Alive {
		if obs.Locator.Incarnation == loc.Incarnation && (obs.Kind == runtime.Gone || obs.Kind == runtime.NotRecordedProcess) {
			t.Fatalf("observe reported live %s/%s as %s: %s", loc.Claim, loc.Incarnation, obs.Kind, obs.Detail)
		}
		return false
	}
	if !reflect.DeepEqual(obs.Locator, loc) {
		t.Fatalf("observe reported the wrong live incarnation for %s: got %s, want %s", loc.Claim, obs.Locator.Incarnation, loc.Incarnation)
	}
	return true
}

func holdAlive(t *testing.T, ctx context.Context, rt runtime.Runtime, grace time.Duration, after string, locators ...runtime.Locator) {
	t.Helper()
	probe := func() {
		for _, loc := range locators {
			obs, err := rt.Probe(ctx, loc)
			if err != nil {
				t.Fatalf("probe %s/%s after %s: %v", loc.Claim, loc.Incarnation, after, err)
			}
			if !reflect.DeepEqual(obs.Locator, loc) {
				t.Fatalf("probe relabelled %s/%s as %s/%s", loc.Claim, loc.Incarnation, obs.Locator.Claim, obs.Locator.Incarnation)
			}
			if obs.Kind == runtime.Gone || obs.Kind == runtime.NotRecordedProcess {
				t.Fatalf("%s ended %s/%s: %s: %s", after, loc.Claim, loc.Incarnation, obs.Kind, obs.Detail)
			}
		}
	}
	probe()
	if grace <= 0 {
		probe()
		return
	}
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for the live locators to outlast the grace after %s: %v", after, ctx.Err())
		case <-tick.C:
			probe()
		case <-deadline.C:
			probe()
			return
		}
	}
}
