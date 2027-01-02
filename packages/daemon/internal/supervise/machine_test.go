package supervise

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var liveStates = []ClaimState{StateLaunching, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle}

func TestNewMachineRefusesADepsWithAnUnsetBound(t *testing.T) {
	t.Parallel()
	base := func() Deps {
		h := newBareHarness(t)
		return h.deps
	}
	for _, field := range []string{"Limits.LaunchFailures", "Limits.PromptFailures", "Limits.PromptRetires", "Timeouts.RegistrationIntervals", "PluginContract"} {
		t.Run(field, func(t *testing.T) {
			deps := base()
			switch field {
			case "Limits.LaunchFailures":
				deps.Limits.LaunchFailures = 0
			case "Limits.PromptFailures":
				deps.Limits.PromptFailures = 0
			case "Limits.PromptRetires":
				deps.Limits.PromptRetires = 0
			case "Timeouts.RegistrationIntervals":
				deps.Timeouts.RegistrationIntervals = 0
			case "PluginContract":
				deps.PluginContract = 0
			}
			if _, err := NewMachine(context.Background(), deps, fixture(StateQueued)); err == nil || !strings.Contains(err.Error(), field) {
				t.Fatalf("new machine over a zero %s = %v, want a refusal naming it", field, err)
			}
		})
	}
}

func TestSpawnPersistsTheBootTokenHashBeforeItLaunches(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var spawnsAtPut []int
	h.store.onPut = func(Claim) { spawnsAtPut = append(spawnsAtPut, len(h.rt.CallsOf("Spawn"))) }

	h.launch()

	spec := h.wantCalls("Spawn", 1)[0].Spec
	c := h.claim()
	if spec.Claim != testToken || spec.Issue != "LEGION-209" || spec.Role != claim.RoleImplementer {
		t.Errorf("spawned %+v, want the claim's own identity", spec)
	}
	if spec.Generation != 1 || c.Generation != 1 {
		t.Errorf("generation spawned %d, held %d; want 1", spec.Generation, c.Generation)
	}
	if spec.BootToken == "" || !bytes.Equal(HashBootToken(spec.BootToken), c.BootTokenHash) {
		t.Errorf("the claim holds %x, not the hash of the boot token the launch carried", c.BootTokenHash)
	}
	if spec.ResumeSessionFile != "" || spec.Env["LEGION_ISSUE"] != "LEGION-209" {
		t.Errorf("spawned %+v, want a fresh launch with the specs' environment", spec)
	}
	history := h.store.history()
	first := slices.IndexFunc(history, func(c Claim) bool { return c.State == StateLaunching })
	before := len(history) - len(spawnsAtPut)
	if first < before || history[first].Locator != nil || !bytes.Equal(history[first].BootTokenHash, c.BootTokenHash) || spawnsAtPut[first-before] != 0 {
		t.Errorf("writes %+v (spawns at each %v), want the launch's first to carry its boot token hash before any spawn", history, spawnsAtPut)
	}
	if last := history[len(history)-1]; last.Locator == nil || *last.Locator != h.locator() {
		t.Errorf("last write %+v, want the spawned locator", last)
	}
}

func TestEveryLaunchMintsItsOwnBootToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	first := h.claim().BootTokenHash
	h.observe(runtime.Gone)

	spawns := h.wantCalls("Spawn", 2)
	if spawns[0].Spec.BootToken == spawns[1].Spec.BootToken {
		t.Error("the relaunch reused the first launch's boot token")
	}
	if bytes.Equal(first, h.claim().BootTokenHash) || h.generation() != 2 {
		t.Errorf("after the relaunch: hash %x, generation %d; want a new hash at generation 2", h.claim().BootTokenHash, h.generation())
	}
}

func TestRegisterRecordsTheAgentBeforeItReturns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateShimConnected)

	h.register()

	h.wantState(StateRegistered)
	stored := h.store.load(testToken)
	if stored.State != StateRegistered || stored.Session != session || stored.SessionFile != sessionFile ||
		string(stored.CapabilityHash) != "capability" {
		t.Errorf("stored %+v when register returned, want the session and capability hash", stored)
	}
}

func TestARegistrationThatOvertakesTheHelloStillRegisters(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()

	h.register()
	h.wantState(StateRegistered)
	h.connect()
	h.wantState(StateRegistered)
}

func TestARegistrationThatCannotBePersistedFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateShimConnected)
	h.store.fail("PutClaim", errBoom)

	err := h.handle(RequestRegister{Claim: testToken, Generation: 1, Session: session, SessionFile: sessionFile})
	if !errors.Is(err, errBoom) {
		t.Fatalf("register over a failing store returned %v, want the store's error", err)
	}
}

func TestTheRecordedSessionMayRegisterAgain(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateRegistered, StateReady, StateWorking, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)

			h.must(RequestRegister{Claim: testToken, Generation: 1, Session: session, SessionFile: sessionFile, CapabilityHash: []byte("second"), PluginContract: 23})

			h.wantState(state)
			stored := h.store.load(testToken)
			if got := string(stored.CapabilityHash); got != "second" {
				t.Errorf("stored capability hash %q, want the re-registration's", got)
			}
			if stored.PluginContract != 23 {
				t.Errorf("stored plugin contract %d, want the re-registration's 23", stored.PluginContract)
			}
		})
	}
}

func TestAnotherSessionIsRefusedTheClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.observe(runtime.Gone)

	err := h.handle(RequestRegister{Claim: testToken, Generation: 2, Session: "ses_intruder", SessionFile: "/x.jsonl"})
	if !errors.Is(err, claim.SameAgentRefusal) {
		t.Fatalf("register as another session returned %v, want the same-agent refusal", err)
	}
	if got := h.store.load(testToken).Session; got != session {
		t.Errorf("stored session %q, want %q", got, session)
	}
	h.wantState(StateLaunching)

	h.register()
	if err := h.handle(RequestReady{Claim: testToken, Generation: 2, Session: "ses_intruder"}); !errors.Is(err, claim.SameAgentRefusal) {
		t.Errorf("ready as another session returned %v, want the same-agent refusal", err)
	}
	h.wantState(StateRegistered)
}

func TestAControllersSessionChangeIsRefusedAndItIsRelaunchedOnItsRecordedSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	err := h.handle(RequestRegister{Claim: testToken, Generation: h.generation(), Session: "ses_after_new", SessionFile: "/after-new.jsonl"})
	if !errors.Is(err, claim.SameAgentRefusal) {
		t.Fatalf("register as the session after /new returned %v, want the same-agent refusal", err)
	}
	if got := h.store.load(testToken).Session; got != session {
		t.Fatalf("stored session %q after the refusal, want the recorded %q", got, session)
	}
	h.wantState(StateReady)

	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	if got := h.claim().Session; got != session {
		t.Fatalf("relaunched on session %q, want the recorded %q", got, session)
	}
	h.register()
	h.wantState(StateRegistered)
}

func TestAStaleGenerationIsFenced(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)

	for _, ev := range []Event{
		RequestRegister{Claim: testToken, Generation: 1, Session: session, SessionFile: sessionFile},
		RequestReady{Claim: testToken, Generation: 1, Session: session},
		RequestExit{Claim: testToken, Generation: 1, Session: session, Reason: "old"},
	} {
		if err := h.handle(ev); !errors.Is(err, claim.StaleGeneration) {
			t.Errorf("%T at generation 1 of 2 returned %v, want the stale-generation refusal", ev, err)
		}
	}
	h.must(StreamHello{Claim: testToken, Generation: 1})
	h.must(StreamHello{Claim: testToken, Generation: 1})

	h.wantState(StateLaunching)
	if lines := h.logs.lines("dropped a stale event", "generation"); len(lines) != 1 {
		t.Errorf("stale hello logged %d times, want once: %v", len(lines), lines)
	}
}

func TestReadyResetsTheLaunchBudget(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.observe(runtime.Gone)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.connect()
	h.register()
	h.wantBudgets(Budgets{LaunchFailures: 1})

	h.ready()

	h.wantState(StateReady)
	h.wantBudgets(Budgets{})
	if got := h.store.load(testToken).Budgets; got != (Budgets{}) {
		t.Errorf("stored budgets %+v, want the reset persisted", got)
	}
}

func TestARepeatedReadyIsAcceptedWithoutMovingTheClaim(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateReady, StateWorking, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			h.ready()
			h.wantState(state)
		})
	}
}

func TestABootIntervalWithALiveProcessChangesNothing(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateLaunching, StateShimConnected} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			h.advance(testBoot)
			h.wantCalls("Probe", 1)
			h.advance(testBoot)
			h.wantCalls("Probe", 2)
			h.wantState(state)
			h.wantBudgets(Budgets{})
			h.wantCalls("Stop", 0)
		})
	}
}

func TestABootIntervalWithADeadProcessCountsOneLaunchFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

	h.advance(testBoot)

	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Spawn", 2)
	h.wantCalls("Stop", 0)
	h.wantState(StateLaunching)
	if h.generation() != 2 {
		t.Errorf("generation %d, want the relaunch's 2", h.generation())
	}
}

func deathCharged(state ClaimState) Budgets {
	if state == StateWorking {
		return Budgets{LaunchFailures: 1, Deaths: 1}
	}
	return Budgets{LaunchFailures: 1}
}

func TestAProcessFoundGoneIsRelaunchedAsTheSameSession(t *testing.T) {
	t.Parallel()
	for _, kind := range []runtime.ObservationKind{runtime.Gone, runtime.NotRecordedProcess} {
		for _, state := range liveStates {
			t.Run(string(kind)+"/"+string(state), func(t *testing.T) {
				h := newHarness(t)
				h.reach(state)
				dead := h.locator()

				h.observe(kind)

				h.wantState(StateLaunching)
				h.wantBudgets(deathCharged(state))
				registered := state != StateLaunching && state != StateShimConnected
				if !registered {
					h.wantCalls("Spawn", 2)
					h.wantCalls("Resume", 0)
					return
				}
				resume := h.wantCalls("Resume", 1)[0]
				if resume.Previous == nil || *resume.Previous != dead || resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.Generation != 2 {
					t.Errorf("resumed %+v from %+v, want the same session after the dead incarnation, at generation 2", resume.Spec, resume.Previous)
				}
			})
		}
	}
}

func TestAClosedStreamIsJudgedByAProbe(t *testing.T) {
	t.Parallel()
	for _, state := range liveStates {
		t.Run(string(state)+"/gone", func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			closed := h.locator()
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

			h.must(StreamClosed{Claim: testToken})

			if probe := h.wantCalls("Probe", 1)[0]; probe.Locator != closed {
				t.Errorf("probed %+v, want the claim's process", probe.Locator)
			}
			h.wantState(StateLaunching)
			h.wantBudgets(deathCharged(state))
		})
		t.Run(string(state)+"/alive", func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)

			h.must(StreamClosed{Claim: testToken})

			h.wantState(state)
			h.wantBudgets(Budgets{})
		})
	}
}

func TestUncertainIsNeitherAliveNorGone(t *testing.T) {
	t.Parallel()
	for _, state := range liveStates {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			probesBefore := len(h.calls("Probe"))

			h.observe(runtime.Uncertain)
			h.wantState(state)
			if got := h.claim().UncertainStreak; got != 1 {
				t.Fatalf("uncertain streak %d, want 1", got)
			}
			if got := h.store.load(testToken).UncertainStreak; got != 1 {
				t.Errorf("stored uncertain streak %d, want 1", got)
			}

			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain})
			h.advance(testProbe)
			h.wantCalls("Probe", probesBefore+1)
			if got := h.claim().UncertainStreak; got != 2 {
				t.Fatalf("uncertain streak after a second uncertain probe %d, want 2", got)
			}
			if lines := h.logs.lines("uncertain", "streak=2"); len(lines) != 1 {
				t.Errorf("logged %v, want the streak of 2 once", lines)
			}

			h.advance(testProbe)
			if got := h.claim().UncertainStreak; got != 0 {
				t.Errorf("uncertain streak after an alive probe %d, want 0", got)
			}
			h.wantState(state)
			h.wantBudgets(Budgets{})
		})
	}
}

func TestAProbeTheRuntimeCannotAnswerIsRetriedWithoutAVerdict(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.ScriptProbe(fake.ProbeResult{Err: errBoom})
	h.observe(runtime.Uncertain)

	h.advance(testProbe)
	if got := h.claim().UncertainStreak; got != 1 {
		t.Fatalf("uncertain streak after a failed probe %d, want it unchanged at 1", got)
	}
	h.wantState(StateReady)

	h.advance(testProbe)
	h.wantCalls("Probe", 2)
	if got := h.claim().UncertainStreak; got != 0 {
		t.Errorf("uncertain streak after the retried probe %d, want 0", got)
	}
}

func TestAnEndKeepsTheSessionAndDropsTheLocator(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateReady, StateWorking, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			loc := h.locator()

			request := RequestEnd{Claim: testToken, Reason: "LEGION-208 left implementing"}
			if state != StateWorking {
				h.must(request)
			} else if err := h.handle(request); !errors.Is(err, ErrInTurn) {
				t.Fatalf("an end mid-turn returned %v, want ErrInTurn", err)
			} else {
				h.must(StreamTurnEnd{Claim: testToken})
				h.must(request)
			}

			if lines := h.logs.lines(`msg="supervise: ending the claim's session"`, "claim="+string(testToken), `reason="LEGION-208 left implementing"`); len(lines) != 1 {
				t.Errorf("end lines %q, want one naming the claim and the reason", lines)
			}
			if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != loc {
				t.Errorf("suspended %+v, want %+v", suspend.Locator, loc)
			}
			h.wantState(StateQueued)
			c := h.claim()
			if c.Locator != nil || c.SessionFile != sessionFile || c.Session != session {
				t.Errorf("ended claim %+v, want no locator and the session kept", c)
			}
			if stored := h.store.load(testToken); stored.State != StateQueued || stored.Locator != nil {
				t.Errorf("stored %+v, want the end persisted", stored)
			}
			if state == StateWorking && c.Pending != nil {
				t.Errorf("pending %+v, want the turn's delivery retired", c.Pending)
			}
		})
	}
}

func TestAnEndThatFailsChangesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	loc := h.locator()
	h.rt.FailStop(errBoom)

	if err := h.handle(RequestEnd{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("end returned %v, want the runtime's error", err)
	}
	h.wantState(StateIdle)
	if lines := h.logs.lines(`msg="supervise: the claim's session ended; the claim is queued with its session kept"`); len(lines) != 0 {
		t.Errorf("a failed end logged %q", lines)
	}
	if h.locator() != loc {
		t.Errorf("locator %+v, want %+v", h.locator(), loc)
	}
}

func TestEndingAnEndedClaimIsANoOp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.ended()
	h.must(RequestEnd{Claim: testToken})
	h.wantCalls("Stop", 1)
}

func TestAStartRelaunchesTheSameSessionAfterTheEndedIncarnation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	suspended := h.locator()
	h.must(RequestEnd{Claim: testToken})

	h.must(RequestSpawn{Claim: testToken, Exempt: true})

	resume := h.wantCalls("Resume", 1)[0]
	if resume.Previous == nil || *resume.Previous != suspended || resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.Generation != 2 {
		t.Errorf("resumed %+v waiting out %+v, want the session after the suspended incarnation", resume.Spec, resume.Previous)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.relaunched()
	h.wantState(StateReady)
}

func TestAStartAfterARestartHasNoIncarnationToWaitOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.ended()
	h.restart()

	h.must(RequestSpawn{Claim: testToken, Exempt: true})

	resume := h.wantCalls("Resume", 1)[0]
	if resume.Previous != nil || resume.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("resumed %+v waiting out %+v, want the session and no previous incarnation", resume.Spec, resume.Previous)
	}
}

func TestADeliveryToAnEndedClaimWaitsForItsStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.reportActivity()
	h.ended()

	h.must(RequestDeliver{Claim: testToken, Task: "answer the review"})

	h.wantCalls("Resume", 0)
	h.wantState(StateQueued)
	h.must(RequestSpawn{Claim: testToken})
	h.wantCalls("Resume", 1)
	h.relaunched()
	prompts := h.wantPrompts(2)
	if prompts[1].Message != "answer the review" || prompts[1].DeliveryID != h.pending().ID {
		t.Errorf("sent %+v, want the queued task under its delivery id", prompts[1])
	}
}

func TestStopReleasesAndRetiresTheClaim(t *testing.T) {
	t.Parallel()
	for _, state := range liveStates {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			loc := h.locator()

			h.must(RequestStop{Claim: testToken, By: AskedByOperator})

			wantReleasedAt(t, h, testToken, loc)
			h.wantState(StateQueued)
			if h.claim().Locator != nil || h.clock.Live() != 0 {
				t.Errorf("retired claim %+v with %d timers armed, want no locator and no timers", h.claim(), h.clock.Live())
			}
		})
	}
	t.Run(string(StateQueued), func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateQueued)
		h.must(RequestStop{Claim: testToken, By: AskedByOperator})
		wantReleasedWithNoLocator(t, h, testToken)
		h.wantState(StateQueued)
	})
	t.Run(string(StateExhausted), func(t *testing.T) {
		h := newHarness(t)
		h.specs.err = errBoom
		if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, errBoom) {
			t.Fatalf("spawn returned %v", err)
		}
		h.wantState(StateExhausted)
		h.must(RequestStop{Claim: testToken, By: AskedByOperator})
		wantReleasedWithNoLocator(t, h, testToken)
		h.wantState(StateQueued)
	})
	t.Run("stopped twice", func(t *testing.T) {
		h := newHarness(t)
		h.must(RequestStop{Claim: testToken, By: AskedByOperator})
		first := h.store.load(testToken)
		h.must(RequestStop{Claim: testToken, By: AskedByOperator})
		h.wantCalls("Release", 2)
		h.wantState(StateQueued)
		if second := h.store.load(testToken); !reflect.DeepEqual(second, first) {
			t.Fatalf("stored %+v after the second stop, want the row the first left, %+v", second, first)
		}
	})
}

func wantReleasedAt(t *testing.T, h *harness, token claim.Token, loc runtime.Locator) {
	t.Helper()
	released := h.wantCalls("Release", 1)[0].Released
	if released.Claim != token || released.Locator == nil || *released.Locator != loc {
		t.Errorf("released %+v, want %s at %+v", released, token, loc)
	}
}

func wantReleasedWithNoLocator(t *testing.T, h *harness, token claim.Token) {
	t.Helper()
	released := h.wantCalls("Release", 1)[0].Released
	if released.Claim != token || released.Locator != nil {
		t.Errorf("released %+v, want %s with no locator", released, token)
	}
}

func TestAStopThatFailsChangesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.FailRelease(errBoom)
	if err := h.handle(RequestStop{Claim: testToken, By: AskedByOperator}); !errors.Is(err, errBoom) {
		t.Fatalf("stop returned %v, want the runtime's error", err)
	}
	h.wantState(StateReady)
}

func TestAWorkerClaimsExitReleasesItAndRecordsWhy(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateRegistered, StateReady, StateWorking, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			loc := h.locator()

			h.must(RequestExit{Claim: testToken, Generation: 1, Session: session, Reason: "phase complete"})

			wantReleasedAt(t, h, testToken, loc)
			h.wantCalls("Stop", 0)
			h.wantState(StateQueued)
			if h.claim().Locator != nil {
				t.Error("a retired claim kept its locator")
			}
			if lines := h.logs.lines("exit", "phase complete"); len(lines) != 1 {
				t.Errorf("logged %v, want the exit and its reason once", lines)
			}
		})
	}
}

func TestASuspensionWhoseTaskCannotBeRetiredStillRevokesTheCapability(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		c       Claim
		end     func(h *harness) Event
		restart bool
	}{
		{"suspend", queuedClaim(), func(h *harness) Event { return RequestEnd{Claim: testToken} }, false},
		{"root exit", rootClaim(), func(h *harness) Event {
			return RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"}
		}, false},
		{"root exit, then a restart", rootClaim(), func(h *harness) Event {
			return RequestExit{Claim: rootToken, Generation: h.generation(), Session: session, Reason: "tree waiting"}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, tc.c)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "the finished phase's task", Phase: phase.Implementing})
			h.wantPrompts(1)
			h.store.fail("RetireDelivery", errBoom)

			if err := h.handle(tc.end(h)); !errors.Is(err, errBoom) {
				t.Fatalf("the suspension returned %v, want the store's failure reported", err)
			}

			h.wantState(StateQueued)
			if c := h.claim(); c.CapabilityHash != nil || c.Locator != nil {
				t.Errorf("claim %+v, want the capability revoked and no process recorded", c)
			}
			if stored := h.store.load(h.token); stored.State != StateQueued || stored.CapabilityHash != nil || stored.Locator != nil {
				t.Errorf("stored %+v, want the suspension persisted with the capability revoked", stored)
			}

			h.store.fail("RetireDelivery", nil)
			if tc.restart {
				h.restart()
			}
			h.must(RequestSpawn{Claim: h.token, Exempt: true})
			if d, ok := h.store.delivery(h.token); ok {
				t.Errorf("stored delivery %+v after the resume, want the finished phase's task retired", d)
			}
			h.relaunched()
			h.wantPrompts(1)
		})
	}
}

func TestAWorkerExitWhoseReleaseFailsStillRetiresIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.rt.FailRelease(errBoom)

	h.must(RequestExit{Claim: testToken, Generation: h.generation(), Session: session, Reason: "phase complete"})

	h.wantState(StateQueued)
	if stored := h.store.load(testToken); stored.State != StateQueued || stored.Locator != nil || stored.CapabilityHash != nil {
		t.Errorf("stored %+v, want the claim retired with no process and no capability", stored)
	}
	if lines := h.logs.lines("release", errBoom.Error()); len(lines) != 1 {
		t.Errorf("logged %v, want the failed release named once", lines)
	}
}

func TestAnExitAfterTheDaemonEndedTheProcessIsAccepted(t *testing.T) {
	t.Parallel()
	for _, end := range []struct {
		state ClaimState
		ended func(*harness)
	}{
		{StateQueued, func(h *harness) { h.must(RequestEnd{Claim: testToken}) }},
		{StateQueued, func(h *harness) { h.must(RequestStop{Claim: testToken, By: AskedByOperator}) }},
		{StateExhausted, func(h *harness) {
			for range 3 {
				h.observe(runtime.Gone)
			}
		}},
	} {
		t.Run(string(end.state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			end.ended(h)
			h.wantState(end.state)

			h.must(RequestExit{Claim: testToken, Generation: h.generation(), Session: session, Reason: "shutdown"})

			h.wantState(end.state)
		})
	}
}

func TestAstraStaleIncarnationAfterAGenerationChange(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	old := h.locator()
	h.observe(runtime.Gone)
	current := h.locator()
	if current.Incarnation == old.Incarnation || h.generation() != 2 {
		t.Fatalf("relaunch left incarnation %s at generation %d", current.Incarnation, h.generation())
	}

	for _, kind := range []runtime.ObservationKind{runtime.Gone, runtime.NotRecordedProcess, runtime.Uncertain, runtime.Alive} {
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: old, Kind: kind, At: h.clock.Now()}})
	}
	h.must(StreamHello{Claim: testToken, Generation: 1})

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Resume", 1)
	if h.claim().UncertainStreak != 0 || h.locator() != current {
		t.Errorf("claim %+v, want the current incarnation untouched", h.claim())
	}
	if lines := h.logs.lines("dropped a stale event", old.Incarnation); len(lines) != 1 {
		t.Errorf("the stale incarnation was logged %d times, want once: %v", len(lines), lines)
	}
}

// If this test fails because it is brittle, delete it.
func TestAstraSuspensionNotYetComplete(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	gated := &gatedRuntime{Runtime: h.rt, entered: make(chan struct{}, 1), release: make(chan struct{})}
	h.deps.Runtime = gated
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateIdle)
	suspending := h.locator()

	suspended := make(chan error, 1)
	go func() { suspended <- h.m.Handle(h.ctx, RequestEnd{Claim: testToken}) }()
	select {
	case <-gated.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("suspend never reached the runtime")
	}
	delivered := make(chan error, 1)
	go func() { delivered <- h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the steer"}) }()
	time.Sleep(50 * time.Millisecond)
	if resumes := h.calls("Resume"); len(resumes) != 0 {
		t.Fatal("resumed while the suspension was still in the runtime")
	}
	close(gated.release)
	if err := testwait.Receive(t, "the suspension's answer", suspended); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if err := testwait.Receive(t, "the delivery's answer", delivered); err != nil {
		t.Fatalf("handle: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.must(RequestSpawn{Claim: testToken})

	methods := h.rt.Methods()
	if slices.Index(methods, "Resume") < slices.Index(methods, "Stop") {
		t.Fatalf("runtime calls %v: the resume overlapped the suspension", methods)
	}
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != suspending {
		t.Errorf("resume waits out %+v, want the incarnation being suspended %+v", resume.Previous, suspending)
	}
	h.wantState(StateLaunching)

	h.must(StreamTurnEnd{Claim: testToken})
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: suspending, Kind: runtime.Gone, At: h.clock.Now()}})
	h.wantCalls("Resume", 1)
	h.wantCalls("Spawn", 1)
	h.wantBudgets(Budgets{})
	h.wantState(StateLaunching)
}

func TestAstraDuplicateObservations(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	dead := h.locator()
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}

	h.must(gone)
	h.must(gone)

	h.wantCalls("Resume", 1)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	if lines := h.logs.lines("dropped a stale event", dead.Incarnation); len(lines) != 1 {
		t.Errorf("the duplicate was logged %d times, want once: %v", len(lines), lines)
	}

	h.relaunched()
	h.observe(runtime.Alive)
	h.observe(runtime.Alive)
	h.wantState(StateReady)
	h.wantCalls("Resume", 1)
}

func TestAstraCrashBetweenTurnStartAndDeliveryPersistence(t *testing.T) {
	t.Parallel()
	crash := func(t *testing.T) (*harness, fake.Prompt) {
		t.Helper()
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
		sent := h.wantPrompts(1)[0]
		if stored, ok := h.store.delivery(testToken); !ok || stored.DeliveredAt.IsZero() || !stored.ConfirmedAt.IsZero() {
			t.Fatalf("stored delivery %+v, want it acknowledged and unconfirmed", stored)
		}

		h.restart()
		h.conn.SetStreaming(true)
		h.connect()

		h.wantState(StateWorking)
		h.wantPrompts(1)
		if p := h.pending(); p.ID != sent.DeliveryID || p.ConfirmedAt.IsZero() {
			t.Errorf("pending %+v, want the sent delivery confirmed", p)
		}
		if stored, _ := h.store.delivery(testToken); stored.ConfirmedAt.IsZero() {
			t.Error("the confirmation was not persisted")
		}
		h.conn.SetStreaming(false)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
		if _, ok := h.store.delivery(testToken); !ok {
			t.Fatal("the turn's end retired the delivery the agent's word alone confirmed, want it held for its result")
		}
		return h, sent
	}

	t.Run("its result retires the delivery", func(t *testing.T) {
		h, sent := crash(t)
		h.mustQuiet(StreamPromptResult{Claim: testToken, DeliveryID: sent.DeliveryID, AgentInvoked: true})
		if _, ok := h.store.delivery(testToken); ok {
			t.Error("the delivery outlived its result")
		}
		h.advance(pastARestartsBound)
		h.wantPrompts(1)
	})

	t.Run("with no result a prompt of the task goes out after the bound", func(t *testing.T) {
		h, sent := crash(t)
		h.advance(pastARestartsBound)
		again := h.wantPrompts(2)[1]
		if stored, ok := h.store.delivery(testToken); again.DeliveryID != sent.DeliveryID || !ok || stored.ID != again.DeliveryID {
			t.Errorf("sent again %+v with the stored delivery %+v (held %t), want the task sent under its id %s", again, stored, ok, sent.DeliveryID)
		}
	})
}

func TestAfterARestartAnIdleAgentIsSentTheSameDelivery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	first := h.wantPrompts(1)[0]

	h.restart()
	h.connect()

	second := h.wantPrompts(2)[1]
	if second.DeliveryID != first.DeliveryID {
		t.Errorf("re-sent under %s, want the same delivery id %s", second.DeliveryID, first.DeliveryID)
	}
	h.wantState(StateReady)
}

func TestAstraAnExhaustedClaimStaysExhaustedAcrossARestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	last := h.locator()
	for range 3 {
		last = h.locator()
		h.observe(runtime.Gone)
	}
	h.wantState(StateExhausted)
	h.wantBudgets(Budgets{LaunchFailures: 3})

	h.restart()
	calls := len(h.rt.Calls())
	for _, ev := range []Event{
		StreamHello{Claim: testToken, Generation: h.generation()},
		StreamClosed{Claim: testToken},
		StreamTurnStart{Claim: testToken},
		RuntimeObservation{Observation: runtime.Observation{Locator: last, Kind: runtime.Gone, At: h.clock.Now()}},
	} {
		h.must(ev)
	}
	for _, ev := range []Event{
		RequestSpawn{Claim: testToken},
		RequestSpawn{Claim: testToken, Exempt: true},
		RequestDeliver{Claim: testToken, Task: "try again"},
		RequestRegister{Claim: testToken, Generation: h.generation(), Session: session, SessionFile: sessionFile},
	} {
		var refused *RefusedError
		if err := h.handle(ev); !errors.As(err, &refused) {
			t.Errorf("%T on an exhausted claim returned %v, want a refusal", ev, err)
		}
	}
	h.advance(10 * deadline)

	h.wantState(StateExhausted)
	if got := len(h.rt.Calls()); got != calls {
		t.Errorf("the runtime was asked %v after the restart", h.rt.Methods()[calls:])
	}
}

func TestATurnsStartAndEndAreRecordedAndSurviveARestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})

	h.must(StreamTurnStart{Claim: testToken})
	firstStart := h.clock.Now()
	h.advance(90 * time.Second)
	h.must(StreamTurnEnd{Claim: testToken})
	ended := h.clock.Now()
	if c := h.claim(); !c.LastTurnStart.Equal(firstStart) || !c.LastTurnEnd.Equal(ended) {
		t.Fatalf("the turn's times = %s and %s, want %s and %s", c.LastTurnStart, c.LastTurnEnd, firstStart, ended)
	}

	h.restart()
	if c := h.claim(); !c.LastTurnStart.Equal(firstStart) || !c.LastTurnEnd.Equal(ended) {
		t.Fatalf("after the restart the turn's times = %s and %s, want the stored %s and %s",
			c.LastTurnStart, c.LastTurnEnd, firstStart, ended)
	}

	h.advance(5 * time.Minute)
	h.must(StreamTurnStart{Claim: testToken})
	secondStart := h.clock.Now()
	if c := h.claim(); !c.LastTurnStart.Equal(secondStart) || !c.LastTurnEnd.Equal(ended) {
		t.Fatalf("in the second turn the times = %s and %s, want %s and the first turn's %s",
			c.LastTurnStart, c.LastTurnEnd, secondStart, ended)
	}
	if stored := h.store.load(testToken); !stored.LastTurnStart.Equal(secondStart) || !stored.LastTurnEnd.Equal(ended) {
		t.Fatalf("the stored times = %s and %s, want %s and %s",
			stored.LastTurnStart, stored.LastTurnEnd, secondStart, ended)
	}
}

func TestTerminalCallbackRunsOnlyAfterReadyAndFailurePersist(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var observed []ClaimState
	h.m.OnDurableState(func(c Claim, state ClaimState) {
		if persisted := h.store.load(c.Token); persisted.State != state {
			t.Fatalf("callback state %s ran before persisted claim state %s", state, persisted.State)
		}
		observed = append(observed, state)
	})

	h.reach(StateReady)
	for range 3 {
		h.observe(runtime.Gone)
	}

	if !slices.Equal(observed, []ClaimState{StateReady, StateExhausted}) {
		t.Fatalf("terminal callbacks = %v, want ready then exhausted", observed)
	}
}

func TestATurnStartReportsTheWorkingClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var observed []ClaimState
	h.m.OnDurableState(func(c Claim, state ClaimState) {
		if persisted := h.store.load(c.Token); persisted.State != state {
			t.Errorf("callback state %s ran before persisted claim state %s", state, persisted.State)
		}
		observed = append(observed, state)
	})

	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if !slices.Equal(observed, []ClaimState{StateReady, StateWorking}) {
		t.Fatalf("reported states = %v, want ready then working", observed)
	}
}

func TestEachProcessOfATaskIsRecordedAsStarted(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		begin func(*Claim)
		run   func(*harness) error
	}{
		"started": {run: func(h *harness) error { return h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil) }},
		"adopted": {
			begin: func(c *Claim) { c.State, c.Generation = StateLaunching, 1 },
			run: func(h *harness) error {
				return h.m.AdoptTaskProcess(h.ctx, 1, runtime.Locator{Claim: h.token, Incarnation: "process-of-the-daemon-before"})
			},
		},
		"adopted with its binding": {
			begin: func(c *Claim) { c.State, c.Generation = StateLaunching, 1 },
			run: func(h *harness) error {
				return h.m.AdoptTaskProcess(WithTaskProcessAdoption(h.ctx, map[string]*runtime.Locator{}), 1,
					runtime.Locator{Claim: h.token, Incarnation: "process-of-the-daemon-before"})
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			c := queuedClaim()
			if tc.begin != nil {
				tc.begin(&c)
			}
			h.token = c.Token
			h.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return true, nil }
			var recorded []Claim
			h.deps.LaunchStarted = func(c Claim) bool {
				recorded = append(recorded, c)
				return true
			}
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			if err := tc.run(h); err != nil {
				t.Fatal(err)
			}
			runs := h.claim()
			if len(recorded) != 1 || recorded[0].Generation != 1 || recorded[0].Locator == nil || *recorded[0].Locator != *runs.Locator {
				t.Fatalf("the starts on record are %+v, want the one of generation 1 at %+v", recorded, runs.Locator)
			}
		})
	}
}
