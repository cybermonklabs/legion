package supervise

import (
	"errors"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (h *harness) observePodEnd(kind runtime.ObservationKind, reading runtime.PodEndReading) {
	h.t.Helper()
	h.must(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: kind, At: h.clock.Now(), EndReading: reading,
	}})
}

const owedTask = "implement the plan"

func farPastTheLimit() int { return testLimits().LaunchFailures + 5 }

func TestAnEvictedPodsRoleIsContinuedChargingNoDeathAndSentItsTaskAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		reading runtime.PodEndReading
		want    Budgets
	}{
		{name: "something outside the pod ended it", reading: runtime.PodEndNotOurs},
		{name: "the end was read neither way", want: Budgets{LaunchFailures: 1, Deaths: 1}},
	} {
		for _, kind := range outsideEndClaims {
			for _, observed := range []runtime.ObservationKind{runtime.Gone, runtime.NotRecordedProcess} {
				t.Run(tc.name+"/"+kind.name+"/"+string(observed), func(t *testing.T) {
					h := owingTask(t, kind.claim(), kind.task)
					ended := h.locator()

					h.observePodEnd(observed, tc.reading)

					h.wantState(StateLaunching)
					h.wantBudgets(tc.want)
					resume := h.wantCalls("Resume", 1)[0]
					if resume.Previous == nil || *resume.Previous != ended || resume.Spec.ResumeSessionFile != sessionFile {
						t.Fatalf("resumed %+v from %+v, want the claim's own recorded session after the ended incarnation",
							resume.Spec, resume.Previous)
					}
					h.relaunched()
				})
			}
		}
	}
}

func TestAnEndTheDaemonItselfMadeIsChargedTheDeathItAlwaysWas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		displaced bool
		want      Budgets
	}{
		{name: "an issue close", want: Budgets{LaunchFailures: 1, Deaths: 1}},
		{name: "a relaunch's replacement of the pod", displaced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := owingTask(t, queuedClaim(), owedTask)

			h.must(RuntimeObservation{Observation: runtime.Observation{
				Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				EndReading: runtime.PodEndOurs, Displaced: tc.displaced,
			}})

			h.wantState(StateLaunching)
			h.wantBudgets(tc.want)
		})
	}
}

var outsideEndClaims = []struct {
	name   string
	claim  func() Claim
	task   string
	record bool
}{
	{name: "an issue's role", claim: queuedClaim, task: owedTask, record: true},
	{name: "the project controller", claim: controllerClaim, task: "Legion controller start"},
}

func owingTask(t *testing.T, c Claim, task string) *harness {
	t.Helper()
	h := newHarnessOf(t, c)
	h.reach(StateReady)
	h.wantOwed(task)
	return h
}

func (h *harness) wantOwed(task string) {
	h.t.Helper()
}

func (h *harness) wantNothingCharged(when string) {
	h.t.Helper()
	if got, stored := h.budgets(), h.store.load(h.token).Budgets; got != (Budgets{}) || stored != (Budgets{}) {
		h.t.Fatalf("%s: the claim carries budgets %+v (%+v stored), want nothing charged", when, got, stored)
	}
}

func TestAnEvictionWithNoDisruptionTargetIsChargedADeathAndExhaustsTheClaimAtTheThird(t *testing.T) {
	t.Parallel()
	limit := testLimits().LaunchFailures
	for _, kind := range outsideEndClaims {
		t.Run(kind.name+"/no disruption target", func(t *testing.T) {
			h := owingTask(t, kind.claim(), kind.task)
			for death := 1; death < limit; death++ {
				h.observePodEnd(runtime.Gone, "")

				h.wantState(StateLaunching)
				h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: death})
				h.relaunched()
				h.wantOwed(kind.task)
			}

			h.observePodEnd(runtime.Gone, "")

			h.wantState(StateExhausted)
			if got := h.claim(); got.Budgets.Deaths != limit || got.FailureCause != CauseDied {
				t.Fatalf("the exhausted claim carries %d deaths and cause %q, want the limit %d and %q",
					got.Budgets.Deaths, got.FailureCause, limit, CauseDied)
			}
		})
		t.Run(kind.name+"/a disruption target", func(t *testing.T) {
			h := owingTask(t, kind.claim(), kind.task)

			h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs)

			h.wantState(StateLaunching)
			h.wantNothingCharged("the end")
			h.relaunched()
			h.wantOwed(kind.task)
		})
	}
}

func TestEndsFromOutsideFarPastTheLimitNeverFailAReadyAgentHoldingItsTask(t *testing.T) {
	t.Parallel()
	ends := farPastTheLimit()
	for _, kind := range outsideEndClaims {
		t.Run(kind.name, func(t *testing.T) {
			h := owingTask(t, kind.claim(), kind.task)
			for end := 1; end <= ends; end++ {
				if end == ends/2 {
					h.restart()
					h.wantState(StateReady)
				}
				h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs)

				h.wantState(StateLaunching)
				h.wantNothingCharged("end " + strconv.Itoa(end))
				h.relaunched()
				h.wantOwed(kind.task)
			}
			h.wantNoFailure()
		})
	}
}

func TestEndsFromOutsideFarPastTheLimitNeverFailAnIdleClaim(t *testing.T) {
	t.Parallel()
	ends := farPastTheLimit()
	for _, kind := range outsideEndClaims {
		t.Run(kind.name, func(t *testing.T) {
			h := newHarnessOf(t, kind.claim())
			h.reach(StateReady)

			for end := 1; end <= ends; end++ {
				h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs)

				h.wantState(StateLaunching)
				h.wantNothingCharged("end " + strconv.Itoa(end))
				h.relaunched()
			}
			h.wantNoFailure()
		})
	}
}

func (h *harness) relaunchRecordRuns(record bool) {
	h.t.Helper()
	h.wantState(StateReady)
	if !record {
		if ended := h.claim().EndedWork; !ended.Tells() {
		}
		return
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.advance(time.Minute)
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
}

func (h *harness) messageTurnEndedWithItsPod(reading runtime.PodEndReading) {
	h.t.Helper()
	h.advance(time.Minute)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.advance(time.Minute)
	h.observePodEnd(runtime.Gone, reading)
}

func (h *harness) startEndedFromOutside(shim bool) {
	h.t.Helper()
	h.wantState(StateLaunching)
	if shim {
		h.connect()
		h.wantState(StateShimConnected)
	}
	h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs)
}

func TestAMessageStartedTurnEndedFromOutsideFarPastTheLimitNeverFailsTheClaim(t *testing.T) {
	t.Parallel()
	ends := farPastTheLimit()
	for _, kind := range outsideEndClaims {
		t.Run(kind.name, func(t *testing.T) {
			h := newHarnessOf(t, kind.claim())
			h.reach(StateReady)

			for end := 1; end <= ends; end++ {
				if end > 1 {
					h.relaunchRecordRuns(kind.record)
				}
				h.messageTurnEndedWithItsPod(runtime.PodEndNotOurs)

				h.wantState(StateLaunching)
				h.wantNothingCharged("the end in message turn " + strconv.Itoa(end))

				h.startEndedFromOutside(true)

				h.wantState(StateLaunching)
				h.wantNothingCharged("the end of relaunch " + strconv.Itoa(end) + "'s start")

				h.relaunched()
				h.wantState(StateReady)
			}
			h.wantNoFailure()
		})
	}
}

func (h *harness) startEndsNeverCharged() {
	h.t.Helper()
	ends := farPastTheLimit()
	for end := 1; end <= ends; end++ {
		h.startEndedFromOutside(end%2 == 0)

		h.wantState(StateLaunching)
		h.wantNothingCharged("end " + strconv.Itoa(end) + " of the start")
	}
	h.wantNoFailure()
	h.relaunched()
	h.wantState(StateReady)
}

func TestAStartEndedFromOutsideFarPastTheLimitNeverFailsAClaimHoldingItsTask(t *testing.T) {
	t.Parallel()
	for _, kind := range outsideEndClaims {
		t.Run(kind.name, func(t *testing.T) {
			h := newHarnessOf(t, kind.claim())
			h.launch()

			h.startEndsNeverCharged()
			h.wantOwed(kind.task)
		})
	}
}

func TestAStartWithNoTaskEndedFromOutsideFarPastTheLimitNeverFailsTheClaim(t *testing.T) {
	t.Parallel()
	for _, kind := range outsideEndClaims {
		t.Run(kind.name, func(t *testing.T) {
			h := newHarnessOf(t, kind.claim())
			h.launch()

			h.startEndsNeverCharged()
		})
	}
}

const continuedLine = "supervise: the claim's pod ended from outside it; continued in its own session and charged nothing"

func TestEachClaimLogsWhatItGotForAnEndFromOutsideItsPod(t *testing.T) {
	t.Parallel()
	ends := farPastTheLimit()
	const detail = "the cluster marked the pod a disruption target (TerminationByKubelet)"
	podEndedFromOutside := func(h *harness) {
		h.t.Helper()
		h.must(RuntimeObservation{Observation: runtime.Observation{
			Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs, Detail: detail,
		}})
	}
	wantLines := func(h *harness, lines int, starting bool) {
		h.t.Helper()
		written := h.records.of(continuedLine)
		if len(written) != lines {
			h.t.Fatalf("%q was written %d times, want %d: one for each end", continuedLine, len(written), lines)
		}
		r := written[lines-1]
		if r.level != slog.LevelInfo {
			h.t.Fatalf("%q is %s, want %s", continuedLine, r.level, slog.LevelInfo)
		}
		for _, want := range []struct{ key, value string }{
			{"starting", strconv.FormatBool(starting)}, {"detail", detail},
		} {
			if got, ok := r.attr(want.key); !ok || got.String() != want.value {
				h.t.Errorf("%q carries %s=%v (present %v), want %q", continuedLine, want.key, got, ok, want.value)
			}
		}
	}

	for _, tc := range []struct {
		name     string
		reach    func(h *harness)
		starting bool
	}{
		{name: "an agent ready with work outstanding", reach: func(h *harness) {
			h.reach(StateReady)
		}},
		{name: "an idle agent", reach: func(h *harness) { h.reach(StateIdle) }},
		{name: "an agent still starting", reach: func(h *harness) { h.launch() }, starting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, queuedClaim())
			tc.reach(h)
			for end := 1; end <= ends; end++ {
				podEndedFromOutside(h)

				h.wantState(StateLaunching)
				h.wantNothingCharged("end " + strconv.Itoa(end))
				wantLines(h, end, tc.starting)
				if !tc.starting {
					h.relaunched()
				}
			}
		})
	}
}

func TestAnEvictionReportedAgainOverTheKeptProcessIsChargedNoDeath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		again runtime.PodEndReading
	}{
		{name: "read again as an end from outside the pod", again: runtime.PodEndNotOurs},
		{name: "read neither way once the reading expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := owingTask(t, queuedClaim(), owedTask)
			dead := h.locator()
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.m.deps.Store = store

			first := RuntimeObservation{Observation: runtime.Observation{
				Locator: dead, Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs,
			}}
			if err := h.handle(first); err == nil {
				t.Fatal("the relaunch the end raised was taken, want the lifecycle recheck's refusal of it")
			}
			h.wantNothingCharged("the first report")

			h.restart()
			h.must(RuntimeObservation{Observation: runtime.Observation{
				Locator: dead, Kind: runtime.Gone, At: h.clock.Now(), EndReading: tc.again,
			}})

			h.wantState(StateLaunching)
			h.wantNothingCharged("the second report")
			h.relaunched()
			h.wantNothingCharged("the relaunch's ready")
			h.wantOwed(owedTask)
		})
	}
}

func TestAnEndFromOutsideThePodEndsTheTurnItInterruptedSoLaterDeathsAreNotCharged(t *testing.T) {
	t.Parallel()
	limit := testLimits().LaunchFailures
	h := newHarness(t)
	h.reach(StateIdle)
	h.advance(time.Minute)
	h.must(StreamTurnStart{Claim: testToken})
	h.advance(time.Minute)

	h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs)
	h.wantNothingCharged("the end in the message's turn")
	h.relaunched()

	for death := 1; death <= limit+1; death++ {
		h.observePodEnd(runtime.Gone, "")
		if got := h.budgets(); got.Deaths != 0 {
			t.Fatalf("death %d of the parked agent left budgets %+v, want no death charged: "+
				"the turn the end from outside the pod interrupted is over", death, got)
		}
		h.wantState(StateLaunching)
		h.relaunched()
	}
	h.wantState(StateReady)
	h.wantNoFailure()
}

func TestAnEndFromOutsideThePodIsToldAsSuchAndOnlyTheDaemonsReplacementAsAReplacement(t *testing.T) {
	t.Parallel()
	const detail = "the cluster marked the pod a disruption target (TerminationByKubelet)"
	for _, tc := range []struct {
		name      string
		idle      bool
		held      bool
		reading   runtime.PodEndReading
		displaced bool
		cause     string
	}{
		{name: "an end from outside the pod in a turn", reading: runtime.PodEndNotOurs, cause: endFromOutside},
		{name: "an end from outside the pod with no work outstanding", idle: true, reading: runtime.PodEndNotOurs, cause: endFromOutside},
		{name: "the daemon's replacement of the pod in a turn", displaced: true, cause: endDisplaced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			want := EndedWork{Cause: tc.cause, FromOutside: tc.reading == runtime.PodEndNotOurs, Displaced: tc.displaced,
				Background: true, Kinds: []string{"subagent"}, Reported: true}
			if tc.idle {
				h.reach(StateIdle)
			} else {
				h.reach(StateWorking)
				want.Turn, want.TaskTurn = true, true
			}
			h.reportActivity("subagent")
			if tc.held {
				held := RequestEnd{Claim: h.token, Reason: "the tree lingers"}
				if err := h.handle(held); !errors.Is(err, ErrInTurn) {
					t.Fatalf("the suspension answered %v, want it held for the turn's end", err)
				}
			}
			want.Generation, want.At = h.generation(), h.clock.Now()

			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				EndReading: tc.reading, Displaced: tc.displaced, Detail: detail}})

			h.wantEnded(want)
			h.wantEndedLine(tc.cause)
			if tc.held {
				h.wantState(StateQueued)
				h.must(RequestSpawn{Claim: h.token, Exempt: true})
				h.reach(StateReady)
			} else {
				h.relaunched()
			}
		})
	}
}

func TestAGoneProcessWithARefusedRelaunchDisarmsTheTurnStartTimerForADeathAndAnEndFromOutside(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		reading    runtime.PodEndReading
		displaced  bool
		wantDirect Budgets
		wantParked Budgets
	}{
		{name: "an end from outside the pod", reading: runtime.PodEndNotOurs},
		{name: "a death", wantDirect: Budgets{Deaths: 1}, wantParked: Budgets{LaunchFailures: 1, Deaths: 1}},
		{name: "a displacement", displaced: true},
	} {
		t.Run(tc.name+"/refused at the report", func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			ended := h.locator()
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.m.deps.Store = store
			obs := runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(),
				EndReading: tc.reading, Displaced: tc.displaced}
			if err := h.handle(RuntimeObservation{Observation: obs}); err == nil {
				t.Fatal("the relaunch was taken, want the lifecycle recheck's refusal of it")
			}
			h.advance(2 * testRPC)
			h.wantBudgets(tc.wantDirect)
			if stored := h.store.load(h.token).Budgets; stored != tc.wantDirect {
				t.Fatalf("stored budgets = %+v, want %+v: no prompt failure for a gone process", stored, tc.wantDirect)
			}
			store.failing = false
			h.must(RuntimeObservation{Observation: obs})
			h.relaunched()
		})
		t.Run(tc.name+"/refused at the parked relaunch's turn", func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateReady)
			queueAhead(h, 1)
			ended := h.locator()
			store := &unansweredCheckLaunchStore{memStore: h.store}
			h.m.deps.Store = store
			obs := runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(),
				EndReading: tc.reading, Displaced: tc.displaced}
			h.must(RuntimeObservation{Observation: obs})
			h.wantWaitingWake(WakeLaunch)

			store.failing = true
			h.advanceToTurn(h.m)
			h.advance(2 * testRPC)
			h.wantBudgets(tc.wantParked)
		})
		obs := func(h *harness) RuntimeObservation {
			return RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone,
				At: h.clock.Now(), EndReading: tc.reading, Displaced: tc.displaced}}
		}
		wantNoTurnBound := func(t *testing.T, h *harness, after string) {
			t.Helper()
			h.advance(2 * testRPC)
			h.wantBudgets(tc.wantDirect)
			if stored := h.store.load(h.token).Budgets; stored != tc.wantDirect {
				t.Fatalf("stored budgets = %+v, want %+v: no prompt failure for a gone process", stored, tc.wantDirect)
			}
		}
		t.Run(tc.name+"/refused at the report, then the send's late acknowledgement", func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			if err := h.m.Handle(h.ctx, obs(h)); err == nil {
				t.Fatal("the relaunch was taken, want the lifecycle recheck's refusal of it")
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			wantNoTurnBound(t, h, "the acknowledgement after the gone verdict")
		})
		t.Run(tc.name+"/refused at the report under a compaction, then the held send runs out", func(t *testing.T) {
			h := newHarness(t)
			h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			if err := h.m.Handle(h.ctx, obs(h)); err == nil {
				t.Fatal("the relaunch was taken, want the lifecycle recheck's refusal of it")
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			wantNoTurnBound(t, h, "the held send's wait running out after the gone verdict")
		})
		t.Run(tc.name+"/refused at the report, then a compaction", func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			if err := h.handle(obs(h)); err == nil {
				t.Fatal("the relaunch was taken, want the lifecycle recheck's refusal of it")
			}
			if err := h.m.Compact(h.ctx, testCompactInstructions); err != nil {
				t.Fatalf("compact: %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			wantNoTurnBound(t, h, "the compaction's end after the gone verdict")
		})
		t.Run(tc.name+"/refused at the report, then a compaction, then the relaunch", func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.m.deps.Store = store
			if err := h.handle(obs(h)); err == nil {
				t.Fatal("the relaunch was taken, want the lifecycle recheck's refusal of it")
			}
			if err := h.m.Compact(h.ctx, testCompactInstructions); err != nil {
				t.Fatalf("compact: %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			store.failing = false
			h.must(obs(h))
			h.relaunched()
		})
	}
}
