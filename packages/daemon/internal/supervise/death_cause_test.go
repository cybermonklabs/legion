package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestADeadWorkerIsRestartedInItsSessionAndToldWhyItDied(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	if h.claim().LastReady.IsZero() {
		t.Fatal("the ready claim records no ready time")
	}
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	dead := h.locator()

	const detail = "pod legion-legion-209 (uid 8a1f) ended: the node was drained"
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now(), Detail: detail}})

	if got := h.claim().LastDeathCause; got != string(runtime.Gone)+": "+detail {
		t.Fatalf("the claim records the death as %q, want the runtime's own account of it", got)
	}
	h.relaunched()
	resumed := h.wantCalls("Resume", 1)[0]
	if resumed.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("the restart was %+v, want a resume of the claim's own session %s", resumed.Spec, sessionFile)
	}
	prompt := h.wantPrompts(2)[1].Message
	for _, want := range []string{detail, "tool calls in flight were never answered", "subagents and background jobs of that turn are gone", "implement the plan"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the restarted worker's first prompt is %q, want it to name %q", prompt, want)
		}
	}
	if got := h.claim().LastReady; !got.Equal(h.clock.Now()) {
		t.Errorf("the relaunched claim's ready time is %s, want the moment its new agent said it was ready, %s", got, h.clock.Now())
	}
}

// Each run here stays up for an hour before its death, so each death's launch failure starts the launch count over
// and the deaths with work outstanding are the count under test.
func TestThreeDeathsInTurnsFailTheClaimAndANormalTurnBetweenThemClearsTheCount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})

	h.clock.setNow(h.clock.Now().Add(61 * time.Minute))
	h.observe(runtime.Gone)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	h.relaunched()

	h.must(StreamTurnStart{Claim: testToken})
	h.clock.setNow(h.clock.Now().Add(61 * time.Minute))
	h.observe(runtime.Gone)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 2})
	h.relaunched()

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantBudgets(Budgets{LaunchFailures: 1})

	h.must(StreamTurnStart{Claim: testToken})
	h.clock.setNow(h.clock.Now().Add(61 * time.Minute))
	h.observe(runtime.Gone)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	h.wantState(StateLaunching)
}

func TestADeathWithNoTurnOpenAndNothingPendingIsNotCounted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the idle claim holds %+v, want nothing pending", p)
	}

	// Each run stays up for an hour before it dies, so each death's launch failure starts the count over: the deaths
	// within the hour of each ready are TestAClaimsDeathsAfterReadyCountTowardItsLaunchLimitUnlessItsRunStayedUp's.
	for death := 1; death <= 3; death++ {
		h.clock.setNow(h.clock.Now().Add(61 * time.Minute))
		h.observe(runtime.Gone)
		h.wantBudgets(Budgets{LaunchFailures: 1})
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
	}
	h.wantState(StateIdle)
}

func TestADeathEndsTheTurnItInterruptedSoLaterIdleDeathsAreNotCharged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.advance(time.Minute)
	h.must(StreamTurnStart{Claim: testToken})
	h.advance(time.Minute)
	h.observe(runtime.Gone)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	h.relaunched()
	if p := h.claim().Pending; p == nil || !relaunchTask(p.ID) {
		t.Fatalf("the relaunched claim holds %+v, want the relaunch's sentence pending and nothing else", p)
	}

	// Each later run stays up for an hour before it dies, so its launch failure starts the count over.
	for death := 2; death <= testLimits().LaunchFailures; death++ {
		h.clock.setNow(h.clock.Now().Add(61 * time.Minute))
		h.observe(runtime.Gone)
		if got := h.state(); got == StateFailed {
			t.Fatalf("death %d of the parked agent left the claim %s with budgets %+v, want it relaunched: "+
				"the turn the first death interrupted is over", death, got, h.budgets())
		}
		h.relaunched()
	}

	h.wantState(StateReady)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
}

func TestAFailedStartIsKeptBesideTheLastDeathsCause(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	const detail = "pod legion-legion-209 (uid 8a1f) ended: OOMKilled"
	dead := h.locator()
	h.rt.ScriptResume(fake.SpawnResult{Err: errBoom})

	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now(), Detail: detail}})

	c := h.claim()
	if !strings.Contains(c.LastDeathCause, detail) {
		t.Errorf("the claim records the death as %q, want %q", c.LastDeathCause, detail)
	}
	if !strings.Contains(c.LastStartFailure, errBoom.Error()) {
		t.Errorf("the claim records the failed start as %q, want the runtime's refusal %q", c.LastStartFailure, errBoom)
	}
	if stored := h.store.load(testToken); stored.LastDeathCause != c.LastDeathCause || stored.LastStartFailure != c.LastStartFailure {
		t.Errorf("stored causes %q / %q, want them persisted as %q / %q",
			stored.LastDeathCause, stored.LastStartFailure, c.LastDeathCause, c.LastStartFailure)
	}
}

func TestAFailedStartsCauseGoesWhenTheAgentComesUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.rt.ScriptResume(fake.SpawnResult{Err: errBoom})
	h.observe(runtime.Gone)
	if got := h.claim().LastStartFailure; !strings.Contains(got, errBoom.Error()) {
		t.Fatalf("the claim records the failed start as %q, want the runtime's refusal %q", got, errBoom)
	}
	death := h.claim().LastDeathCause

	h.advance(time.Minute)
	h.relaunched()

	h.wantState(StateReady)
	for name, got := range map[string]Claim{"the machine's claim": h.claim(), "the stored claim": h.store.load(testToken)} {
		if got.LastStartFailure != "" {
			t.Errorf("%s still records the start failure %q after its agent came up, want none", name, got.LastStartFailure)
		}
		if death == "" || got.LastDeathCause != death {
			t.Errorf("%s records the death as %q, want the cause it died of, %q", name, got.LastDeathCause, death)
		}
	}
}

func TestAClaimCauseTimeIsRecordedAgainForTheSameText(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.deps.Limits = Limits{LaunchFailures: 10, PromptFailures: 3, PromptRetires: 2}
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	const detail = "pod legion-legion-209 (uid 8fdd52cc) ended: init container workspace-init exited 1"
	died := func() {
		t.Helper()
		h.rt.ScriptResume(fake.SpawnResult{Err: errBoom})
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now().Add(-time.Minute), Detail: detail}})
		h.wantState(StateLaunching)
	}
	want := func(what string, death, startFailure time.Time) {
		t.Helper()
		for name, got := range map[string]Claim{"the machine's claim": h.claim(), "the stored claim": h.store.load(testToken)} {
			if !got.LastDeathAt.Equal(death) {
				t.Errorf("%s %s records its death %q at %s, want %s", name, what, got.LastDeathCause, got.LastDeathAt, death)
			}
			if !got.LastStartFailureAt.Equal(startFailure) {
				t.Errorf("%s %s records its start failure %q at %s, want %s", name, what, got.LastStartFailure, got.LastStartFailureAt, startFailure)
			}
		}
	}

	first := h.clock.Now()
	died()
	death, refusal := h.claim().LastDeathCause, h.claim().LastStartFailure
	if !strings.Contains(death, detail) || !strings.Contains(refusal, errBoom.Error()) {
		t.Fatalf("the claim records the death %q and the start failure %q, want the runtime's account %q and its refusal %q", death, refusal, detail, errBoom)
	}
	want("after the death whose relaunch was refused", first, first)

	h.advance(time.Minute)
	want("a minute on, with no cause recorded since", first, first)

	second := h.clock.Now()
	died()
	if got := h.claim(); got.LastDeathCause != death || got.LastStartFailure != refusal {
		t.Fatalf("the second death and refusal read %q and %q, want the same text as the first, %q and %q",
			got.LastDeathCause, got.LastStartFailure, death, refusal)
	}
	want("after the same death and the same refusal a minute later", second, second)

	h.advance(time.Minute)
	h.relaunched()
	want("after its agent came up", second, time.Time{})

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.advance(10 * time.Minute)
	want("after a turn and ten minutes", second, time.Time{})
}

func TestTheBootsClearOfAStaleStartFailureTakesItsTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state   ClaimState
		dropped bool
	}{{StateReady, true}, {StateWorking, true}, {StateIdle, true}, {StateLaunching, false}, {StateQueued, false}} {
		c := Claim{State: tc.state, LastStartFailure: "the launcher refused the start", LastStartFailureAt: epoch,
			LastDeathCause: "gone: OOMKilled", LastDeathAt: epoch}
		if got := DropStaleStartFailure(&c); got != tc.dropped {
			t.Errorf("DropStaleStartFailure of a %s claim = %v, want %v", tc.state, got, tc.dropped)
		}
		if tc.dropped && (c.LastStartFailure != "" || !c.LastStartFailureAt.IsZero()) {
			t.Errorf("a %s claim kept the start failure %q at %v after the clear, want neither", tc.state, c.LastStartFailure, c.LastStartFailureAt)
		}
		if !tc.dropped && (c.LastStartFailure == "" || !c.LastStartFailureAt.Equal(epoch)) {
			t.Errorf("a %s claim holds the start failure %q at %v after the boot, want it kept at %v", tc.state, c.LastStartFailure, c.LastStartFailureAt, epoch)
		}
		if !c.LastDeathAt.Equal(epoch) {
			t.Errorf("a %s claim's death time is %v after the boot, want it kept at %v", tc.state, c.LastDeathAt, epoch)
		}
	}
}

func TestTheCausesAndTheReadyTimeSurviveARestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	before := h.claim()

	h.restart()

	after := h.claim()
	switch {
	case after.LastDeathCause != before.LastDeathCause:
		t.Errorf("after the restart the death cause is %q, want %q", after.LastDeathCause, before.LastDeathCause)
	case !after.LastReady.Equal(before.LastReady):
		t.Errorf("after the restart the ready time is %s, want %s", after.LastReady, before.LastReady)
	case after.LastReady.IsZero():
		t.Error("the restarted claim records no ready time")
	}
}
