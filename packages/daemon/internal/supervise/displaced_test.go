package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func (h *harness) observeDisplaced(kind runtime.ObservationKind) {
	h.t.Helper()
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: kind, At: h.clock.Now(), Displaced: true}})
}

func TestAProcessEndedWithAPodTheDaemonReplacedIsRelaunchedChargingNothing(t *testing.T) {
	t.Parallel()
	for _, kind := range []runtime.ObservationKind{runtime.Gone, runtime.NotRecordedProcess} {
		for _, state := range liveStates {
			t.Run(string(kind)+"/"+string(state), func(t *testing.T) {
				h := newHarness(t)
				h.reach(state)
				ended := h.locator()

				h.observeDisplaced(kind)

				h.wantState(StateLaunching)
				h.wantBudgets(Budgets{})
				if registered := state != StateLaunching && state != StateShimConnected; registered {
					resume := h.wantCalls("Resume", 1)[0]
					if resume.Previous == nil || *resume.Previous != ended || resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.Generation != 2 {
						t.Fatalf("resumed %+v from %+v, want the recorded session after the ended incarnation, at generation 2", resume.Spec, resume.Previous)
					}
				} else {
					spawned := h.wantCalls("Spawn", 2)[1]
					if spawned.Spec.ResumeSessionFile != "" || spawned.Spec.Generation != 2 {
						t.Fatalf("relaunched with %+v, want a fresh spawn at generation 2: the claim recorded no session", spawned.Spec)
					}
				}
				h.relaunched()
				h.wantState(StateReady)
			})
		}
	}
}

func TestReplacementsMidTurnNeverFailTheClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})

	for replaced := 1; replaced <= testLimits().LaunchFailures+1; replaced++ {
		h.observeDisplaced(runtime.NotRecordedProcess)

		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
	}
}

func TestAReplacementsHoldRelaunchesTheSessionOfTheCutOffTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.must(StreamTurnStart{Claim: h.token})
	ended := h.locator()

	if err := h.m.HoldForPodReplacement(h.ctx, testRound, *h.claim().UpdateOpenedAt, ended.Incarnation, "replacement-1"); err != nil {
		t.Fatalf("the hold of the claim's process = %v, want it held", err)
	}
	if err := h.handle(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 2)})
	h.observeDisplaced(runtime.Gone)
	h.relaunched()

	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != ended || resume.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("resumed %+v from %+v, want the claim's own session after the replaced incarnation", resume.Spec, resume.Previous)
	}
	h.wantBudgets(Budgets{})
}

func TestAReleasedHoldLeavesTheClaimAfterTheTurnThatEndedUnderIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.must(StreamTurnStart{Claim: h.token})
	opened, incarnation := *h.claim().UpdateOpenedAt, h.locator().Incarnation

	for _, stale := range []struct {
		name        string
		round       string
		opened      time.Time
		incarnation string
	}{
		{"another pod's round", PodRound(testOtherPod), opened, incarnation},
		{"another process", testRound, opened, "another-incarnation"},
		{"another opening of the round", testRound, opened.Add(time.Second), incarnation},
	} {
		if err := h.m.HoldForPodReplacement(h.ctx, stale.round, stale.opened, stale.incarnation, "replacement-0"); !errors.Is(err, ErrPodReplacementStale) {
			t.Fatalf("a hold over %s = %v, want ErrPodReplacementStale", stale.name, err)
		}
	}
	h.m.mu.Lock()
	busy := h.m.HoldForPodReplacement(h.ctx, testRound, opened, incarnation, "replacement-0")
	h.m.mu.Unlock()
	if !errors.Is(busy, ErrMachineBusy) {
		t.Fatalf("a hold while the machine decides = %v, want ErrMachineBusy", busy)
	}

	if err := h.m.HoldForPodReplacement(h.ctx, testRound, opened, incarnation, "replacement-1"); err != nil {
		t.Fatalf("the hold of the claim's process = %v, want it held", err)
	}
	if err := h.handle(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	h.must(RoundHoldReleased{Claim: h.token, Hold: PodReplacementHold{Incarnation: incarnation, Operation: "replacement-0", PodUID: testRoundPod}})

	hold := h.claim().PodReplacement
	if hold.Operation != "replacement-1" || !hold.Matches(h.claim().Locator) {
		t.Fatalf("the claim holds %+v after a release of another replacement, want replacement-1 still holding its process", hold)
	}
	if err := h.store.ReleasePodReplacement(h.ctx, h.token, hold); err != nil {
		t.Fatal(err)
	}
	h.must(RoundHoldReleased{Claim: h.token, Hold: hold})
	if left := h.claim().PodReplacement; left != (PodReplacementHold{}) {
		t.Fatalf("the claim holds %+v after its hold was released, want none", left)
	}
	h.wantState(StateIdle)
}

func TestAReplacementsHoldSurvivesAFailedDeparture(t *testing.T) {
	t.Parallel()
	for _, tc := range claimWriteFailures() {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.inPod(testRoundPod)
			h.openUpdate(testRound, testReasons)
			h.must(StreamTurnStart{Claim: h.token})
			ended := h.locator()
			if err := h.m.HoldForPodReplacement(h.ctx, testRound, *h.claim().UpdateOpenedAt, ended.Incarnation, "replacement-1"); err != nil {
				t.Fatal(err)
			}
			if err := h.handle(StreamTurnEnd{Claim: h.token}); err != nil {
				t.Fatal(err)
			}

			h.store.fail("PutClaim", tc.err)
			gone := RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), Displaced: true}}
			if err := h.handle(gone); !errors.Is(err, tc.err) {
				t.Fatalf("the failed departure returned %v, want %v", err, tc.err)
			}
			h.store.fail("PutClaim", nil)
			if c := h.store.load(h.token); c.PodReplacement.Operation != "replacement-1" || !c.PodReplacement.Matches(c.Locator) {
				t.Fatalf("the store holds %+v after the failed departure, want replacement-1 still holding the process", c.PodReplacement)
			}
			h.wantCalls("Resume", 0)

			h.clock.setNow(h.clock.Now().Add(testProbe))
			h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 2)})
			h.must(gone)
			h.relaunched()
			h.wantBudgets(Budgets{})
			if hold := h.store.load(h.token).PodReplacement; hold != (PodReplacementHold{}) {
				t.Fatalf("the relaunched claim still stores the hold %+v", hold)
			}
		})
	}
}
