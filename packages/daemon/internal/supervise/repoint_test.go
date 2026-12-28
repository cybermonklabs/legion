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
	return RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.StaleAddress, At: h.clock.Now(),
		AfterTurn: true, Detail: "LEGION_ROLE_PROFILE legacy, now rebuilt"}}
}

func TestAStaleRoleProfileMidTurnRelaunchesOnlyAfterTheTurnEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: testToken})
	stale := h.locator()

	h.must(profileStale(h))
	h.must(profileStale(h))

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
}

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

func TestAProcessReplacementLogsAClaimThatRecordsNoProcess(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, line string
		act        func(h *harness, m *Machine) error
	}{
		{
			name: "the replacement of a process at a stale address",
			line: "the process is alive at a stale address",
			act: func(h *harness, m *Machine) error {
				return h.insideDecision(m, func() error {
					return m.repoint(h.ctx, runtime.Observation{Kind: runtime.StaleAddress,
						At: h.clock.Now(), Detail: "the worker stream moved"})
				})
			},
		},
		{
			name: "the replacement of a process the daemon displaced",
			line: "the process was displaced through no fault of its own",
			act: func(h *harness, m *Machine) error {
				return h.insideDecision(m, func() error {
					return m.displaced(h.ctx, runtime.Observation{Kind: runtime.Gone, Displaced: true,
						At: h.clock.Now(), Detail: "the daemon replaced the pod"})
				})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			stepped := h.clock.Now().Add(-time.Hour)
			working := queuedClaim()
			working.State, working.Locator = StateWorking, nil
			working.Step = StepRecord{At: stepped, TurnStartedAt: stepped, Tool: "bash",
				CallID: "toolu_turn1_0", StartedAt: stepped}
			m := h.machineFor(working)

			if err := tc.act(h, m); err != nil {
				t.Fatalf("the recovery over a claim that records no process = %v, want it to run", err)
			}

			if lines := h.logs.lines(tc.line, noProcessRecorded); len(lines) != 1 {
				t.Fatalf("the lines of this recovery naming the claim's process = %v, want the one saying %q", lines, noProcessRecorded)
			}
		})
	}
}

func (h *harness) insideDecision(m *Machine, step func() error) error {
	h.t.Helper()
	m.mu.Lock()
	defer m.unlock()
	m.section = "insideDecision"
	return step()
}
