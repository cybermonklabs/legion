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
	StopGrace    time.Duration
	// ReplacesLive says that the runtime ends a role's running generation itself when it spawns
	// the next one, as a role launcher runs one generation at a time. The lifecycle then spawns the
	// replacement while the first generation runs, with no stop of its own, and requires the first
	// to end. Where ReplacesLive is false, the lifecycle stops the first generation before it spawns
	// the replacement.
	ReplacesLive bool
	// Suspend and Resume suspend and resume the place of a locator with its processes, as the
	// runtime's own operations do. CheckSuspended reports whether that place is suspended, as
	// suspended says, read outside the runtime. A fixture whose runtime cannot suspend a place sets
	// none of the three.
	Suspend        func(context.Context, runtime.Locator) error
	Resume         func(context.Context, runtime.Locator) error
	CheckSuspended func(ctx context.Context, loc runtime.Locator, suspended bool) error
	// Plant, where it is set, plants a control's fault in the fixture's own parts, and returns the
	// failure that the lifecycle must then show. It returns false for a fault that it leaves to
	// the suite's own plant.
	Plant func(Fault) (want string, planted bool)
}

// Run checks the role lifecycle with one harness: start a tester and an implementer, replace the
// tester with a new incarnation of the same claim (after a stop of its own, unless the fixture
// ReplacesLive), fence the old incarnation, and suspend and resume the replacement's place where
// the fixture can. Control checks that the same steps catch a planted fault. Call Run for each
// harness, and Control for each Fault, each from a top-level test of its own, and give the Bazel
// target a shard for each such test, so that each has a deadline that no other test shares: under
// Bazel, a test process that runs a second suite test fails it. The lifecycle runs in a child
// process of this test binary, as a control's does, so that its waits keep childMargin before its
// deadline, not testwait.Margin's 30 s.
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
			lifecycle(t, factory(t, c.backend), c.backend, &c)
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

func lifecycle(t *testing.T, f Fixture, backend runtime.Backend, c *control) {
	t.Helper()
	suspends := f.Suspend != nil || f.Resume != nil || f.CheckSuspended != nil
	if suspends && (f.Suspend == nil || f.Resume == nil || f.CheckSuspended == nil) {
		t.Fatal("the fixture sets some of Suspend, Resume and CheckSuspended, not all three")
	}
	if c != nil {
		plantFault(t, &f, *c)
	}
	ctx := testwait.Context(t)
	first := spawn(t, ctx, f, backend, claim.RoleTester, 1)
	peer := spawn(t, ctx, f, backend, claim.RoleImplementer, 1)
	observeLive(t, ctx, f.Runtime, f.StopGrace, first, peer)

	if !f.ReplacesLive {
		stop(t, ctx, f.Runtime, first)
		awaitStopped(t, ctx, f.Runtime, first)
	}
	next := spawn(t, ctx, f, backend, claim.RoleTester, 2)
	if first.Claim != next.Claim || first.Incarnation == next.Incarnation {
		t.Fatalf("replacement = %s/%s, want claim %s with a new incarnation (old %s)", next.Claim, next.Incarnation, first.Claim, first.Incarnation)
	}
	awaitStopped(t, ctx, f.Runtime, first)
	stop(t, ctx, f.Runtime, first)
	holdAlive(t, ctx, f.Runtime, f.StopGrace, "a stop of the replaced incarnation", next, peer)
	observeLive(t, ctx, f.Runtime, f.StopGrace, next, peer)
	if suspends {
		suspendAndResume(t, ctx, f, next)
		holdAlive(t, ctx, f.Runtime, f.StopGrace, "a resume", next, peer)
		observeLive(t, ctx, f.Runtime, f.StopGrace, next, peer)
	}
}

// suspendAndResume suspends the place of loc and resumes it. It requires the place to be
// suspended between the two calls, and running after them.
func suspendAndResume(t *testing.T, ctx context.Context, f Fixture, loc runtime.Locator) {
	t.Helper()
	if err := f.Suspend(ctx, loc); err != nil {
		t.Fatalf("suspend the place of %s: %v", loc.Claim, err)
	}
	suspendedErr := f.CheckSuspended(ctx, loc, true)
	if err := f.Resume(ctx, loc); err != nil {
		t.Fatalf("resume the place of %s: %v (suspended check: %v)", loc.Claim, err, suspendedErr)
	}
	if suspendedErr != nil {
		t.Fatalf("the place of %s did not suspend: %v", loc.Claim, suspendedErr)
	}
	if err := f.CheckSuspended(ctx, loc, false); err != nil {
		t.Fatalf("the place of %s did not resume: %v", loc.Claim, err)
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
