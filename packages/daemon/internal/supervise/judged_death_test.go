package supervise

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func (h *harness) observeUndecided(observation runtime.Observation) {
	h.t.Helper()
	h.m.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return false, errStoreRefused }
	defer func() { h.m.deps.TaskClaim = nil }()
	if err := h.handle(RuntimeObservation{Observation: observation}); !errors.Is(err, errStoreRefused) {
		h.t.Fatalf("the death was answered %v, want the store's refusal of the read between its record and its charge", err)
	}
}

func judgedAndNotDecided(t *testing.T) (*harness, runtime.Locator) {
	t.Helper()
	h := pacedHarness(t, wakeRate)
	h.reach(StateWorking)
	queueAhead(h, 1)
	ended := h.locator()
	h.observeUndecided(runtime.Observation{Locator: ended, Kind: runtime.NotRecordedProcess, At: h.clock.Now()})
	if c := h.claim(); !c.judgedDeath() || c.DeathCharged {
		t.Fatalf("the claim reads deathCharged=%v over the record %+v, want a death judged and not decided", c.DeathCharged, c.EndedWork)
	}
	return h, ended
}

func readRunning(t *testing.T, h *harness) {
	t.Helper()
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
	if got := h.m.ReadProcess(h.ctx); got != ProcessRuns {
		t.Fatalf("the read answered %q, want %q", got, ProcessRuns)
	}
}

func restartBehindAWave(t *testing.T, h *harness) {
	t.Helper()
	h.restart()
	firstAhead(h.deps.WakePace.Pacer, 1)
}

func TestAReadThatFindsTheProcessRunningEndsItsDeathSoALaterEndFromOutsideIsJudgedAfresh(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		stand         func(t *testing.T) (*harness, runtime.Locator)
		read, between func(t *testing.T, h *harness)
		death         bool
	}{
		{name: "a death decided, its relaunch refused at its turn; a read finds the process running",
			stand: workingOverTheProcessItsRefusedRelaunchKept, read: readRunning},
		{name: "a death decided, its relaunch refused at its turn; a read finds the process running; a restart",
			stand: workingOverTheProcessItsRefusedRelaunchKept, read: readRunning,
			between: restartBehindAWave},
		{name: "a death decided, its relaunch refused at its turn; the sweep finds the process running; a restart",
			stand: workingOverTheProcessItsRefusedRelaunchKept, read: func(t *testing.T, h *harness) { h.observe(runtime.Alive) },
			between: restartBehindAWave},
		{name: "a death judged and not decided; a read finds the process running",
			stand: judgedAndNotDecided, read: readRunning},
		{name: "a death judged and not decided; a read finds the process running; a report read neither way, judged and not decided",
			stand: judgedAndNotDecided, read: readRunning, death: true,
			between: func(t *testing.T, h *harness) {
				h.observeUndecided(runtime.Observation{Locator: h.locator(), Kind: runtime.NotRecordedProcess, At: h.clock.Now()})
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, ended := row.stand(t)
			charged := h.budgets()
			row.read(t, h)
			if c, stored := h.claim(), h.store.load(h.token); c.DeathCharged || c.judgedDeath() || stored.DeathCharged || stored.judgedDeath() {
				t.Fatalf("after the running verdict the claim reads deathCharged=%v over %+v, and the store deathCharged=%v over %+v; want the death over in both",
					c.DeathCharged, c.EndedWork, stored.DeathCharged, stored.EndedWork)
			}
			if row.between != nil {
				row.between(t, h)
			}

			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs}})

			c := h.claim()
			waiting, queue, told := h.wantWaitingWake(WakeLaunch), wakepace.Second, endFromOutside+"."
			if row.death {
				queue, told = wakepace.First, "the process died"
				if want := (Budgets{LaunchFailures: 1, Deaths: 1}); c.Budgets != want {
					t.Fatalf("budgets %+v, want %+v: the one death died judged after the read", c.Budgets, want)
				}
				if !c.judgedDeath() || c.recordedFromOutside() || !strings.HasPrefix(c.EndedWork.Cause, told) {
					t.Fatalf("the claim reads deathCharged=%v over the record %+v, want the death died judged after the read", c.DeathCharged, c.EndedWork)
				}
			} else {
				if c.Budgets != charged {
					t.Fatalf("budgets %+v, want %+v: an end from outside the pod charges nothing", c.Budgets, charged)
				}
				if e := c.EndedWork; !c.decidedFromOutside() || e.Died || e.Cause != endFromOutside || e.Death != "" {
					t.Fatalf("the claim reads deathCharged=%v over the record %+v, want the end decided from outside the pod under %q", c.DeathCharged, e, endFromOutside)
				}
			}
			if place := h.m.view.Load().place; place == nil || place.Queue() != queue {
				t.Fatalf("the relaunch %+v waits at %+v, want a place in queue %v", waiting, place, queue)
			}

			h.advanceToTurn(h.m)
			h.relaunched()
			words := RelaunchSentence(h.claim().EndedWork)
			if !h.claim().EndedWork.Tells() || !strings.Contains(words, "ended because "+told) || !row.death && strings.Contains(words, "the process died") {
				t.Fatalf("the relaunched claim's record says %q, want it to tell %q", words, told)
			}
		})
	}
}

func TestALaterReadOfADeathDecidedFirstWritesNoRecordOfAnEndFromOutsideThePod(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		atOnce bool
	}{
		{name: "the relaunch parked behind the restart's wave"},
		{name: "the relaunch at once, the activity read refused through its ready", atOnce: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateIdle)
			h.reportActivity()
			queueAhead(h, 1)
			ended, read := h.locator(), h.generation()
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.NotRecordedProcess, At: h.clock.Now()}})
			if c := h.claim(); !c.chargedDeath() || c.EndedWork.Generation == read {
				t.Fatalf("died left deathCharged=%v and the record %+v, want the death decided and nothing recorded of a launch that ended no work",
					c.DeathCharged, c.EndedWork)
			}

			h.restart()
			if !row.atOnce {
				firstAhead(h.deps.WakePace.Pacer, 1)
			}
			h.store.fail("ClaimActivity", errStoreRefused)
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs}})
			if row.atOnce {
				h.wantState(StateLaunching)
			} else {
				h.wantWaitingWake(WakeLaunch)
			}
			if wrong := deathRetyped(h, read); wrong != "" {
				t.Fatal(wrong)
			}
			for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
				if got := c.EndedWork; got.Generation == read || got.Tells() {
					t.Fatalf("%s holds the record %+v, want no record of the ended launch and nothing to tell", whose, got)
				}
			}
			h.wantBudgets(Budgets{LaunchFailures: 1})

			if !row.atOnce {
				h.store.fail("ClaimActivity", nil)
				h.advanceToTurn(h.m)
			}
			h.relaunched()
			h.wantBudgets(Budgets{})
			if got := h.claim().EndedWork; got.Tells() {
				t.Fatalf("the relaunched claim holds the record %+v, want nothing to tell", got)
			}
		})
	}
}

func TestAJudgementAfterARunningReadTypesTheRecordUnderItsOwnCause(t *testing.T) {
	t.Parallel()
	oom := runtime.Observation{Kind: runtime.Gone, Detail: "the pod's roles container was OOMKilled",
		Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}}
	t.Run("a displacement, its relaunch refused, a restart, then a report read neither way", func(t *testing.T) {
		h, ended := workingOverTheProcessItsRefusedRelaunchKept(t)
		readRunning(t, h)
		charged := h.budgets()
		store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
		h.m.deps.Store = store
		if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), Displaced: true}}); err == nil {
			t.Fatal("the relaunch was taken, want the lifecycle recheck's refusal of it")
		}
		store.failing = false
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Uncertain, At: h.clock.Now()}})
		if got := h.store.load(h.token).EndedWork; !got.Displaced || got.Died || got.Cause != endDisplaced || got.Death != "" {
			t.Fatalf("the store holds the record %+v, want displaced's under %q", got, endDisplaced)
		}

		restartBehindAWave(t, h)
		dying := len(h.logs.lines(diedLine, "claim="+string(h.token)))
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.NotRecordedProcess, At: h.clock.Now()}})
		h.wantBudgets(charged)
		if lines := len(h.logs.lines(diedLine, "claim="+string(h.token))); lines != dying {
			t.Fatalf("the report read neither way reached died, %d lines after %d, want it taken as the displacement", lines, dying)
		}
		h.wantWaitingWake(WakeLaunch)
		if place := h.m.view.Load().place; place == nil || place.Queue() != wakepace.Second {
			t.Fatalf("the relaunch waits at %+v, want a place in the second queue", place)
		}
		h.advanceToTurn(h.m)
		h.relaunched()
		if words := RelaunchSentence(h.claim().EndedWork); !h.claim().EndedWork.Tells() || !strings.Contains(words, "ended because "+endDisplaced+".") || strings.Contains(words, "the process died") {
			t.Fatalf("the relaunched claim's record says %q, want it to tell the replacement", words)
		}
	})
	t.Run("a later death of the process with a plain cause", func(t *testing.T) {
		h, ended := judgedAndNotDecided(t)
		readRunning(t, h)
		death := oom
		death.Locator, death.At = ended, h.clock.Now()
		h.must(RuntimeObservation{Observation: death})
		if got := h.claim().EndedWork; !got.Died || got.Cause != endDied(death) || got.Death != runtime.DeathMemoryLimit {
			t.Fatalf("the claim records %+v, want the later death's record under %q", got, endDied(death))
		}
		h.advanceToTurn(h.m)
		h.relaunched()
		if words := RelaunchSentence(h.claim().EndedWork); !h.claim().EndedWork.Tells() || !strings.Contains(words, "8 GiB memory limit") {
			t.Fatalf("the relaunched claim's record says %q, want the plain words of the death that killed its process", words)
		}
	})
}

func TestAnEndThatCutOffNothingKeepsTheWordsOfAnEarlierDeathStillUntold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		end         runtime.Observation
		displaced   bool
		fromOutside bool
	}{
		{name: "a displacement", end: runtime.Observation{Kind: runtime.Gone, Displaced: true}, displaced: true},
		{name: "an end from outside the pod", end: runtime.Observation{Kind: runtime.Gone, EndReading: runtime.PodEndNotOurs}, fromOutside: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			death := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				Detail: "the pod's roles container was OOMKilled", Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}}
			h.must(RuntimeObservation{Observation: death})
			h.wantState(StateLaunching)
			if got := h.claim().EndedWork; !got.Tells() || got.Cause != endDied(death) {
				t.Fatalf("the death left the record %+v, want one that tells under %q", got, endDied(death))
			}

			end, launched := tc.end, h.generation()
			end.Locator, end.At = h.locator(), h.clock.Now()
			h.must(RuntimeObservation{Observation: end})
			got := h.claim().EndedWork
			if got.Generation != launched || got.Displaced != tc.displaced || got.FromOutside != tc.fromOutside ||
				got.Cause != endDied(death) || got.Death != runtime.DeathMemoryLimit || !got.Tells() {
				t.Fatalf("the end that cut off nothing left the record %+v, want its own type over the death's untold record and words", got)
			}
			h.relaunched()
			words := RelaunchSentence(h.claim().EndedWork)
			if !h.claim().EndedWork.Tells() || !strings.Contains(words, "8 GiB memory limit") || strings.Contains(words, endDisplaced) || strings.Contains(words, endFromOutside) {
				t.Fatalf("the relaunched claim's record says %q, want the plain words of the death that killed its process", words)
			}
		})
	}
}

func TestAnEndAfterARunningReadRecordsTheTurnItCutsOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		end   runtime.Observation
		cause string
	}{
		{name: "a death", end: runtime.Observation{Kind: runtime.NotRecordedProcess}, cause: "the process died"},
		{name: "a displacement", end: runtime.Observation{Kind: runtime.Gone, Displaced: true}, cause: endDisplaced},
		{name: "an end from outside the pod", end: runtime.Observation{Kind: runtime.Gone, EndReading: runtime.PodEndNotOurs}, cause: endFromOutside},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, ended := workingOverTheProcessItsRefusedRelaunchKept(t)
			readRunning(t, h)
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(StreamTurnStart{Claim: h.token})
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(StreamTurnStart{Claim: h.token})
			end := tc.end
			end.Locator, end.At = ended, h.clock.Now()
			h.must(RuntimeObservation{Observation: end})
			if got := h.claim().EndedWork; !got.Tells() || !got.Turn || !strings.HasPrefix(got.Cause, tc.cause) {
				t.Fatalf("the end left the record %+v, want its own record of the turn it cut off, untold, under %q", got, tc.cause)
			}
			if h.m.View().WakeWaiting != nil {
				h.advanceToTurn(h.m)
			}
			h.relaunched()
			wantSays(t, RelaunchSentence(h.claim().EndedWork), "ended because "+tc.cause, "The turn you were in was interrupted.")
		})
	}
}

func TestAnEndAtTheEndOfATurnAfterARunningReadRecordsNoTurnCutOff(t *testing.T) {
	t.Parallel()
	h, _ := workingOverTheProcessItsRefusedRelaunchKept(t)
	readRunning(t, h)
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(StreamTurnStart{Claim: h.token})
	if !h.claim().EndedWork.Told {
		t.Fatalf("the next turn is under the record %+v, want the cleared death's record told", h.claim().EndedWork)
	}
	h.reportActivity()
	if err := h.handle(RequestEnd{Claim: h.token}); !errors.Is(err, ErrInTurn) {
		t.Fatalf("the end answered %v, want ErrInTurn", err)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(RequestEnd{Claim: h.token})
	h.wantState(StateQueued)
	if got := h.claim().EndedWork; got.Tells() {
		t.Fatalf("the suspension at the turn's end left the record %+v telling, want nothing told of a turn no end cut off", got)
	}
	h.must(RequestSpawn{Claim: h.token, Exempt: true})
	if h.m.View().WakeWaiting != nil {
		h.advanceToTurn(h.m)
	}
	h.relaunched()
	if got := h.claim().EndedWork; got.Tells() {
		t.Fatalf("the relaunched claim holds the record %+v, want nothing to tell", got)
	}
}

func idleAfterARunningRead(t *testing.T) (*harness, runtime.Locator) {
	t.Helper()
	h, ended := workingOverTheProcessItsRefusedRelaunchKept(t)
	readRunning(t, h)
	h.must(StreamTurnEnd{Claim: h.token})
	h.reportActivity()
	c := h.claim()
	if c.State != StateIdle || !c.EndedWork.Outlived || c.EndedWork.Tells() {
		t.Fatalf("the claim is %s over the record %+v, want it idle and the cleared death's record told",
			c.State, c.EndedWork)
	}
	return h, ended
}

func TestAnEndThatCutsOffNothingAfterARunningReadTypesTheRecordUnderItsOwnCause(t *testing.T) {
	t.Parallel()
	relaunch := func(t *testing.T, h *harness) {
		t.Helper()
		if h.m.View().WakeWaiting != nil {
			h.advanceToTurn(h.m)
		}
		h.relaunched()
		if got := h.claim().EndedWork; got.Tells() {
			t.Fatalf("the relaunched claim holds the record %+v, want nothing to tell of an end that cut off nothing", got)
		}
	}
	t.Run("a displacement, its relaunch refused, a restart, then a report read neither way", func(t *testing.T) {
		h, ended := idleAfterARunningRead(t)
		store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
		h.m.deps.Store = store
		if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), Displaced: true}}); err == nil {
			t.Fatal("the relaunch was taken, want the lifecycle recheck's refusal of it")
		}
		store.failing = false
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Uncertain, At: h.clock.Now()}})
		if got := h.store.load(h.token).EndedWork; !got.Displaced || got.Died || got.Cause != endDisplaced || got.Death != "" || got.Tells() || got.ToldBy != "" {
			t.Fatalf("the store holds the record %+v, want displaced's under %q, already told", got, endDisplaced)
		}
		restartBehindAWave(t, h)
		charged, dying := h.budgets(), len(h.logs.lines(diedLine, "claim="+string(h.token)))
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.NotRecordedProcess, At: h.clock.Now()}})
		if lines := len(h.logs.lines(diedLine, "claim="+string(h.token))); lines != dying || h.budgets() != charged {
			t.Fatalf("the report read neither way reached died, %d lines after %d, budgets %+v after %+v, want the displacement again, charged nothing",
				lines, dying, h.budgets(), charged)
		}
		relaunch(t, h)
	})
	t.Run("a death", func(t *testing.T) {
		h, ended := idleAfterARunningRead(t)
		death := runtime.Observation{Locator: ended, Kind: runtime.NotRecordedProcess, At: h.clock.Now()}
		h.must(RuntimeObservation{Observation: death})
		if got := h.claim().EndedWork; !got.Died || got.Cause != endDied(death) || got.FromOutside || got.Displaced {
			t.Fatalf("the claim records %+v, want died's record under %q", got, endDied(death))
		}
		relaunch(t, h)
	})
	t.Run("an end from outside the pod", func(t *testing.T) {
		h, ended := idleAfterARunningRead(t)
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs}})
		if got := h.claim().EndedWork; !got.FromOutside || got.Died || got.Cause != endFromOutside || got.Death != "" {
			t.Fatalf("the claim records %+v, want a record of an end from outside the pod under %q", got, endFromOutside)
		}
		relaunch(t, h)
	})
}

func TestARunningReadLeavesNoTurnOfTheDeathItEnded(t *testing.T) {
	t.Parallel()
	const lost = "No result of that work will come to you. Your transcript does not say so. "
	const outside = "its pod was ended from outside it"
	t.Run("a later end that cuts off the turn in flight", func(t *testing.T) {
		h, ended := workingOverTheProcessItsRefusedRelaunchKept(t)
		readRunning(t, h)
		h.must(StreamTurnEnd{Claim: h.token})
		h.must(StreamTurnStart{Claim: h.token})
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs}})
		cutOff := "Your tool calls in flight were never answered. The daemon has no report of the background work of that turn. " +
			"So the subagents and background jobs of that turn are gone. " +
			"Every other subagent and background job that you started in that process is gone too. " + lost
		if got, want := RelaunchSentence(h.claim().EndedWork), "Your previous process ended because "+outside+". The turn you were in was interrupted. "+
			cutOff+"Before you start any of that work again, check what it already did."; got != want {
			t.Fatalf("the record's sentence is\n%q\nwant\n%q", got, want)
		}
	})
}

func TestAnEndThatCutsOffNothingAfterARunningReadTellsWhatItWouldWithNoFalseDeath(t *testing.T) {
	t.Parallel()
	told := func(t *testing.T, falseDeath bool, end runtime.Observation) string {
		t.Helper()
		h := pacedHarness(t, wakeRate)
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: h.token})
		h.reportActivity("subagent")
		if falseDeath {
			store := &unansweredCheckLaunchStore{memStore: h.store}
			h.m.deps.Store = store
			h.observe(runtime.Gone)
			waiting := h.wantWaitingWake(WakeLaunch)
			store.failing = true
			h.advance(waiting.At.Sub(h.clock.Now()))
			store.failing = false
			if e := h.claim().EndedWork; !e.Died || !e.Turn || e.TaskTurn || !e.Background || len(e.Kinds) == 0 || !e.Reported {
				t.Fatalf("premise: the false death recorded %+v, want died's record of the turn, its subagent and its report", e)
			}
			readRunning(t, h)
			for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
				if e := c.EndedWork; e.Tells() || e.Turn || e.TaskTurn || e.Background || len(e.Kinds) > 0 || e.Reported {
					t.Fatalf("%s holds the record %+v after the read, want it told and holding no fact of the death the read ended", whose, e)
				}
			}
		}
		h.must(StreamTurnEnd{Claim: h.token})
		h.reportActivity()
		end.Locator, end.At = h.locator(), h.clock.Now()
		h.must(RuntimeObservation{Observation: end})
		if h.m.View().WakeWaiting != nil {
			h.advanceToTurn(h.m)
		}
		h.relaunched()
		if e := h.claim().EndedWork; e.Tells() {
			return RelaunchSentence(e)
		}
		return ""
	}
	for _, end := range []struct {
		name        string
		observation runtime.Observation
	}{
		{"a death", runtime.Observation{Kind: runtime.NotRecordedProcess}},
		{"a displacement", runtime.Observation{Kind: runtime.Gone, Displaced: true}},
		{"an end from outside the pod", runtime.Observation{Kind: runtime.Gone, EndReading: runtime.PodEndNotOurs}},
	} {
		t.Run(end.name, func(t *testing.T) {
			if want := told(t, false, end.observation); want != "" {
				t.Fatalf("premise: with no false death the relaunched claim tells %q, want nothing: its turn ended and it reported no background work", want)
			}
			if got := told(t, true, end.observation); got != "" {
				t.Fatalf("after the false death and the read the relaunched claim tells %q, want nothing", got)
			}
		})
	}
}

func TestARunningReadTellsNothingOfTheDeathItEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stand   func(t *testing.T) (*harness, runtime.Locator)
		restart bool
	}{
		{name: "the death was judged and not decided", stand: judgedAndNotDecided},
		{name: "the death was decided", stand: workingOverTheProcessItsRefusedRelaunchKept},
		{name: "the death was decided; a restart", stand: workingOverTheProcessItsRefusedRelaunchKept, restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := tc.stand(t)
			readRunning(t, h)
			if tc.restart {
				h.restart()
			}
			for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
				if e := c.EndedWork; e.Tells() || e.ToldBy != "" || !e.Outlived {
					t.Fatalf("%s holds the record %+v after the read, want the death outlived and nothing to tell", whose, e)
				}
			}
		})
	}
}

func TestACleanTurnAfterAFalseDeathLeavesNothingToTell(t *testing.T) {
	t.Parallel()
	for _, falseDeath := range []bool{false, true} {
		t.Run(fmt.Sprintf("false death=%t", falseDeath), func(t *testing.T) {
			h := newHarness(t)
			h.deps.AgentRun = func(claim.Token, uint64) bool { return true }
			h.m.deps.AgentRun = h.deps.AgentRun
			h.reach(StateWorking)
			h.reportActivity("subagent")
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				Detail: "the pod's roles container was OOMKilled", OutOfMemory: true, Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}}})
			h.relaunched()
			told := h.claim().EndedWork
			if told.Cause == "" || told.Tells() {
				t.Fatalf("the relaunched claim holds the record %+v, want the death's, told by its agent's runner", told)
			}
			h.must(StreamTurnStart{Claim: h.token})
			if falseDeath {
				h.observeUndecided(runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), Detail: "a false death"})
				if e := h.claim().EndedWork; !e.Tells() || e.Earlier == nil {
					t.Fatalf("the false death left the record %+v, want its own over the earlier one", e)
				}
				readRunning(t, h)
				for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
					if !reflect.DeepEqual(c.EndedWork, told) {
						t.Fatalf("%s holds the record %+v after the read, want the earlier death's, told: %+v", whose, c.EndedWork, told)
					}
				}
			}
			h.must(StreamTurnEnd{Claim: h.token})
			h.reportActivity()
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				EndReading: runtime.PodEndNotOurs}})
			if h.m.View().WakeWaiting != nil {
				h.advanceToTurn(h.m)
			}
			h.relaunched()
			if e := h.claim().EndedWork; e.Tells() {
				t.Fatalf("after the clean turn the relaunched claim holds the record %+v, want nothing to tell", e)
			}
		})
	}
}

func TestADeathThatStandsTellsNothingOfTheToldRecordItKeeps(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, olderToldClaim())
	h.reach(StateWorking)
	h.deps.AgentRun = func(claim.Token, uint64) bool { return true }
	h.m.deps.AgentRun = h.deps.AgentRun
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		Detail: "the death that stands"}})
	first := h.claim().EndedWork
	if first.Earlier == nil || first.Earlier.Cause != olderCause || !first.Earlier.Told || !first.Tells() {
		t.Fatalf("premise: the death left the record %+v, want its own, untold, keeping the older told record whole", first)
	}
	if words := RelaunchSentence(first); !strings.Contains(words, "ended because "+first.Cause+". ") || strings.Contains(words, olderCause) {
		t.Fatalf("the death's record says %q, want %q and nothing of the older record", words, first.Cause)
	}
	h.relaunched()
	h.restart()
	for whose, c := range map[string]Claim{"the restored claim": h.claim(), "the store": h.store.load(h.token)} {
		if e := c.EndedWork; e.Tells() || e.Cause != first.Cause || e.Earlier == nil || !e.Earlier.Told {
			t.Fatalf("after the relaunch and a restart %s holds the record %+v, want the death's own, told, keeping the older record told",
				whose, e)
		}
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		Detail: "a later death"}})
	later := h.claim().EndedWork
	if later.Earlier == nil || later.Earlier.Cause != first.Cause || later.Earlier.Earlier != nil {
		t.Fatalf("the later death left the record %+v, want its own keeping the first death's, which keeps nothing", later)
	}
	if words := RelaunchSentence(later); !strings.Contains(words, "ended because "+later.Cause+". ") || strings.Contains(words, first.Cause) || strings.Contains(words, olderCause) {
		t.Fatalf("the later death's record says %q, want %q and nothing of the earlier records", words, later.Cause)
	}
}

func TestAFalseDeathErasesNoEarlierEndStillUntold(t *testing.T) {
	t.Parallel()
	const oomDetail = "the pod's roles container was OOMKilled"
	const memory = "the pod's roles container, which runs every role of this issue, was killed because it used more than its " +
		`8 GiB memory limit. The runtime's detail: "gone: ` + oomDetail + `"`
	const noLimit = `the process died: "gone: ` + oomDetail + `"`
	for _, row := range []struct {
		name  string
		cause runtime.DeathCause
		words string
	}{
		{"an OOM kill at a recorded limit", runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}, memory},
		{"an OOM kill with no recorded limit", runtime.DeathCause{}, noLimit},
	} {
		for _, v := range []struct{ waits, restart bool }{{}, {restart: true}, {waits: true}, {waits: true, restart: true}} {
			name := row.name
			if v.waits {
				name += "; the sweep's report while the relaunch waits"
			}
			if v.restart {
				name += "; a restart before the read"
			}
			t.Run(name, func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(StateWorking)
				h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
					Detail: oomDetail, OutOfMemory: true, Cause: row.cause}})
				earlier := h.claim().EndedWork
				if !earlier.Tells() || earlier.Cause != row.words || earlier.Death != row.cause.Kind {
					t.Fatalf("G-1's death left %+v, want cause %q and kind %q", earlier, row.words, row.cause.Kind)
				}
				h.advanceToTurn(h.m)
				h.relaunched()
				h.must(StreamTurnStart{Claim: h.token})

				store := &unansweredCheckLaunchStore{memStore: h.store}
				h.m.deps.Store = store
				h.observe(runtime.Gone)
				waiting := h.wantWaitingWake(WakeLaunch)
				if !v.waits {
					store.failing = true
					h.advance(waiting.At.Sub(h.clock.Now()))
					store.failing = false
				}
				handed := h.claim()
				for whose, c := range map[string]Claim{"the claim": handed, "the store": h.store.load(h.token)} {
					if e := c.EndedWork; !e.Died || e.Generation != c.Generation || !e.Turn || !e.Tells() || e.Earlier == nil || !reflect.DeepEqual(*e.Earlier, earlier) {
						t.Fatalf("%s holds the record %+v after the false death, want it joined over G-1's, which it keeps whole", whose, e)
					}
				}
				handed.EndedWork.Earlier.Cause = "a copy's"
				if kept := h.claim().EndedWork.Earlier; kept.Cause != row.words {
					t.Fatalf("a copy of the claim shares G-1's record with the machine, which now holds %+v", *kept)
				}
				if v.restart {
					h.restart()
					if v.waits {
						firstAhead(h.deps.WakePace.Pacer, 1)
						h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})
						h.wantWaitingWake(WakeLaunch)
					}
				}
				if v.waits {
					h.observe(runtime.Alive)
					if held := h.m.View().WakeWaiting; held != nil {
						t.Fatalf("the claim still holds wake %+v after the sweep found G running, want the false death's relaunch dropped", *held)
					}
				} else {
					readRunning(t, h)
				}
				h.must(StreamTurnEnd{Claim: h.token})
				for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
					if !reflect.DeepEqual(c.EndedWork, earlier) {
						t.Fatalf("%s holds the record %+v after the read, want G-1's put back, untold: %+v", whose, c.EndedWork, earlier)
					}
				}
				wantSays(t, RelaunchSentence(h.claim().EndedWork), "ended because "+row.words+".", "The turn you were in was interrupted.",
					"Your tool calls in flight were never answered.", "No result of that work will come to you.")
			})
		}
	}
}
