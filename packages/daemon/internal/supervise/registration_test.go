package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheRegistrationDeadlineRetiresALiveUnregisteredProcess(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateLaunching, StateShimConnected} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			alive := h.locator()

			h.advance(deadline)

			if suspends := h.wantCalls("Stop", 1); suspends[0].Locator != alive {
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
			if slices.Index(methods, "Stop") > spawns[1] {
				t.Errorf("runtime calls %v: the relaunch came before the suspension", methods)
			}
			h.wantState(StateLaunching)
		})
	}
}

func TestTheRegistrationDeadlineLogsTheClaimTheReasonAndTheAttempt(t *testing.T) {
	t.Parallel()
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

func TestAStreamClosedAfterAShutdownInterruptedRelaunchDoesNotCrash(t *testing.T) {
	t.Parallel()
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

func TestAHelloOrRegistrationAtALaunchThatRecordsNoProcessPromotesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		leave func(t *testing.T) (h *harness, hello, register error)
	}{
		{
			name: "a launch the daemon's stop cut short, its hello and registration in flight",
			leave: func(t *testing.T) (*harness, error, error) {
				h := newBareHarness(t)
				gated := &gatedSpawn{Runtime: h.rt, entered: make(chan struct{}, 1), release: make(chan struct{})}
				h.deps.Runtime = gated
				if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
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
				helloed, registered := make(chan error, 1), make(chan error, 1)
				go func() { helloed <- h.m.Handle(h.ctx, StreamHello{Claim: testToken, Generation: 1}) }()
				go func() { registered <- h.m.Handle(h.ctx, registration(1)) }()
				stop()
				if err := testwait.Receive(t, "the cut-short launch's answer", launched); !errors.Is(err, context.Canceled) {
					t.Fatalf("the cut-short launch returned %v, want its context's cancellation", err)
				}
				hello, register := testwait.Receive(t, "the hello's answer", helloed), testwait.Receive(t, "the registration's answer", registered)
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				return h, hello, register
			},
		},
		{
			name: "a retired process's relaunch waiting on the store",
			leave: func(t *testing.T) (*harness, error, error) {
				store := &lifecycleStore{}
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

func registration(generation uint64) RequestRegister {
	return RequestRegister{
		Claim: testToken, Generation: generation, Session: session, SessionFile: "/sessions/late.jsonl",
		CapabilityHash: []byte("late"), PluginContract: 24,
	}
}

func TestTheRegistrationDeadlineWaitsOutProvisioningThenStillRetires(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.rt.ProvisionGrace = testBoot
	h.start(queuedClaim())
	h.launch()
	alive := h.locator()

	h.advance(deadline)
	h.wantCalls("Stop", 0)
	h.wantState(StateLaunching)
	if h.locator() != alive {
		t.Fatalf("locator changed to %+v before the bound ran out, want the same process still live", h.locator())
	}

	h.advance(testBoot)
	if suspends := h.wantCalls("Stop", 1); suspends[0].Locator != alive {
		t.Errorf("suspended %+v, want the live process", suspends[0].Locator)
	}
	h.wantCalls("Spawn", 2)
	h.wantState(StateLaunching)
}

func TestTheRegistrationDeadlineReArmsAtTheBaseBoundFromTheFirstHello(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.rt.ProvisionGrace = 10 * testBoot
	h.start(queuedClaim())
	h.launch()
	alive := h.locator()

	h.advance(2 * testBoot)
	h.connect()
	h.wantState(StateShimConnected)
	h.wantCalls("Stop", 0)

	h.advance(deadline - time.Nanosecond)
	h.wantCalls("Stop", 0)

	h.advance(time.Nanosecond)
	if suspends := h.wantCalls("Stop", 1); suspends[0].Locator != alive {
		t.Errorf("suspended %+v, want the live process", suspends[0].Locator)
	}
	h.wantCalls("Spawn", 2)
}

func TestTheRegistrationDeadlineWithADeadProcessCountsOneFailureWithoutASuspension(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Gone})

	h.advance(deadline)

	h.wantCalls("Stop", 0)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Spawn", 2)
}

func TestASuspendThatFailsAtTheDeadlineIsRetriedAtTheNextProbe(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	alive := h.locator()
	h.rt.FailStop(errBoom)

	h.advance(deadline)
	h.wantCalls("Stop", 1)
	h.wantBudgets(Budgets{})
	h.wantState(StateLaunching)
	if h.locator() != alive {
		t.Fatalf("locator %+v, want the process the suspension could not end", h.locator())
	}

	h.rt.FailStop(nil)
	h.advance(testProbe)
	h.wantCalls("Stop", 2)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Spawn", 2)
}

func TestASpentRegistrationDeadlineExhaustsTheClaimWhateverALaterLaunchCheckSays(t *testing.T) {
	t.Parallel()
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
		t.Fatalf("after the spent deadline the claim is %s over %+v with no registration deadline armed, want it exhausted", got.State, got.Locator)
	}
	h.wantState(StateExhausted)
	if stored := h.store.load(testToken); stored.State != StateExhausted || stored.FailureCause != CauseNeverRegistered {
		t.Fatalf("the row reads %s for %q, want exhausted for %q", stored.State, stored.FailureCause, CauseNeverRegistered)
	}
	if suspends := h.wantCalls("Stop", 1); suspends[0].Locator != alive {
		t.Errorf("suspended %+v, want the process the failure ended", suspends[0].Locator)
	}
	h.wantBudgets(Budgets{LaunchFailures: testLimits().LaunchFailures})
	h.wantCalls("Spawn", 1)
}

func TestABootingClaimIsWatchedAgainAfterARestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateShimConnected)
	alive := h.locator()
	h.restart()

	h.advance(deadline)

	if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != alive {
		t.Errorf("suspended %+v, want the process that never registered", suspend.Locator)
	}
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantState(StateLaunching)
}

func TestARestartDoesNotReArmTheProvisioningBoundForAClaimAlreadyPastItsHello(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.rt.ProvisionGrace = 10 * testBoot
	h.start(queuedClaim())
	h.reach(StateShimConnected)
	alive := h.locator()

	h.restart()

	h.advance(deadline - time.Nanosecond)
	h.wantCalls("Stop", 0)

	h.advance(time.Nanosecond)
	if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != alive {
		t.Errorf("suspended %+v, want the process that never registered", suspend.Locator)
	}
	h.wantState(StateLaunching)
}

func TestARestartOfAClaimStillLaunchingKeepsTheFullProvisioningBound(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.rt.ProvisionGrace = 10 * testBoot
	h.start(queuedClaim())
	h.launch()
	alive := h.locator()

	h.restart()

	h.advance(deadline + 10*testBoot - time.Nanosecond)
	h.wantCalls("Stop", 0)

	h.advance(time.Nanosecond)
	if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != alive {
		t.Errorf("suspended %+v, want the process that never registered", suspend.Locator)
	}
	h.wantState(StateLaunching)
}

func TestARegisteredAgentThatNeverSaysReadyIsRelaunchedAtTheDeadline(t *testing.T) {
	t.Parallel()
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

			h.advance(deadline - time.Nanosecond)
			h.wantCalls("Stop", 0)
			h.wantState(StateRegistered)

			h.advance(time.Nanosecond)
			if suspends := h.wantCalls("Stop", 1); suspends[0].Locator != alive {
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

func TestARegisteredClaimIsWatchedAgainAfterARestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateRegistered)
	alive := h.locator()
	h.restart()

	h.advance(deadline - time.Nanosecond)
	h.wantCalls("Stop", 0)
	h.advance(time.Nanosecond)
	if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != alive {
		t.Errorf("suspended %+v, want the process whose agent never said ready", suspend.Locator)
	}
	if resumed := h.wantCalls("Resume", 1)[0]; resumed.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("resumed %+v, want the registered session", resumed.Spec)
	}
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantState(StateLaunching)
}

func TestARepeatedRegistrationDoesNotPutTheDeadlineOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateRegistered)
	h.advance(deadline / 2)
	h.register()
	h.advance(deadline - deadline/2)
	h.wantCalls("Stop", 1)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantState(StateLaunching)
}

func TestARegisteredAgentWhoseProcessIsGoneAtTheDeadlineCountsOneFailureWithoutASuspension(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateRegistered)
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

	h.advance(deadline)

	h.wantCalls("Stop", 0)
	h.wantCalls("Resume", 1)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantState(StateLaunching)
}

func TestAgentsThatNeverSayReadyExhaustTheClaimAtTheLaunchFailureLimit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateRegistered)
	for range testLimits().LaunchFailures - 1 {
		h.advance(deadline)
		h.wantState(StateLaunching)
		h.connect()
		h.register()
	}
	h.advance(deadline)
	h.wantState(StateExhausted)
	h.wantBudgets(Budgets{LaunchFailures: testLimits().LaunchFailures})
	h.wantCalls("Stop", testLimits().LaunchFailures)
}

func TestReadyEndsTheBootWatch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	if live := h.clock.Live(); live != 0 {
		t.Errorf("%d timers still armed once the agent is ready", live)
	}
	h.advance(2 * deadline)
	h.wantCalls("Probe", 0)
	h.wantCalls("Stop", 0)
	h.wantState(StateReady)
}

func TestARetriedReadyAfterAClaimWriteFailureStaysReadyAcrossARestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		retry func(*harness)
	}{
		{"an explicit ready retry", (*harness).ready},
		{"the infrastructure write timer", func(h *harness) { h.advance(testProbe) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateRegistered)
			h.store.fail("PutClaim", errBoom)

			err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
			if !errors.Is(err, errBoom) {
				t.Fatalf("ready over a failed claim write returned %v, want %v", err, errBoom)
			}
			h.wantState(StateReady)
			if stored := h.store.load(h.token); stored.State != StateRegistered {
				t.Fatalf("after the failed write the stored state is %s, want registered", stored.State)
			}
			h.m.mu.Lock()
			retry, armed := h.m.timers[TimerInfrastructureStop]
			timers := len(h.m.timers)
			h.m.mu.Unlock()
			if live := h.clock.Live(); live != 1 || timers != 1 || !armed || !retry.due.Equal(h.clock.Now().Add(testProbe)) {
				t.Fatalf("failed ready armed %d live timers (%d tracked), infrastructure write retry armed %t due %s, want only that retry at the probe interval",
					live, timers, armed, retry.due)
			}

			h.store.fail("PutClaim", nil)
			tc.retry(h)
			h.restart()
			h.wantState(StateReady)
			h.advance(2 * deadline)
			h.wantCalls("Stop", 0)
			h.wantBudgets(Budgets{})
		})
	}
}
