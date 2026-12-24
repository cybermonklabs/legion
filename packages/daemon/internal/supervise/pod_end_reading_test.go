package supervise

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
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
					if resent := h.wantPrompts(2)[1]; !strings.HasSuffix(resent.Message, kind.task) {
						t.Fatalf("re-sent %+v, want the task %q the claim owed", resent, kind.task)
					}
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
		{name: "an issue close or idle release teardown", want: Budgets{LaunchFailures: 1, Deaths: 1}},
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
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.wantPrompts(1)
	h.wantOwed(task)
	return h
}

func (h *harness) wantOwed(task string) {
	h.t.Helper()
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		h.t.Fatalf("pending %+v, want the task %q outstanding and unconfirmed when the pod ends", p, task)
	}
}

func (h *harness) wantNothingCharged(when string) {
	h.t.Helper()
	if got, stored := h.budgets(), h.store.load(h.token).Budgets; got != (Budgets{}) || stored != (Budgets{}) {
		h.t.Fatalf("%s: the claim carries budgets %+v (%+v stored), want nothing charged", when, got, stored)
	}
}

func TestAnEvictionWithNoDisruptionTargetIsChargedADeathAndFailsTheClaimAtTheThird(t *testing.T) {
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

			h.wantState(StateFailed)
			if got := h.claim(); got.Budgets.Deaths != limit || got.FailureCause != CauseDied {
				t.Fatalf("the failed claim carries %d deaths and cause %q, want the limit %d and %q",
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
			if p := h.claim().Pending; p != nil {
				t.Fatalf("the claim holds %+v, want no task: this case is about a claim with no work outstanding", p)
			}

			for end := 1; end <= ends; end++ {
				h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs)

				h.wantState(StateLaunching)
				h.wantNothingCharged("end " + strconv.Itoa(end))
				h.relaunched()
			}
			h.wantNoFailure()
			h.wantPrompts(0)
		})
	}
}

func (h *harness) relaunchRecordRuns(record bool) {
	h.t.Helper()
	h.wantState(StateReady)
	p := h.claim().Pending
	if !record {
		if ended := h.claim().EndedWork; p != nil || !ended.Tells() {
			h.t.Fatalf("the relaunched controller holds %+v with the record %+v, want nothing held and the record untold: "+
				"the daemon queues the controller no relaunch record", p, ended)
		}
		return
	}
	if p == nil || !p.Relaunch() {
		h.t.Fatalf("the relaunched claim holds %+v, want the relaunch's record alone", p)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	if c := h.claim().Pending; c == nil || c.ID != p.ID || c.ConfirmedAt.IsZero() {
		h.t.Fatalf("the card left %+v pending, want the record %s taken: the turn is the record's", c, p.ID)
	}
	h.advance(time.Minute)
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if c := h.claim().Pending; c != nil {
		h.t.Fatalf("the record's turn ended with %+v pending, want the record retired", c)
	}
}

func (h *harness) messageTurnEndedWithItsPod(reading runtime.PodEndReading) {
	h.t.Helper()
	if p := h.claim().Pending; p != nil {
		h.t.Fatalf("the claim holds %+v, want nothing: the turn is a message's", p)
	}
	h.advance(time.Minute)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	if p := h.claim().Pending; p != nil {
		h.t.Fatalf("the message's turn left %+v pending, want nothing confirmed", p)
	}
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
			h.must(RequestDeliver{Claim: h.token, Task: kind.task})
			if p := h.claim().Pending; p == nil || p.Task != kind.task {
				t.Fatalf("pending %+v, want the task %q held while the agent starts", p, kind.task)
			}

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
			if p := h.claim().Pending; p != nil {
				t.Fatalf("the claim holds %+v, want no task: this case is about a start with no work behind it", p)
			}

			h.startEndsNeverCharged()
			h.wantPrompts(0)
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
			h.must(RequestDeliver{Claim: h.token, Task: owedTask})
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
	if p := h.claim().Pending; p == nil || !p.Relaunch() {
		t.Fatalf("the relaunched claim holds %+v, want the relaunch's record alone", p)
	}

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
		{name: "an end from outside the pod in a turn a suspension is held for", held: true, reading: runtime.PodEndNotOurs, cause: endFromOutside},
		{name: "an end from outside the pod with no work outstanding", idle: true, reading: runtime.PodEndNotOurs, cause: endFromOutside},
		{name: "the daemon's replacement of the pod in a turn", displaced: true, cause: endDisplaced},
		{name: "the daemon's replacement of the pod in a turn a suspension is held for", held: true, displaced: true, cause: endDisplaced},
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
				held := RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator is draining the daemon"}
				if err := h.handle(held); !errors.Is(err, ErrSuspendHeld) {
					t.Fatalf("the suspension answered %v, want it held for the turn's end", err)
				}
			}
			want.Generation, want.At = h.generation(), h.clock.Now()

			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				EndReading: tc.reading, Displaced: tc.displaced, Detail: detail}})

			h.wantEnded(want)
			h.wantEndedLine(tc.cause)
			sent := len(h.prompts())
			if tc.held {
				h.wantState(StateSuspended)
				h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
				h.reach(StateReady)
			} else {
				h.relaunched()
			}
			if told, says := h.wantPrompts(sent + 1)[sent], "ended because "+tc.cause+"."; !strings.Contains(told.Message, says) {
				t.Errorf("the next process was sent %q, want it to say %q", told.Message, says)
			}
		})
	}
}
