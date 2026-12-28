package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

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

func TestEveryReplacementOfARunningProcessStopsItBeforeItsStartChargingNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		up   func(*testing.T) (*harness, func())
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
				case "Stop":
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

func TestAStopFirstReplacementWhoseStopTheRuntimeRefusesGoesStraightOnToItsStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	running := h.locator()
	refused := errors.New("its launcher is not connected and dials a stream this daemon has moved from")
	h.rt.FailStop(refused)
	before := len(h.rt.Calls())

	h.observe(runtime.StaleAddress)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	var stops, resumes []fake.Call
	for _, call := range h.rt.Calls()[before:] {
		switch call.Method {
		case "Stop":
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

func TestAStaleAddressWhileLaunchingRelaunchesAgainChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestEnd{Claim: testToken})
	h.wantState(StateQueued)
	h.must(RequestSpawn{Claim: testToken, Exempt: true})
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

func TestAStaleAddressMidTurnInterruptsTheTaskChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: testToken})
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

func profileStale(h *harness) RuntimeObservation {
	return staleAfterTurn(h, "LEGION_ROLE_PROFILE legacy, now rebuilt")
}

func staleAfterTurn(h *harness, detail string) RuntimeObservation {
	return RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.StaleAddress, At: h.clock.Now(),
		AfterTurn: true, Detail: detail}}
}

var movesThatWaitForTheTurn = map[string]string{
	"the role profile":  "LEGION_ROLE_PROFILE legacy, now rebuilt",
	"the worker stream": "pod issue-1 (uid u1) holds addresses a pod launched now is not handed: --connect tcp://192.0.2.5:13371, now tcp://192.0.2.7:13371",
	"the daemon's API":  "role implementer runs generation 1, started with addresses a generation started now is not handed: LEGION_DAEMON_URL http://192.0.2.5:13370, now http://192.0.2.7:13370",
	"Envoy":             "role implementer runs generation 1, started with addresses a generation started now is not handed: ENVOY_URL http://192.0.2.5:9020, now http://192.0.2.7:9020",
	"NATS":              "role implementer runs generation 1, started with addresses a generation started now is not handed: ENVOY_NATS_URL nats://192.0.2.5:4222, now nats://192.0.2.7:4222",
}

func TestAStaleRoleProfileMidTurnRelaunchesOnlyAfterTheTurnEnds(t *testing.T) {
	t.Parallel()
	for moved, detail := range movesThatWaitForTheTurn {
		t.Run(moved, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
			h.must(StreamTurnStart{Claim: testToken})
			stale := h.locator()

			h.must(staleAfterTurn(h, detail))
			h.must(staleAfterTurn(h, detail))
			// No timer ends the hold: a week on the clock fires every timer the claim holds, and
			// the next reading of the moved address still waits for the turn.
			h.advance(7 * 24 * time.Hour)
			h.must(staleAfterTurn(h, detail))

			h.wantState(StateWorking)
			h.wantCalls("Resume", 0)
			h.wantCalls("Stop", 0)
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
			h.wantCalls("Resume", 1)
		})
	}
}

func TestAStaleRoleProfileOutsideATurnRelaunchesAtOnce(t *testing.T) {
	t.Parallel()
	for moved, detail := range movesThatWaitForTheTurn {
		for _, state := range []ClaimState{StateReady, StateIdle} {
			t.Run(moved+"/"+string(state), func(t *testing.T) {
				h := newHarness(t)
				h.reach(state)

				h.must(staleAfterTurn(h, detail))

				h.wantState(StateLaunching)
				h.wantBudgets(Budgets{})
				h.wantCalls("Resume", 1)
			})
		}
	}
}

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

	h.must(RequestStop{Claim: testToken, By: AskedByOperator})

	if h.m.turnRepoint != nil {
		t.Errorf("the relaunch still waits for a turn of a process the claim no longer runs: %+v", *h.m.turnRepoint)
	}
	h.wantCalls("Resume", 0)
}
