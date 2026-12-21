package supervise

// A process the runtime reports StaleAddress — alive, but holding an address a process launched now
// is not handed (LEGION-592: an address the daemon hands its processes moved, as the worker stream
// does when the daemon restarts with advertise_host, bind with no advertise_host, or
// worker_stream_port changed) — is not a death: these tests pin that the claim is relaunched at once
// through the launch path a death uses (a Resume of its recorded session, or a Spawn when it has
// none), that the stale observation itself is never charged though a relaunch the runtime refuses
// is, and that a held suspension ends in a suspension instead.

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// A claim found at a stale address in any live state is relaunched at once, charged nothing — unlike
// a death, which always charges a launch failure (TestAProcessFoundGoneIsRelaunchedAsTheSameSession).
// One whose agent never registered (a first launch's launching, or shim_connected) has no session
// to resume, so it is relaunched the way a death before registration is: a Spawn again (over its
// existing Sandbox, under the Sandbox runtime). Every other is a Resume of its recorded session,
// after the stale incarnation. Either way the relaunch is the next generation, and its agent
// registers and is ready again.
func TestAStaleAddressRelaunchesTheClaimChargingNothing(t *testing.T) {
	t.Parallel()
	for _, state := range liveStates {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			stale := h.locator()

			h.observe(runtime.StaleAddress)

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			if registered := state != StateLaunching && state != StateShimConnected; registered {
				resume := h.wantCalls("Resume", 1)[0]
				if resume.Previous == nil || *resume.Previous != stale || resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.Generation != 2 {
					t.Fatalf("resumed %+v from %+v, want the recorded session after the stale incarnation, at generation 2", resume.Spec, resume.Previous)
				}
			} else {
				spawned := h.wantCalls("Spawn", 2)[1]
				if spawned.Spec.ResumeSessionFile != "" || spawned.Spec.Generation != 2 {
					t.Fatalf("relaunched with %+v, want a fresh spawn at generation 2: the claim recorded no session", spawned.Spec)
				}
				h.wantCalls("Resume", 0)
			}
			h.relaunched()
			h.wantState(StateReady)
		})
	}
}

// Every replacement of a process that still runs and that nothing else asked to stop stops it
// before its start (stopsFirst): a stale address, here the controller's role profile the
// controller keeper reports on any runtime, a reviewer's moved head, the stall backstop and a
// controller turn past its bound, beside the stale plugin
// (TestAStalePluginRelaunchesTheClaimChargingNothing). The fake refuses a Resume over a process
// nothing stopped, as the tmux runtime does once its stop grace is spent
// (fake.Runtime.RefuseRunningPrevious), so the one resume each case asks for comes up only because
// the replacement stopped the running process first, and nothing is charged.
func TestEveryReplacementOfARunningProcessStopsItBeforeItsStartChargingNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// up walks a claim to where the replacement is raised, and answers what raises it.
		up func(*testing.T) (*harness, func())
	}{
		{"a stale address", func(t *testing.T) (*harness, func()) {
			h := controllerUp(t)
			return h, func() { h.must(profileStale(h)) }
		}},
		{"a reviewer's moved head", func(t *testing.T) (*harness, func()) {
			h, recorded := newReviewerHarness(t, "head-1")
			h.reach(StateIdle)
			recorded.set("head-2")
			h.specs.setReviewHead("head-2")
			return h, func() { h.must(ReviewHeadMoved{Claim: h.token, Generation: h.generation(), Head: "head-2"}) }
		}},
		{"the stall backstop", func(t *testing.T) (*harness, func()) {
			h := newHarness(t)
			h.workingOnATask("implement the plan")
			h.advance(time.Minute)
			h.stepped("bash", "toolu_turn1_0", toolArgs, false)
			last := h.clock.Now()
			h.advance(backstopBound + time.Minute)
			return h, func() { h.must(h.backstop(last)) }
		}},
		{"a controller turn past its bound", func(t *testing.T) (*harness, func()) {
			h := controllerUp(t)
			start := h.inATurn()
			h.advance(turnBound + time.Minute)
			return h, func() { h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start}) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, raise := tc.up(t)
			running := h.locator()
			h.rt.RefuseRunningPrevious = true
			before := len(h.rt.Calls())

			raise()

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			calls := h.rt.Calls()[before:]
			stopped, resumed, resumes := -1, -1, 0
			for i, call := range calls {
				switch call.Method {
				case "Suspend":
					if stopped < 0 && call.Locator == running {
						stopped = i
					}
				case "Resume":
					if resumed < 0 {
						resumed = i
					}
					resumes++
				}
			}
			if resumes != 1 || stopped < 0 || stopped > resumed || calls[resumed].Previous == nil || *calls[resumed].Previous != running {
				t.Fatalf("the runtime saw %+v, want the running process %+v suspended before the one resume after it", calls, running)
			}
		})
	}
}

// A stop-first replacement whose stop the runtime refuses goes straight on to its start: the
// Sandbox runtime refuses at once the stop of a role whose launcher dials a stream this daemon has
// moved from, a process it reports at a stale address, and its Resume replaces that pod. The
// refusal is logged at Warn and is no failure of the launch: nothing is charged, the one Resume
// follows over the process the stop could not reach, and the start that comes up leaves no
// unconfirmed stop behind.
func TestAStopFirstReplacementWhoseStopTheRuntimeRefusesGoesStraightOnToItsStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	running := h.locator()
	refused := errors.New("its launcher is not connected and dials a stream this daemon has moved from")
	h.rt.FailSuspend(refused)
	before := len(h.rt.Calls())

	h.observe(runtime.StaleAddress)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	var stops, resumes []fake.Call
	for _, call := range h.rt.Calls()[before:] {
		switch call.Method {
		case "Suspend":
			stops = append(stops, call)
		case "Resume":
			if len(stops) == 0 {
				t.Fatalf("the runtime saw a Resume before any stop: %+v", h.rt.Calls()[before:])
			}
			resumes = append(resumes, call)
		}
	}
	if len(stops) != 1 || stops[0].Locator != running || len(resumes) != 1 || resumes[0].Previous == nil || *resumes[0].Previous != running {
		t.Fatalf("stops %+v, resumes %+v, want the one refused stop of %+v and the one Resume over it after", stops, resumes, running)
	}
	if warned := h.logs.lines("level=WARN", "did not confirm the stop of the running process this launch replaces", refused.Error()); len(warned) != 1 {
		t.Fatalf("warned %v, want the refused stop logged once at Warn", warned)
	}
	h.m.mu.Lock()
	unconfirmed := h.m.stopUnconfirmed
	h.m.mu.Unlock()
	if unconfirmed {
		t.Fatal("the start that came up left the refused stop recorded as unconfirmed")
	}
	h.relaunched()
	h.wantState(StateReady)
	h.wantBudgets(Budgets{})
}

// A claim mid-launch — relaunching already, its shim not yet connected to this daemon at all —
// found at a stale address is relaunched again, the same session once more: the runtime has no
// notion of registration, so a stale pod is reported whatever state the claim's own machine is
// in, and the machine must not wait for a hello that pod can never send.
func TestAStaleAddressWhileLaunchingRelaunchesAgainChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
	h.wantState(StateSuspended)
	h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
	h.wantState(StateLaunching)

	h.observe(runtime.StaleAddress)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	if resumed := h.wantCalls("Resume", 2)[1]; resumed.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("relaunched with %+v, want the recorded session resumed again", resumed.Spec)
	}
	h.relaunched()
	h.wantState(StateReady)
}

// The stale observation is free, but the relaunch it starts is a launch like any other: one the
// runtime refuses is a launch failure, tried again at once (launch). A death charges one more for
// the death itself (TestAResumeTheRuntimeRefusesIsALaunchFailure); this charges only the refusal.
func TestAStaleAddressWhoseRelaunchIsRefusedChargesThatLaunchFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.ScriptResume(fake.SpawnResult{Err: errBoom})

	h.observe(runtime.StaleAddress)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Resume", 2)
}

// A process found at a stale address mid-turn is replaced mid-turn: that turn used the addresses
// the process holds, and the relaunch ends it. The task goes back to waiting first (interrupted),
// but unlike a death nothing is charged. A turn in flight is lost; the agent resumes from its last
// saved turn once the relaunch registers.
func TestAStaleAddressMidTurnInterruptsTheTaskChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	sent := h.wantPrompts(1)[0].DeliveryID

	h.observe(runtime.StaleAddress)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	if p := h.pending(); !p.Interrupted || p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the stale observation = %+v, want the task %s taken back, unconfirmed and interrupted", p, sent)
	}
	stored := h.store.load(testToken)
	if stored.Pending == nil || stored.ServingGeneration != 0 {
		t.Fatalf("stored claim %+v, want the task kept and no run served", stored)
	}

	h.relaunched()
	if resent := h.wantPrompts(2)[1]; resent.DeliveryID != sent {
		t.Fatalf("re-sent %+v, want the task under its id %s", resent, sent)
	}
}

// A held suspension — the workflow asked to suspend a working claim, and the machine is waiting
// for its turn to end before it acts — is not waited out for a process at a stale address, which
// is replaced at once whatever it is doing (repoint), and whose turn may never report its end at
// all when the address that moved is the worker stream's. The stale observation ends the hold as a
// death does (endHeld): the claim is suspended at once and charged nothing, and no pod is launched
// only to be suspended by the suspension's retry.
func TestAStaleAddressWithAHeldSuspensionSuspendsTheClaimChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: testToken})
	loc := h.locator()
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn = %v, want ErrSuspendHeld", err)
	}
	if claim := h.claim(); !claim.SuspensionHeld {
		t.Fatalf("claim %+v after a mid-turn suspend, want a held suspension", claim)
	}

	h.observe(runtime.StaleAddress)

	h.wantState(StateSuspended)
	h.wantBudgets(Budgets{})
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
		t.Fatalf("suspended %+v, want the stale process %+v", suspend.Locator, loc)
	}
	h.wantCalls("Spawn", 1)
	h.wantCalls("Resume", 0)
	if claim := h.claim(); claim.SuspensionHeld {
		t.Fatalf("claim %+v after the stale observation, want the held suspension ended", claim)
	}
}

// profileStale is the runtime finding the claim's process at the one address that leaves it
// working, the role profile it was launched on (runtime.Observation.AfterTurn), as the Sandbox
// runtime's address record and the controller keeper's claim_launches row report a switch of
// `role_profile`.
func profileStale(h *harness) RuntimeObservation {
	return RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.StaleAddress, At: h.clock.Now(),
		AfterTurn: true, Detail: "LEGION_ROLE_PROFILE legacy, now rebuilt"}}
}

// A process whose role profile alone moved keeps the turn it is in: the observation, and every
// later one while the turn runs, changes nothing, takes no task back and relaunches nothing, and
// the end of that turn relaunches it once, in its recorded session, charged nothing, as any stale
// address is (holdRepoint, afterTurn). Every other stale address is replaced mid-turn
// (TestAStaleAddressMidTurnInterruptsTheTaskChargingNothing).
func TestAStaleRoleProfileMidTurnRelaunchesOnlyAfterTheTurnEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	stale := h.locator()

	h.must(profileStale(h))
	h.must(profileStale(h))

	h.wantState(StateWorking)
	h.wantCalls("Resume", 0)
	h.wantCalls("Suspend", 0)
	if p := h.pending(); p.Interrupted || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending while the turn runs = %+v, want the task the turn confirmed, untouched", p)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	resume := h.wantCalls("Resume", 1)[0]
	if resume.Previous == nil || *resume.Previous != stale || resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.Generation != 2 {
		t.Fatalf("resumed %+v from %+v, want the recorded session after the stale incarnation, at generation 2", resume.Spec, resume.Previous)
	}
	h.relaunched()
	h.wantState(StateReady)
}

// A process whose role profile alone moved and that runs no turn is relaunched at once, as every
// stale address is: nothing is left to wait for.
func TestAStaleRoleProfileOutsideATurnRelaunchesAtOnce(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateReady, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)

			h.must(profileStale(h))

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			h.wantCalls("Resume", 1)
		})
	}
}

// A claim whose process goes while its relaunch waits for the turn drops the hold with that
// process (letGo): nothing relaunches for a profile the next launch is handed anyway.
func TestAStaleRoleProfileHeldForATurnIsDroppedWithItsProcess(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(profileStale(h))
	if h.m.turnRepoint == nil {
		t.Fatal("no relaunch is held for the turn")
	}

	h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})

	if h.m.turnRepoint != nil {
		t.Errorf("the relaunch still waits for a turn of a process the claim no longer runs: %+v", *h.m.turnRepoint)
	}
	h.wantCalls("Resume", 0)
}
