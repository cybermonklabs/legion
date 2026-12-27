package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type runsUntilStopped struct {
	*fake.Runtime
	mu      sync.Mutex
	running runtime.Locator
	stopped bool
}

func (r *runsUntilStopped) Stop(ctx context.Context, loc runtime.Locator) error {
	err := r.Runtime.Stop(ctx, loc)
	r.mu.Lock()
	r.stopped = r.stopped || (err == nil && loc == r.running)
	r.mu.Unlock()
	return err
}

func (r *runsUntilStopped) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	running := prev != nil && *prev == r.running && !r.stopped
	r.mu.Unlock()
	if running {
		return runtime.Locator{}, fmt.Errorf("resume %s: its previous incarnation %s is still running", spec.Claim, prev.Incarnation)
	}
	return r.Runtime.Resume(ctx, prev, spec)
}

func (h *harness) liveUntilStopped() (runtime.Locator, uint64) {
	h.t.Helper()
	live := h.locator()
	h.m.deps.Runtime = &runsUntilStopped{Runtime: h.rt, running: live}
	return live, h.generation()
}

func (h *harness) resumeOf(generation uint64) (int, []fake.Call) {
	calls := h.rt.Calls()
	for i, call := range calls {
		if call.Method == "Resume" && call.Spec.Claim == h.token && call.Spec.Generation == generation {
			return i, calls
		}
	}
	return -1, calls
}

func suspendsOf(calls []fake.Call, loc runtime.Locator) int {
	n := 0
	for _, call := range calls {
		if call.Method == "Stop" && call.Locator == loc {
			n++
		}
	}
	return n
}

func (h *harness) wantStoppedOnceBeforeItsResume(live runtime.Locator, generation uint64, want Budgets) {
	h.t.Helper()
	h.wantState(StateLaunching)
	if got := h.generation(); got != generation+1 {
		h.t.Errorf("the replacement left the claim at generation %d, want %d: one launch over the process it let go", got, generation+1)
	}
	h.wantBudgets(want)
	at, calls := h.resumeOf(generation + 1)
	if at < 0 {
		h.t.Fatalf("no Resume started generation %d (calls: %v)", generation+1, h.rt.Methods())
	}
	if prev := calls[at].Previous; prev == nil || *prev != live {
		h.t.Errorf("generation %d resumed over %+v, want the process the claim ran, %+v", generation+1, prev, live)
	}
	if before, after := suspendsOf(calls[:at], live), suspendsOf(calls[at+1:], live); before != 1 || after != 0 {
		h.t.Errorf("the process let go was suspended %d times before its Resume and %d after, want once before and never after (calls: %v)",
			before, after, h.rt.Methods())
	}
}

// Every launch that lets its process go as one that ran an older plugin (endStalePlugin) stops
// that process before the Resume, once: the lane's refresh where it is raised and at the turn of
// the wake the pacing parked it on, the project controller's mid-turn relaunch, the first stale
// re-registration's uncharged relaunch, and the charged relaunch of a registration still stale
// after it. The runtime holds the process running until it is stopped (runsUntilStopped), so a
// launch that resumed over it unstopped would fail that start, be charged a launch failure and
// move the claim two generations, which is what each row reads: one generation, and no charge
// but the one the charged registration makes by rule.
func TestAStalePluginReplacementStopsTheProcessItLetsGoBeforeItsResume(t *testing.T) {
	t.Parallel()
	t.Run("lane-at-once", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.m.deps.PluginContract = refreshContract
		h.reportActivity()
		live, generation := h.liveUntilStopped()

		h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

		h.wantStoppedOnceBeforeItsResume(live, generation, Budgets{})
	})

	t.Run("lane-at-its-wake", func(t *testing.T) {
		h, waiting := refreshParkedIdle(t)
		live, generation := h.liveUntilStopped()
		if n := suspendsOf(h.rt.Calls(), live); n != 0 {
			t.Fatalf("the parked refresh suspended its process %d times, want none before its turn", n)
		}

		h.advance(waiting.At.Sub(h.clock.Now()))

		h.wantStoppedOnceBeforeItsResume(live, generation, Budgets{})
	})

	t.Run("controller-mid-turn", func(t *testing.T) {
		h := newBareHarness(t)
		c := controllerClaim()
		h.token = c.Token
		if _, err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(c)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: controllerStart})
		h.must(StreamTurnStart{Claim: h.token})
		h.m.deps.PluginContract = refreshContract
		live, generation := h.liveUntilStopped()

		h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

		h.wantStoppedOnceBeforeItsResume(live, generation, Budgets{})
	})

	t.Run("reregistration", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.m.deps.PluginContract = refreshContract
		h.m.deps.PluginRelaunchable = true
		h.reportActivity()
		live, generation := h.liveUntilStopped()

		wantStaleRefusal(t, h.handle(RequestRegister{Claim: h.token, Generation: generation, Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract}))

		h.wantStoppedOnceBeforeItsResume(live, generation, Budgets{})
	})

	t.Run("charged-registration", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.m.deps.PluginContract = refreshContract
		h.m.deps.PluginRelaunchable = true
		h.reportActivity()
		wantStaleRefusal(t, h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract}))
		h.connect()
		if c := h.claim(); c.PluginRelaunchFor != refreshContract {
			t.Fatalf("the claim after its uncharged relaunch is marked for %d, want %d", c.PluginRelaunchFor, refreshContract)
		}
		live, generation := h.liveUntilStopped()

		wantStaleRefusal(t, h.handle(RequestRegister{Claim: h.token, Generation: generation, Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract}))

		h.wantStoppedOnceBeforeItsResume(live, generation, Budgets{LaunchFailures: 1})
	})
}

// A try of the replacement that the project's pause meets after its write is held, and the hold
// stops the process it let go (pauseHeldTry, stopLetGo); the try the pause's end lets out then
// starts over that stopped process with no second stop (heldTryWake). The pause begins
// as the pacing lets the replacement out, past its pause check (countedPacer, as
// TestALaunchPastThePauseCheckWhenThePauseBeginsStartsNothing stages it).
func TestAStalePluginReplacementThePauseHoldsStopsItsProcessOnce(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	h, flag := pauseHarness(t, queuedClaim())
	pacer, _ := countedPacer(h.deps.Clock, wakepace.New(0, 1, nil), func() {
		if armed.CompareAndSwap(true, false) {
			flag.set(7)
		}
	})
	h.deps.WakePace = WakePace{Pacer: pacer, Rate: wakeRate, Burst: 1, Interval: time.Minute / wakeRate}
	h.start(queuedClaim())
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract
	h.reportActivity()
	live, _ := h.liveUntilStopped()
	armed.Store(true)

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.wantStarts(h.token, 1)
	if n := suspendsOf(h.rt.Calls(), live); n != 1 {
		t.Fatalf("the try the pause held suspended the process it let go %d times, want once", n)
	}
	flag.set(0)
	h.advance(0)

	h.wantStarts(h.token, 2)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	calls := h.rt.Calls()
	at := -1
	for i, call := range calls {
		if call.Method == "Resume" && call.Spec.Claim == h.token {
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("the let-out resumed nothing (calls: %v)", h.rt.Methods())
	}
	if prev := calls[at].Previous; prev == nil || *prev != live {
		t.Errorf("the let-out resumed over %+v, want the process the claim ran, %+v", prev, live)
	}
	if before, after := suspendsOf(calls[:at], live), suspendsOf(calls[at+1:], live); before != 1 || after != 0 {
		t.Errorf("the process let go was suspended %d times before the let-out's Resume and %d after, want the hold's once (calls: %v)",
			before, after, h.rt.Methods())
	}
}

func TestAStalePluginReplacementWhosePauseStopFailedAsksToStopAgain(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	h, flag := pauseHarness(t, queuedClaim())
	pacer, _ := countedPacer(h.deps.Clock, wakepace.New(0, 1, nil), func() {
		if armed.CompareAndSwap(true, false) {
			flag.set(7)
		}
	})
	h.deps.WakePace = WakePace{Pacer: pacer, Rate: wakeRate, Burst: 1, Interval: time.Minute / wakeRate}
	h.start(queuedClaim())
	h.reach(StateIdle)
	h.m.deps.PluginContract = refreshContract
	h.reportActivity()
	live, _ := h.liveUntilStopped()
	h.rt.FailStop(errors.New("the runtime refused the stop"))
	armed.Store(true)

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.wantStarts(h.token, 1)
	if n := suspendsOf(h.rt.Calls(), live); n != 1 {
		t.Fatalf("under pause: suspended %d times, want 1 refused attempt", n)
	}
	h.rt.FailStop(nil)
	flag.set(0)
	h.advance(0)

	h.wantStarts(h.token, 2)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	calls := h.rt.Calls()
	at := -1
	for i, call := range calls {
		if call.Method == "Resume" && call.Spec.Claim == h.token {
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("the let-out resumed nothing (calls: %v)", h.rt.Methods())
	}
	if before, after := suspendsOf(calls[:at], live), suspendsOf(calls[at+1:], live); before != 2 || after != 0 {
		t.Errorf("suspended %d times before Resume and %d after, want 2 before (refused pause stop + retry) and 0 after",
			before, after)
	}
}

type failFirstStop struct {
	*runsUntilStopped
	failed atomic.Bool
	err    error
}

func (r *failFirstStop) Stop(ctx context.Context, loc runtime.Locator) error {
	if loc == r.running && r.failed.CompareAndSwap(false, true) {
		r.Runtime.FailStop(r.err)
		err := r.runsUntilStopped.Stop(ctx, loc)
		r.Runtime.FailStop(nil)
		return err
	}
	return r.runsUntilStopped.Stop(ctx, loc)
}

func TestAStalePluginReplacementParkedForItsPodAcrossAPause(t *testing.T) {
	t.Parallel()
	setupPodReplacement := func(t *testing.T) (*harness, *pauseFlag, *podRole, *podRole, runtime.Locator) {
		t.Helper()
		h := podHarness(t, "")
		flag := &pauseFlag{}
		h.deps.Paused = flag.Paused
		first := h.endedPodRole(claim.RoleArchitect)
		second := h.endedPodRole(claim.RoleImplementer)
		h.runs(second)
		c := second.m.View().Claim
		h.mustPostTo(second.m, RequestReady{Claim: second.token, Generation: c.Generation, Session: second.session})
		live := *second.m.View().Claim.Locator
		second.m.deps.Runtime = &runsUntilStopped{Runtime: h.rt, running: live}
		second.m.deps.PluginContract = refreshContract
		second.m.deps.PluginRelaunchable = true
		h.reportActivityOf(second.token, c.Generation)
		h.mustPostTo(first.m, RequestSpawn{Claim: first.token, Exempt: true})
		return h, flag, first, second, live
	}
	pauseAcrossPodGrant := func(t *testing.T, h *harness, flag *pauseFlag, first, second *podRole) {
		t.Helper()
		flag.set(7)
		h.loadEnds(first)
		testwait.Eventually(t, "the pod-granted launch to wait on the pause", func() bool {
			return pauseStopPosted(second)
		})
		testwait.Returns(t, "the pod grant's decision to return", second.m.Wait)
		flag.set(0)
		h.clock.Advance(0)
	}

	t.Run("pause-recovered-stop", func(t *testing.T) {
		h, flag, first, second, live := setupPodReplacement(t)
		h.rt.FailStop(errors.New("the runtime refused the stop"))
		h.parks(second, StalePlugin{Claim: second.token, Trigger: "sweep"}, 1)
		second.m.mu.Lock()
		unconfirmed := second.m.stopUnconfirmed
		second.m.mu.Unlock()
		if !unconfirmed {
			t.Fatal("the parked replacement did not retain the refused stop")
		}
		h.rt.FailStop(nil)
		pauseAcrossPodGrant(t, h, flag, first, second)
		h.wantGrantedStart(second, 2)
		c := second.m.View().Claim
		if c.State != StateLaunching {
			t.Fatalf("state = %s, want launching", c.State)
		}
		if c.Budgets != (Budgets{}) {
			t.Fatalf("budgets = %+v, want zero charge after stop recovered across pause", c.Budgets)
		}
		calls := h.rt.Calls()
		at := -1
		for i, call := range calls {
			if call.Method == "Resume" && call.Spec.Claim == second.token {
				at = i
			}
		}
		if at < 0 {
			t.Fatalf("no Resume for %s (calls: %v)", second.token, h.rt.Methods())
		}
		if before, after := suspendsOf(calls[:at], live), suspendsOf(calls[at+1:], live); before != 3 || after != 0 {
			t.Errorf("stops before Resume = %d, after = %d; want 3 before (pre-park + park fallback + recovered post-pause) and 0 after",
				before, after)
		}
	})

	t.Run("no-pause-keeps-start-failure-charge", func(t *testing.T) {
		h, _, first, second, live := setupPodReplacement(t)
		h.rt.FailStop(errors.New("the runtime refused the stop"))
		h.parks(second, StalePlugin{Claim: second.token, Trigger: "sweep"}, 1)
		h.rt.FailStop(nil)
		h.loadEnds(first)
		h.wantGrantedStart(second, 2)
		c := second.m.View().Claim
		if c.State != StateLaunching {
			t.Fatalf("state = %s, want launching", c.State)
		}
		if c.Budgets != (Budgets{LaunchFailures: 1}) {
			t.Fatalf("budgets = %+v, want one start-failure charge when pod grant proceeds without pause", c.Budgets)
		}
		if n := suspendsOf(h.rt.Calls(), live); n != 3 {
			t.Errorf("total stops = %d, want 3 (pre-park + park fallback + failure cleanup)", n)
		}
	})

	t.Run("fallback-park-stop-succeeds-no-duplicate", func(t *testing.T) {
		h, flag, first, second, live := setupPodReplacement(t)
		second.m.deps.Runtime = &failFirstStop{
			runsUntilStopped: &runsUntilStopped{Runtime: h.rt, running: live},
			err:              errors.New("first stop refused"),
		}
		h.parks(second, StalePlugin{Claim: second.token, Trigger: "sweep"}, 1)
		second.m.mu.Lock()
		unconfirmed := second.m.stopUnconfirmed
		second.m.mu.Unlock()
		if unconfirmed {
			t.Fatal("fallback park stop succeeded, yet stopUnconfirmed remained true")
		}
		pauseAcrossPodGrant(t, h, flag, first, second)
		h.wantGrantedStart(second, 2)
		c := second.m.View().Claim
		if c.State != StateLaunching || c.Budgets != (Budgets{}) {
			t.Fatalf("state=%s budgets=%+v, want launching with zero charge", c.State, c.Budgets)
		}
		if n := suspendsOf(h.rt.Calls(), live); n != 2 {
			t.Errorf("total stops = %d, want 2 (1 failed pre-park + 1 succeeded at park, no redundant post-pause stop)", n)
		}
	})

	t.Run("still-refused-after-pause-charges-failures", func(t *testing.T) {
		h, flag, first, second, _ := setupPodReplacement(t)
		h.rt.FailStop(errors.New("the runtime refused the stop"))
		h.parks(second, StalePlugin{Claim: second.token, Trigger: "sweep"}, 1)
		pauseAcrossPodGrant(t, h, flag, first, second)
		testwait.WithinPolling(t, helperWait(t), testwait.Poll, "still-refused replacement to fail after exhausting launch budget", func() bool {
			return second.m.View().Claim.State == StateFailed
		})
		testwait.Returns(t, "decisions to finish", second.m.Wait)
		want := Budgets{LaunchFailures: testLimits().LaunchFailures}
		if got := second.m.View().Claim.Budgets; got != want {
			t.Fatalf("budgets = %+v, want %+v when stop remains refused after pause", got, want)
		}
	})

	t.Run("non-stop-first-launch-across-pause-keeps-one-stop", func(t *testing.T) {
		var armed atomic.Bool
		h, flag := pauseHarness(t, queuedClaim())
		pacer, _ := countedPacer(h.deps.Clock, wakepace.New(0, 1, nil), func() {
			if armed.CompareAndSwap(true, false) {
				flag.set(7)
			}
		})
		h.deps.WakePace = WakePace{Pacer: pacer, Rate: wakeRate, Burst: 1, Interval: time.Minute / wakeRate}
		h.start(queuedClaim())
		h.reach(StateIdle)
		live := h.locator()
		h.rt.FailStop(errors.New("the runtime refused the stop"))
		armed.Store(true)
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: live, Kind: runtime.Gone, At: h.clock.Now()}})
		h.wantStarts(h.token, 1)
		if n := suspendsOf(h.rt.Calls(), live); n != 1 {
			t.Fatalf("under pause: stops = %d, want 1 refused attempt", n)
		}
		h.rt.FailStop(nil)
		flag.set(0)
		h.advance(0)
		h.wantStarts(h.token, 2)
		h.wantState(StateLaunching)
		if n := suspendsOf(h.rt.Calls(), live); n != 1 {
			t.Fatalf("non-stopFirst launch across pause asked Stop %d times, want 1 (must not enable stopFirst)", n)
		}
	})
}

type podGateAtStop struct {
	*fake.Runtime
	holder func() claim.Token
	mu     sync.Mutex
	held   []claim.Token
}

func (r *podGateAtStop) Stop(ctx context.Context, loc runtime.Locator) error {
	holder := r.holder()
	r.mu.Lock()
	r.held = append(r.held, holder)
	r.mu.Unlock()
	return r.Runtime.Stop(ctx, loc)
}

// The replacement stops the process it let go before its try asks the issue pod's start gate
// (launchTries). Under the Sandbox runtime that stop can wait out a launcher's reconnect (its
// Suspend's bound, the boot timeout and the termination grace), and a try that held the pod's start
// meanwhile would keep the pod's other roles from starting. So the pod's start is free when the
// stop is made, and the try is granted it at once after. A stale registration comes while the
// load of the process that registered still holds the pod, within its settle: the try ends that
// load before its stop, as the end of the process it let go, so the tester waiting behind it is
// let in first.
func TestAStalePluginReplacementStopsItsProcessBeforeItAsksItsPodsGate(t *testing.T) {
	t.Parallel()
	t.Run("load-ended", func(t *testing.T) {
		h := podHarness(t, "")
		r := h.podRole(claim.RoleImplementer, StateQueued)
		h.runs(r)
		if holder := h.podHolder(); holder != "" {
			t.Fatalf("%s holds the pod's start after the implementer's load ended, want it free", holder)
		}
		c := r.m.View().Claim
		live := *c.Locator
		h.reportActivityOf(r.token, c.Generation)
		rt := &podGateAtStop{Runtime: h.rt, holder: h.podHolder}
		r.m.deps.Runtime = rt
		r.m.deps.PluginContract = refreshContract

		h.mustPostTo(r.m, StalePlugin{Claim: r.token, Trigger: "sweep"})

		if n := suspendsOf(h.rt.Calls(), live); n != 1 {
			t.Fatalf("the replacement suspended the process it let go %d times, want once", n)
		}
		if held := rt.heldAtStops(); len(held) != 1 || held[0] != "" {
			t.Errorf("the stop of the process let go was made while %q held the pod's start, want it made before the try asked the gate", held)
		}
		h.wantStarts(r.token, 2)
		if holder := h.podHolder(); holder != r.token {
			t.Errorf("%q holds the pod's start after the replacement started, want %s: its try was granted after the stop", holder, r.token)
		}
	})

	t.Run("registration-during-load", func(t *testing.T) {
		h := podHarness(t, "")
		implementer := h.podRole(claim.RoleImplementer, StateQueued)
		tester := h.podRole(claim.RoleTester, StateQueued)
		h.mustPostTo(implementer.m, RequestSpawn{Claim: implementer.token})
		h.wantStarts(implementer.token, 1)
		h.parks(tester, RequestSpawn{Claim: tester.token}, 0)
		c := implementer.m.View().Claim
		live := *c.Locator
		rt := &podGateAtStop{Runtime: h.rt, holder: h.podHolder}
		implementer.m.deps.Runtime = rt
		implementer.m.deps.PluginContract = refreshContract
		implementer.m.deps.PluginRelaunchable = true

		err := h.postTo(implementer.m, RequestRegister{Claim: implementer.token, Generation: c.Generation,
			Session: implementer.session, SessionFile: implementer.sessionFile, CapabilityHash: []byte("capability"),
			PluginContract: staleContract})

		wantStaleRefusal(t, err)
		if n := suspendsOf(h.rt.Calls(), live); n == 0 {
			t.Fatal("the registration's relaunch never stopped the process it let go")
		}
		if held := rt.heldAtStops(); len(held) == 0 || held[0] != tester.token {
			t.Errorf("the stop of the process let go was made while %q held the pod's start, want the tester's start let in before it: the implementer's load ends first", held)
		}
		h.wantGrantedStart(tester, 1)
	})
}

func (r *podGateAtStop) heldAtStops() []claim.Token {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.held)
}

const refusedResumeStopLine = "supervise: the runtime did not confirm the stop of the running process this launch replaces; its start waits that process out"

// A stop the runtime refuses before the replacement's start is no silent fall-through: it is
// logged at Warn and recorded (stopUnconfirmed), and the try goes on to its start, whose Resume
// waits the process out as the runtime's contract says. A process that stopped all the same is
// resumed over, and the start clears the record. One still running fails each start, which is the
// failed start every launch has: charged, its stop asked again, and the next try, until the launch
// budget fails the claim.
func TestAStalePluginReplacementWhoseStopIsRefusedGoesOnToItsStart(t *testing.T) {
	t.Parallel()
	refusedStale := func(t *testing.T, live bool) (*harness, runtime.Locator, uint64, error) {
		t.Helper()
		h := newHarness(t)
		h.reach(StateIdle)
		h.m.deps.PluginContract = refreshContract
		h.reportActivity()
		replaced, generation := h.locator(), h.generation()
		if live {
			h.liveUntilStopped()
		}
		h.rt.FailStop(errors.New("the runtime refused the stop"))

		err := h.handle(StalePlugin{Claim: h.token, Trigger: "sweep"})

		if lines := h.logs.lines(refusedResumeStopLine, "claim="+string(h.token)); len(lines) != 1 {
			t.Errorf("refused-stop lines = %v, want one", lines)
		}
		return h, replaced, generation, err
	}

	t.Run("stopped-all-the-same", func(t *testing.T) {
		h, replaced, generation, err := refusedStale(t, false)
		if err != nil {
			t.Fatalf("the replacement = %v, want nil: its start resumed over the process", err)
		}

		h.wantStoppedOnceBeforeItsResume(replaced, generation, Budgets{})
		h.m.mu.Lock()
		unconfirmed := h.m.stopUnconfirmed
		h.m.mu.Unlock()
		if unconfirmed {
			t.Error("the start resumed over the process the refused stop let go, and the stop is still recorded unconfirmed")
		}
	})

	t.Run("still-running", func(t *testing.T) {
		h, _, _, err := refusedStale(t, true)
		if err == nil || !strings.Contains(err.Error(), "is still running") {
			t.Fatalf("the replacement = %v, want its last start's failure: the process it let go still runs", err)
		}

		h.wantState(StateFailed)
		h.wantBudgets(Budgets{LaunchFailures: testLimits().LaunchFailures})
		h.wantCalls("Resume", 0)
		if lines := h.logs.lines("supervise: launch failed", "claim="+string(h.token)); len(lines) == 0 {
			t.Error("logged no failed start: a start over the process still running fails as any start does")
		}
	})
}

func wantStaleRefusal(t *testing.T, err error) {
	t.Helper()
	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
		t.Fatalf("the stale registration = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
	}
}

// A launch whose process is already gone keeps its sequence: no Suspend of the process it replaces
// before the Resume over it (stopsFirst names only replacements of a process that still runs).
func TestALaunchOverAGoneProcessStopsNothingBeforeItsResume(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	replaced, generation := h.locator(), h.generation()

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	at, calls := h.resumeOf(generation + 1)
	if at < 0 {
		t.Fatalf("no Resume started generation %d (calls: %v)", generation+1, h.rt.Methods())
	}
	if prev := calls[at].Previous; prev == nil || *prev != replaced {
		t.Errorf("generation %d resumed over %+v, want the process the claim ran, %+v", generation+1, prev, replaced)
	}
	if n := suspendsOf(calls[:at], replaced); n != 0 {
		t.Errorf("the process was suspended %d times before its Resume, want none (calls: %v)", n, h.rt.Methods())
	}
}
