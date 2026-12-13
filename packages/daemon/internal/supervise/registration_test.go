package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestTheRegistrationDeadlineRetiresALiveUnregisteredProcess(t *testing.T) {
	for _, state := range []ClaimState{StateLaunching, StateShimConnected} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			alive := h.locator()

			h.advance(deadline)

			if suspends := h.wantCalls("Suspend", 1); suspends[0].Locator != alive {
				t.Errorf("suspended %+v, want the live process", suspends[0].Locator)
			}
			h.wantCalls("Release", 0)
			h.wantBudgets(Budgets{LaunchFailures: 1})
			h.wantCalls("Spawn", 2)
			methods := h.rt.Methods()
			var spawns []int
			for i, method := range methods {
				if method == "Spawn" {
					spawns = append(spawns, i)
				}
			}
			if slices.Index(methods, "Suspend") > spawns[1] {
				t.Errorf("runtime calls %v: the relaunch came before the suspension", methods)
			}
			h.wantState(StateLaunching)
		})
	}
}

// The daemon's line for a registration deadline's retirement names the claim, what its agent never
// did, and the launch the retirement counts with its limit, so an agent that registers and never
// reports ready - a controller whose role claim waits on a listener that answers 503 - shows in the
// daemon's log attempt by attempt, without reading code. The control is that line without the
// count, which this row refuses.
func TestTheRegistrationDeadlineLogsTheClaimTheReasonAndTheAttempt(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)

	h.advance(deadline)

	lines := h.logs.lines("supervise: the agent registered and never said it was ready; retired its process")
	if len(lines) != 1 {
		t.Fatalf("retire lines %q, want one", lines)
	}
	limit := testLimits().LaunchFailures
	for _, want := range []string{"claim=" + string(testToken), "launchFailure=1", fmt.Sprintf("limit=%d", limit)} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("retire line %q does not carry %q", lines[0], want)
		}
	}
	h.wantBudgets(Budgets{LaunchFailures: 1})
}

// A daemon stopping mid-relaunch leaves a claim with no Locator at all, in StateLaunching: the
// registration deadline retires the live process (letGo clears Locator) and starts its relaunch,
// but the relaunch's own backoff wait (launchAfter's backOff, machine.go) returns the context's
// own cancellation before ever reaching a new Spawn, since the daemon's shutdown context is what
// every internally-armed timer's Handle call carries (arm, machine.go). The retired process's own
// connection then closing (onClosed is valid in StateLaunching, table.go) must not crash: probe
// has nothing to probe and nothing to arm, since the claim's own relaunch path, not this stream
// event, decides what happens to it next.
func TestAStreamClosedAfterAShutdownInterruptedRelaunchDoesNotCrash(t *testing.T) {
	h := newHarness(t)
	h.reach(StateShimConnected)
	h.shutdown()

	h.advance(deadline)

	if loc := h.claim().Locator; loc != nil {
		t.Fatalf("claim %+v, want no Locator: the relaunch's own backoff wait should have been cut short by the shutdown before any new Spawn", loc)
	}
	h.wantState(StateLaunching)
	if lines := h.logs.lines("the wait before the next launch was cut short"); len(lines) != 1 {
		t.Fatalf("logged %v, want the relaunch's wait cut short by the shutdown once", lines)
	}
	before := len(h.rt.Methods())

	h.must(StreamClosed{Claim: h.token})

	h.wantState(StateLaunching)
	if loc := h.claim().Locator; loc != nil {
		t.Errorf("claim %+v, want still no Locator: the stream closing records no new process", loc)
	}
	if after := h.rt.Methods(); len(after) != before {
		t.Errorf("runtime calls after the stream closed: %v, want none added: nothing to probe with no Locator", after[before:])
	}
	if lines := h.logs.lines("probed with no process to probe"); len(lines) != 1 {
		t.Errorf("logged %v, want the no-op probe logged once", lines)
	}
}

// A hello or a registration at the generation of a launch that records no process moves the claim
// nowhere. Two launches record none: one the daemon's stop cut short while the process it started
// was already saying hello and registering, and a retired process's relaunch waiting for the store
// to answer its lifecycle check (relaunchRefused), whose generation is still the retired process's
// own. Neither process is the claim's: the next boot reaps the first, and the relaunch waits out the
// second. So the hello is dropped and the registration refused, and the claim stays launching with
// no process, records no new session and holds no capability, in memory as in the store, rather
// than promoted to shim_connected or registered with no process for anything to watch or relaunch.
func TestAHelloOrRegistrationAtALaunchThatRecordsNoProcessPromotesNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		// leave brings a harness to a launch that records no process and hands the hello and the
		// registration of that launch's generation to the machine, returning what each answered.
		leave func(t *testing.T) (h *harness, hello, register error)
	}{
		{
			name: "a launch the daemon's stop cut short, its hello and registration in flight",
			leave: func(t *testing.T) (*harness, error, error) {
				h := newBareHarness(t)
				gated := &gatedSpawn{Runtime: h.rt, entered: make(chan struct{}, 1), release: make(chan struct{})}
				h.deps.Runtime = gated
				if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
					t.Fatal(err)
				}
				h.start(queuedClaim())
				stopping, stop := context.WithCancel(h.ctx)
				launched := make(chan error, 1)
				go func() { launched <- h.m.Handle(stopping, RequestSpawn{Claim: testToken}) }()
				select {
				case <-gated.entered:
				case <-time.After(5 * time.Second):
					t.Fatal("the launch never reached the runtime")
				}
				// The process the launch started says hello and registers while the launch still holds
				// the claim, waiting on the runtime's answer; then the daemon stops.
				helloed, registered := make(chan error, 1), make(chan error, 1)
				go func() { helloed <- h.m.Handle(h.ctx, StreamHello{Claim: testToken, Generation: 1}) }()
				go func() { registered <- h.m.Handle(h.ctx, registration(1)) }()
				stop()
				if err := <-launched; !errors.Is(err, context.Canceled) {
					t.Fatalf("the cut-short launch returned %v, want its context's cancellation", err)
				}
				hello, register := <-helloed, <-registered
				h.m.Wait()
				return h, hello, register
			},
		},
		{
			name: "a retired process's relaunch waiting on the store",
			leave: func(t *testing.T) (*harness, error, error) {
				store := &epochStore{epoch: 1}
				h := lifecycleHarness(t, store, queuedClaim())
				h.reach(StateRegistered)
				h.m.deps.Runtime = &unansweredSuspend{Runtime: h.rt, store: store, checks: 1}
				h.advance(deadline)
				h.wantState(StateLaunching)
				return h, h.handle(StreamHello{Claim: testToken, Generation: h.generation()}), h.handle(registration(h.generation()))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, hello, register := tc.leave(t)

			if hello != nil {
				t.Errorf("the hello = %v, want it dropped", hello)
			}
			var refused *RefusedError
			if !errors.As(register, &refused) || refused.State != StateLaunching || refused.Request != "register" {
				t.Errorf("the registration = %v, want refused in launching", register)
			}
			for where, c := range map[string]Claim{"memory": h.claim(), "the store": h.store.load(h.token)} {
				if c.State != StateLaunching || c.Locator != nil || c.SessionFile == "/sessions/late.jsonl" || len(c.CapabilityHash) != 0 {
					t.Errorf("%s holds the claim %s with locator %+v, session file %q and capability %x; want launching with no process, the late session unrecorded and no capability",
						where, c.State, c.Locator, c.SessionFile, c.CapabilityHash)
				}
			}
			if lines := h.logs.lines("refused a registration: the launch at its generation records no process"); len(lines) != 1 {
				t.Errorf("logged %v, want the registration's refusal once", lines)
			}
			if lines := h.logs.lines("dropped a stale event", "event=StreamHello", "fence=process"); len(lines) != 1 {
				t.Errorf("logged %v, want the hello dropped once", lines)
			}
		})
	}
}

// registration is the late agent's registration at generation: the claim's own session, which a
// relaunch resumes, with a session file of its own.
func registration(generation uint64) RequestRegister {
	return RequestRegister{
		Claim: testToken, Generation: generation, Session: session, SessionFile: "/sessions/late.jsonl",
		CapabilityHash: []byte("late"), PluginContract: 24,
	}
}

// The runtime's ProvisionBound adds onto the base Boot×RegistrationIntervals deadline while a
// claim is still StateLaunching (armRegistration, machine.go): a live, unregistered process is
// left alone through the base deadline and the bound both, but once the whole extended deadline
// passes it is retired exactly as TestTheRegistrationDeadlineRetiresALiveUnregisteredProcess
// expects with no bound at all (the registration deadline still fires — it is only sized wider,
// never disabled).
func TestTheRegistrationDeadlineWaitsOutProvisioningThenStillRetires(t *testing.T) {
	h := newBareHarness(t)
	h.rt.ProvisionGrace = testBoot
	h.start(queuedClaim())
	h.launch()
	alive := h.locator()

	h.advance(deadline)
	h.wantCalls("Suspend", 0)
	h.wantState(StateLaunching)
	if h.locator() != alive {
		t.Fatalf("locator changed to %+v before the bound ran out, want the same process still live", h.locator())
	}

	h.advance(testBoot)
	if suspends := h.wantCalls("Suspend", 1); suspends[0].Locator != alive {
		t.Errorf("suspended %+v, want the live process", suspends[0].Locator)
	}
	h.wantCalls("Spawn", 2)
	h.wantState(StateLaunching)
}

// The shim's first hello (helloed, table.go) re-arms the registration deadline at the base
// Boot×RegistrationIntervals alone: armRegistration adds the runtime's ProvisionBound only while
// the claim is still StateLaunching, and helloed sets StateShimConnected before it re-arms, so a
// claim that hellos and never registers is retired counted from the hello, not from launch + base
// + the provisioning bound.
func TestTheRegistrationDeadlineReArmsAtTheBaseBoundFromTheFirstHello(t *testing.T) {
	h := newBareHarness(t)
	h.rt.ProvisionGrace = 10 * testBoot
	h.start(queuedClaim())
	h.launch()
	alive := h.locator()

	// Well inside the bound (launch + base + bound is 13×testBoot here): the hello arrives, and
	// the deadline re-arms from it rather than continuing to count toward the wider bound.
	h.advance(2 * testBoot)
	h.connect()
	h.wantState(StateShimConnected)
	h.wantCalls("Suspend", 0)

	// Just short of hello + base: not yet retired — a too-short re-arm (Boot alone, or one Probe
	// interval) would already have fired by here.
	h.advance(deadline - time.Nanosecond)
	h.wantCalls("Suspend", 0)

	// hello + base exactly (2×testBoot + deadline = 5×testBoot total), nowhere near launch + base
	// + bound (13×testBoot): still retired, since the re-arm dropped the bound rather than adding
	// to it.
	h.advance(time.Nanosecond)
	if suspends := h.wantCalls("Suspend", 1); suspends[0].Locator != alive {
		t.Errorf("suspended %+v, want the live process", suspends[0].Locator)
	}
	h.wantCalls("Spawn", 2)
}

func TestTheRegistrationDeadlineWithADeadProcessCountsOneFailureWithoutASuspension(t *testing.T) {
	h := newHarness(t)
	h.launch()
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Gone})

	h.advance(deadline)

	h.wantCalls("Suspend", 0)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Spawn", 2)
}

func TestASuspendThatFailsAtTheDeadlineIsRetriedAtTheNextProbe(t *testing.T) {
	h := newHarness(t)
	h.launch()
	alive := h.locator()
	h.rt.FailSuspend(errBoom)

	h.advance(deadline)
	h.wantCalls("Suspend", 1)
	h.wantBudgets(Budgets{})
	h.wantState(StateLaunching)
	if h.locator() != alive {
		t.Fatalf("locator %+v, want the process the suspension could not end", h.locator())
	}

	h.rt.FailSuspend(nil)
	h.advance(testProbe)
	h.wantCalls("Suspend", 2)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Spawn", 2)
}

// A registration deadline whose count spends the launch budget fails the claim over its live
// process, the failure written before the process is stopped. The deadline's own check of the tree
// lifecycle passes, and a check after it would refuse (an operator's close reserved the tree's
// cleanup in between): the claim fails all the same, since a failure launches nothing, and it is
// never left live over its process past its deadline with no deadline armed.
func TestASpentRegistrationDeadlineFailsTheClaimWhateverALaterLaunchCheckSays(t *testing.T) {
	c := queuedClaim()
	c.Budgets.LaunchFailures = testLimits().LaunchFailures - 1
	h := newHarnessOf(t, c)
	h.launch()
	alive := h.locator()
	h.m.deps.Store = &cleanupReservedAfterFirstCheckStore{memStore: h.store}

	h.advance(deadline)

	h.m.mu.Lock()
	_, deadlineArmed := h.m.timers[TimerRegistration]
	h.m.mu.Unlock()
	if got := h.claim(); slices.Contains(live, got.State) && !deadlineArmed {
		t.Fatalf("after the spent deadline the claim is %s over %+v with no registration deadline armed, want it failed", got.State, got.Locator)
	}
	h.wantState(StateFailed)
	if stored := h.store.load(testToken); stored.State != StateFailed || stored.FailureCause != CauseNeverRegistered {
		t.Fatalf("the row reads %s failed for %q, want failed for %q", stored.State, stored.FailureCause, CauseNeverRegistered)
	}
	if suspends := h.wantCalls("Suspend", 1); suspends[0].Locator != alive {
		t.Errorf("suspended %+v, want the process the failure ended", suspends[0].Locator)
	}
	h.wantBudgets(Budgets{LaunchFailures: testLimits().LaunchFailures})
	h.wantCalls("Spawn", 1)
}

// A daemon that restarts while a claim is booting watches it again from its own start: the
// in-memory timers did not survive, and a process that never registers must still be retired.
func TestABootingClaimIsWatchedAgainAfterARestart(t *testing.T) {
	h := newHarness(t)
	h.reach(StateShimConnected)
	alive := h.locator()
	h.restart()

	h.advance(deadline)

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != alive {
		t.Errorf("suspended %+v, want the process that never registered", suspend.Locator)
	}
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantState(StateLaunching)
}

// A daemon restart must not bring the provisioning bound back for a claim already past its hello:
// NewMachine's restore path arms StateLaunching and StateShimConnected alike through armBoot,
// which derives the bound from the claim's own state (armRegistration) — StateShimConnected never
// gets one, restored or not, so a restart cannot re-grant it to a claim that no longer needs it.
func TestARestartDoesNotReArmTheProvisioningBoundForAClaimAlreadyPastItsHello(t *testing.T) {
	h := newBareHarness(t)
	h.rt.ProvisionGrace = 10 * testBoot
	h.start(queuedClaim())
	h.reach(StateShimConnected)
	alive := h.locator()

	h.restart()

	// Just short of the base deadline alone: not yet retired.
	h.advance(deadline - time.Nanosecond)
	h.wantCalls("Suspend", 0)

	// At the base deadline alone, nowhere near base+bound (11×testBoot here): retired.
	h.advance(time.Nanosecond)
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != alive {
		t.Errorf("suspended %+v, want the process that never registered", suspend.Locator)
	}
	h.wantState(StateLaunching)
}

// A claim restored in StateLaunching — a daemon restart caught it between the launch and the
// first probe, or its pod never reached its own container at all — keeps the full base+bound
// deadline from the restart, not the base alone: NewMachine's restore path arms StateLaunching
// through armBoot exactly as a fresh launch does, and armRegistration adds the bound only for
// that state. Deliberate, not yet ideal (a daemon that keeps restarting can keep re-granting the
// bound to a claim whose pod never progresses at all; recorded separately, dispatch://LEGION-585)
// — but today nothing in this package catches that StateLaunching case being changed to the base
// alone, so this pins it.
func TestARestartOfAClaimStillLaunchingKeepsTheFullProvisioningBound(t *testing.T) {
	h := newBareHarness(t)
	h.rt.ProvisionGrace = 10 * testBoot
	h.start(queuedClaim())
	h.launch()
	alive := h.locator()

	h.restart()

	// Just short of base+bound: not yet retired.
	h.advance(deadline + 10*testBoot - time.Nanosecond)
	h.wantCalls("Suspend", 0)

	// At base+bound exactly: retired.
	h.advance(time.Nanosecond)
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != alive {
		t.Errorf("suspended %+v, want the process that never registered", suspend.Locator)
	}
	h.wantState(StateLaunching)
}

// An agent that registers and never says it is ready never became a working agent. The deadline
// runs again from the registration, and at it the live process is retired, one launch failure is
// charged, and the same session is resumed one generation later. Whether its shim said hello first
// changes nothing. The relaunched agent that says it is ready is sent the task the claim held.
func TestARegisteredAgentThatNeverSaysReadyIsRelaunchedAtTheDeadline(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream bool
	}{
		{"registered over the API with no stream", false},
		{"registered after its shim said hello", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.launch()
			h.advance(testBoot)
			if tc.stream {
				h.connect()
				h.advance(testBoot)
			}
			h.register()
			h.wantState(StateRegistered)
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
			alive := h.locator()

			// Just short of the registration plus the deadline, and past any deadline armed before
			// the registration: left alone.
			h.advance(deadline - time.Nanosecond)
			h.wantCalls("Suspend", 0)
			h.wantState(StateRegistered)

			h.advance(time.Nanosecond)
			if suspends := h.wantCalls("Suspend", 1); suspends[0].Locator != alive {
				t.Errorf("suspended %+v, want the live process whose agent never said ready", suspends[0].Locator)
			}
			h.wantCalls("Release", 0)
			if resumed := h.wantCalls("Resume", 1)[0]; resumed.Spec.ResumeSessionFile != sessionFile || resumed.Spec.Generation != 2 {
				t.Errorf("resumed %+v, want the registered session at generation 2", resumed.Spec)
			}
			h.wantBudgets(Budgets{LaunchFailures: 1})
			h.wantState(StateLaunching)
			h.wantPrompts(0)
			if lines := h.logs.lines("the agent registered and never said it was ready"); len(lines) != 1 {
				t.Errorf("logged %q, want one line naming the agent that never said ready", lines)
			}

			h.relaunched()
			if prompts := h.wantPrompts(1); prompts[0].Message != "implement the plan" {
				t.Errorf("the relaunched agent was prompted %q, want the task the claim held", prompts[0].Message)
			}
			h.wantBudgets(Budgets{})
		})
	}
}

// A daemon restart does not end the wait: a claim restored registered is watched again from the
// restart, as a booting claim is, and relaunched at the deadline.
func TestARegisteredClaimIsWatchedAgainAfterARestart(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	alive := h.locator()
	h.restart()

	h.advance(deadline - time.Nanosecond)
	h.wantCalls("Suspend", 0)
	h.advance(time.Nanosecond)
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != alive {
		t.Errorf("suspended %+v, want the process whose agent never said ready", suspend.Locator)
	}
	if resumed := h.wantCalls("Resume", 1)[0]; resumed.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("resumed %+v, want the registered session", resumed.Spec)
	}
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantState(StateLaunching)
}

// The daemon can hold every hello back longer than a claim's registration bound, so that wait
// cannot spend any of the time the process is allowed to register.
func TestARestoredClaimIsWatchedFromTheHelloGateNotFromItsRestore(t *testing.T) {
	for _, state := range []ClaimState{StateLaunching, StateShimConnected, StateRegistered} {
		for _, hello := range []string{"none", "before release", "after release"} {
			t.Run(string(state)+"/"+hello, func(t *testing.T) {
				h := newHarness(t)
				h.rt.ProvisionGrace = testBoot
				h.reach(state)
				alive, generation := h.locator(), h.generation()
				var pending atomic.Bool
				pending.Store(true)
				h.deps.RestorePending = pending.Load
				h.restart()

				h.advance(10 * (deadline + testBoot))
				h.wantCalls("Probe", 0)
				h.wantCalls("Suspend", 0)
				h.wantCalls("Spawn", 1)
				h.wantCalls("Resume", 0)
				h.wantBudgets(Budgets{})
				h.wantState(state)
				if due := h.m.View().RegistrationDue; !due.IsZero() {
					t.Fatalf("registration deadline %s began while the hello gate was held", due)
				}

				pending.Store(false)
				released := h.clock.Now()
				if hello == "before release" {
					h.connect()
				}
				h.must(RestoreReleased{Claim: h.token})
				wantDue := released.Add(deadline)
				if state == StateLaunching && hello == "none" {
					wantDue = wantDue.Add(testBoot)
				}
				if hello == "after release" {
					h.advance(testBoot / 2)
					h.connect()
					if state == StateLaunching {
						wantDue = h.clock.Now().Add(deadline)
					}
				}
				if due := h.m.View().RegistrationDue; !due.Equal(wantDue) || due.Before(released.Add(deadline)) {
					t.Fatalf("registration deadline = %s, want %s, at least the hello gate's %s plus %s",
						due, wantDue, released, deadline)
				}

				h.advance(released.Add(testBoot).Sub(h.clock.Now()) - time.Nanosecond)
				h.wantCalls("Probe", 0)
				h.advance(time.Nanosecond)
				probes := 0
				if state != StateRegistered {
					probes = 1
				}
				h.wantCalls("Probe", probes)
				h.must(RestoreReleased{Claim: h.token})
				if due := h.m.View().RegistrationDue; !due.Equal(wantDue) {
					t.Fatalf("a repeated release moved the deadline to %s, want %s", due, wantDue)
				}

				h.advance(wantDue.Sub(h.clock.Now()) - time.Nanosecond)
				h.wantCalls("Suspend", 0)
				h.wantBudgets(Budgets{})
				if got := h.generation(); got != generation || h.locator() != alive {
					t.Fatalf("the hello and release replaced generation %d's process: generation %d, locator %+v",
						generation, got, h.locator())
				}
				h.advance(time.Nanosecond)
				if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != alive {
					t.Fatalf("suspended %+v, want the restored process %+v", suspend.Locator, alive)
				}
				h.wantBudgets(Budgets{LaunchFailures: 1})
				if got := h.generation(); got != generation+1 {
					t.Fatalf("deadline left generation %d, want one relaunch at %d", got, generation+1)
				}
			})
		}
	}
}

// A refused write rebuilds the machine over its row, and the daemon may still hold that claim's
// hello back, so the rebuild must not arm a watch the restore held.
func TestARefusedWriteHoldsTheRestoredProcessWatchUntilTheHelloGateOpens(t *testing.T) {
	for _, state := range []ClaimState{StateLaunching, StateShimConnected, StateRegistered} {
		t.Run(string(state), func(t *testing.T) {
			h, s := refusingHarness(t, queuedClaim())
			h.reach(state)
			var pending atomic.Bool
			pending.Store(true)
			h.m.deps.RestorePending = pending.Load
			s.refuseCalls("PutClaim")
			var ev Event
			switch state {
			case StateLaunching:
				ev = StreamHello{Claim: h.token, Generation: h.generation()}
			case StateShimConnected:
				ev = registration(h.generation())
			case StateRegistered:
				ev = RequestReady{Claim: h.token, Generation: h.generation(), Session: session}
			}
			if err := h.handle(ev); !errors.Is(err, s.err) {
				t.Fatalf("the refused write returned %v, want %v", err, s.err)
			}
			s.refuseWhere(nil)
			if reads := s.readCount(); reads != 1 {
				t.Fatalf("refused write read the claim %d times, want one rebuild", reads)
			}
			h.advance(10 * deadline)
			h.wantState(state)
			h.wantCalls("Probe", 0)
			h.wantCalls("Suspend", 0)
			h.wantCalls("Spawn", 1)
			h.wantCalls("Resume", 0)
			h.wantBudgets(Budgets{})
			if due := h.m.View().RegistrationDue; !due.IsZero() {
				t.Fatalf("the rebuilt claim's deadline %s began while the hello gate was held", due)
			}
			pending.Store(false)
			released := h.clock.Now()
			h.must(RestoreReleased{Claim: h.token})
			if due := h.m.View().RegistrationDue; !due.Equal(released.Add(deadline)) {
				t.Fatalf("rebuilt claim's deadline = %s, want the full bound from %s", due, released)
			}
		})
	}
}

// The daemon posts the release to every machine, so a machine that held no watch must take it
// without arming, launching, charging or writing anything.
func TestRestoreReleasedLeavesAnUnheldWatchAloneInEveryState(t *testing.T) {
	for _, state := range States() {
		t.Run(string(state), func(t *testing.T) {
			c := fixture(state)
			c.Pending = nil
			h := newHarnessOf(t, c)
			seq, timers := h.m.seq, len(h.m.timers)
			due, puts := h.m.View().RegistrationDue, len(h.store.history())
			h.must(RestoreReleased{Claim: h.token})
			h.wantState(state)
			h.wantBudgets(c.Budgets)
			if h.generation() != c.Generation || h.m.seq != seq || len(h.m.timers) != timers ||
				!h.m.View().RegistrationDue.Equal(due) {
				t.Fatal("a release with no held watch changed the generation or timers")
			}
			if methods := h.rt.Methods(); len(methods) != 0 {
				t.Fatalf("a release with no held watch asked the runtime %v", methods)
			}
			if got := len(h.store.history()); got != puts {
				t.Fatalf("a release with no held watch wrote the claim %d times", got-puts)
			}
		})
	}
}

// A restored session load bounds only the pod's start gate, so it adopts the pod at once while the
// process watch waits for the hello gate.
func TestARestoredClaimAdoptsItsPodLoadWhileItsProcessWatchWaits(t *testing.T) {
	for _, state := range []ClaimState{StateLaunching, StateShimConnected} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			gate := NewPodStarts(h.clock)
			h.deps.PodStarts = gate
			h.deps.RestorePending = func() bool { return true }
			h.restart()
			hold := h.m.podLoad
			if hold == nil {
				t.Fatal("the restored process did not adopt its pod's session load while its watch waited")
			}
			holder := func() *podHold {
				gate.mu.Lock()
				defer gate.mu.Unlock()
				if q := gate.pods[hold.pod]; q != nil {
					return q.holder
				}
				return nil
			}
			h.advance(podLoadBound - time.Nanosecond)
			if holder() != hold {
				t.Fatal("the restored session load let the pod's start gate go before its bound")
			}
			h.advance(time.Nanosecond)
			if holder() != nil {
				t.Fatal("the restored session load kept the pod's start gate past its bound")
			}
			h.wantCalls("Probe", 0)
			h.wantCalls("Suspend", 0)
			h.wantCalls("Spawn", 1)
			h.wantCalls("Resume", 0)
			h.wantBudgets(Budgets{})
			if due := h.m.View().RegistrationDue; !due.IsZero() {
				t.Fatalf("the pod's load bound armed the held registration deadline at %s", due)
			}
		})
	}
}

// The same session registering again is issued a new secret and leaves the deadline where its first
// registration set it: an agent that keeps registering and never says ready is still relaunched.
func TestARepeatedRegistrationDoesNotPutTheDeadlineOff(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	h.advance(deadline / 2)
	h.register()
	h.advance(deadline - deadline/2)
	h.wantCalls("Suspend", 1)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantState(StateLaunching)
}

// A registered agent whose process is already gone at the deadline is counted once and relaunched,
// with nothing to suspend.
func TestARegisteredAgentWhoseProcessIsGoneAtTheDeadlineCountsOneFailureWithoutASuspension(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

	h.advance(deadline)

	h.wantCalls("Suspend", 0)
	h.wantCalls("Resume", 1)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantState(StateLaunching)
}

// Relaunches whose agents keep registering and never say ready spend the launch failure budget: the
// claim fails at launch_failure_limit instead of relaunching for ever.
func TestAgentsThatNeverSayReadyFailTheClaimAtTheLaunchFailureLimit(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	for range testLimits().LaunchFailures - 1 {
		h.advance(deadline)
		h.wantState(StateLaunching)
		h.connect()
		h.register()
	}
	h.advance(deadline)
	h.wantState(StateFailed)
	h.wantBudgets(Budgets{LaunchFailures: testLimits().LaunchFailures})
	h.wantCalls("Suspend", testLimits().LaunchFailures)
}

// Ready ends the boot watch: from it the claim is prompted, and no deadline remains.
func TestReadyEndsTheBootWatch(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	if live := h.clock.Live(); live != 0 {
		t.Errorf("%d timers still armed once the agent is ready", live)
	}
	if due := h.m.View().RegistrationDue; !due.IsZero() {
		t.Errorf("registration deadline %s is still published once the agent is ready", due)
	}
	h.advance(2 * deadline)
	h.wantCalls("Probe", 0)
	h.wantCalls("Suspend", 0)
	h.wantState(StateReady)
}

// A ready whose first claim write fails stays ready in memory. Its retry must persist that ready
// state before it returns, so a restart restores ready rather than registered and never charges a
// launch failure for an agent that was ready.
func TestARetriedReadyAfterAClaimWriteFailureStaysReadyAcrossARestart(t *testing.T) {
	h := newHarness(t)
	h.reach(StateRegistered)
	h.store.fail("PutClaim", errBoom)

	err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
	if !errors.Is(err, errBoom) {
		t.Fatalf("ready over a failed claim write returned %v, want %v", err, errBoom)
	}
	h.wantState(StateReady)
	if live := h.clock.Live(); live != 0 {
		t.Fatalf("%d timers armed after failed ready, want none", live)
	}

	h.store.fail("PutClaim", nil)
	h.ready()
	h.restart()
	h.wantState(StateReady)
	h.advance(2 * deadline)
	h.wantCalls("Suspend", 0)
	h.wantBudgets(Budgets{})
}
