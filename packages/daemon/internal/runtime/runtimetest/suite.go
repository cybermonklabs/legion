package runtimetest

import (
	"context"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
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

// Run checks the role lifecycle with one harness: start a tester and an implementer, stop the
// tester, replace it with a new incarnation of the same claim, fence the old incarnation, and
// freeze and thaw where the runtime implements runtime.Freezer. Control checks that the same
// steps catch a planted fault. Call Run for each harness, and Control for each Fault, each from a
// top-level test of its own, and give the Bazel target a shard for each such test, so that each
// has a deadline that no other test shares: under Bazel, a test process that runs a second suite
// test fails it. The lifecycle runs in a child process of this test binary, as a control's does,
// so that its waits keep childMargin before its deadline, not testwait.Margin's 30 s.
func Run(t *testing.T, factory func(*testing.T, runtime.Backend) Fixture, backend runtime.Backend) {
	t.Helper()
	aloneInProcess(t)
	if *suiteChild {
		lifecycle(t, factory(t, backend), backend, nil)
		return
	}
	out, err := runChild(t, "", "-test.v")
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+" (") {
		t.Fatalf("runtime suite %s in a child process: want a pass of %s, got %v\n%s", backend, t.Name(), err, out)
	}
	t.Logf("runtime suite %s passed in a child process:\n%s", backend, out)
}

// Control requires Run's steps to fail at the intended assertion under fault. It runs the lifecycle
// with the fault in a child process of this test binary, which runs only this test.
func Control(t *testing.T, factory func(*testing.T, runtime.Backend) Fixture, fault Fault) {
	t.Helper()
	aloneInProcess(t)
	i := slices.IndexFunc(controls, func(c control) bool { return c.fault == fault })
	if i < 0 {
		t.Fatalf("unknown runtime suite control fault %q", fault)
	}
	c := controls[i]
	if *suiteChild {
		t.Run(string(c.backend), func(t *testing.T) {
			lifecycle(t, factory(t, c.backend), c.backend, c.plant)
		})
		return
	}
	checkSuiteControl(t, c)
}

var suiteProcess struct {
	sync.Mutex
	test string
}

func aloneInProcess(t *testing.T) {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") == "" {
		return
	}
	suiteProcess.Lock()
	defer suiteProcess.Unlock()
	switch suiteProcess.test {
	case "":
		suiteProcess.test = t.Name()
	case t.Name():
		t.Fatalf("runtime suite test %s runs a second time in one Bazel test process, so its runs share its deadline: run each suite test once in a process, with no -test.count above 1", t.Name())
	default:
		t.Fatalf("runtime suite tests %s and %s run in one Bazel test process, so they share its deadline: give the target a shard for each suite test, with the suite's tests next to each other in the binary's list, or narrow a name filter to one suite test", suiteProcess.test, t.Name())
	}
}

func lifecycle(t *testing.T, f Fixture, backend runtime.Backend, plant func(trackedRuntime) runtime.Runtime) {
	t.Helper()
	freezer, canFreeze := f.Runtime.(runtime.Freezer)
	if !canFreeze && f.CheckFrozen != nil {
		t.Fatal("fixture supplies CheckFrozen but its runtime does not implement Freezer")
	}
	if plant != nil {
		f.Runtime = plant(trackedRuntime{Runtime: f.Runtime})
		if planted, ok := f.Runtime.(runtime.Freezer); ok {
			freezer = planted
		}
	}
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
			if err := ctx.Err(); err != nil {
				t.Fatalf("observe after the live reports: %v", err)
			}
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
			if err := ctx.Err(); err != nil {
				t.Fatalf("waiting for the live locators to outlast the grace after %s: %v", after, err)
			}
			probe()
			return
		}
	}
}
