package supervise

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func judgedOverARefusedTakeBack(t *testing.T) (*harness, runtime.Locator) {
	t.Helper()
	h := pacedHarness(t, wakeRate)
	h.reach(StateWorking)
	queueAhead(h, 1)
	ended := h.locator()
	h.store.fail("PutDelivery", errStoreRefused)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.NotRecordedProcess, At: h.clock.Now()}}); err == nil {
		t.Fatal("the take-back was written, want the store's refusal of it")
	}
	h.store.fail("PutDelivery", nil)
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
		{name: "a death judged, its take-back refused; a read finds the process running",
			stand: judgedOverARefusedTakeBack, read: readRunning},
		{name: "a death judged, its take-back refused; a read finds the process running; a report read neither way, its take-back refused",
			stand: judgedOverARefusedTakeBack, read: readRunning, death: true,
			between: func(t *testing.T, h *harness) {
				h.store.fail("PutDelivery", errStoreRefused)
				if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.NotRecordedProcess, At: h.clock.Now()}}); err == nil {
					t.Fatal("the take-back was written, want the store's refusal of it")
				}
				h.store.fail("PutDelivery", nil)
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
					t.Fatalf("%s holds the record %+v and the delivery, want no record of the ended launch and nothing to tell", whose, got)
				}
			}
			h.wantBudgets(Budgets{LaunchFailures: 1})

			if !row.atOnce {
				h.store.fail("ClaimActivity", nil)
				h.advanceToTurn(h.m)
			}
			h.relaunched()
			h.wantBudgets(Budgets{})
		})
	}
}

func TestAJudgementAfterARunningReadTypesTheRecordUnderItsOwnCause(t *testing.T) {
	t.Parallel()
	oom := runtime.Observation{Kind: runtime.Gone, Detail: "the pod's roles container was OOMKilled",
		Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}}
	t.Run("a displacement, its take-back refused, a restart, then a report read neither way", func(t *testing.T) {
		h, ended := judgedOverARefusedTakeBack(t)
		readRunning(t, h)
		h.store.fail("PutDelivery", errStoreRefused)
		if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), Displaced: true}}); err == nil {
			t.Fatal("the take-back was written, want the store's refusal of it")
		}
		h.store.fail("PutDelivery", nil)
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Uncertain, At: h.clock.Now()}})
		if got := h.store.load(h.token).EndedWork; !got.Displaced || got.Died || got.Cause != endDisplaced || got.Death != "" {
			t.Fatalf("the store holds the record %+v, want displaced's under %q", got, endDisplaced)
		}

		restartBehindAWave(t, h)
		dying := len(h.logs.lines(diedLine, "claim="+string(h.token)))
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.NotRecordedProcess, At: h.clock.Now()}})
		h.wantBudgets(Budgets{})
		if lines := len(h.logs.lines(diedLine, "claim="+string(h.token))); lines != dying {
			t.Fatalf("the report read neither way reached died, %d lines after %d, want it taken as the displacement", lines, dying)
		}
		h.wantWaitingWake(WakeLaunch)
		if place := h.m.view.Load().place; place == nil || place.Queue() != wakepace.Second {
			t.Fatalf("the relaunch waits at %+v, want a place in the second queue", place)
		}
		h.advanceToTurn(h.m)
		h.relaunched()
		h.wantBudgets(Budgets{})
	})
	t.Run("a later death of the process with a plain cause", func(t *testing.T) {
		h, ended := judgedOverARefusedTakeBack(t)
		readRunning(t, h)
		death := oom
		death.Locator, death.At = ended, h.clock.Now()
		h.must(RuntimeObservation{Observation: death})
		if got := h.claim().EndedWork; !got.Died || got.Cause != endDied(death) || got.Death != runtime.DeathMemoryLimit {
			t.Fatalf("the claim records %+v, want the later death's record under %q", got, endDied(death))
		}
		h.advanceToTurn(h.m)
		h.relaunched()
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
			const task = "the next task"
			h.must(StreamTurnStart{Claim: h.token})
			end := tc.end
			end.Locator, end.At = ended, h.clock.Now()
			h.must(RuntimeObservation{Observation: end})
			if got := h.claim().EndedWork; !got.Tells() || !got.Turn || !got.TaskTurn || !strings.HasPrefix(got.Cause, tc.cause) {
				t.Fatalf("the end left the record %+v, want its own record of the turn it cut off, untold, under %q", got, tc.cause)
			}
			if h.m.View().WakeWaiting != nil {
				h.advanceToTurn(h.m)
			}
			h.relaunched()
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
		t.Fatalf("the task sent again is under the record %+v, want it confirmed and the death's record told", h.claim().EndedWork)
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
}

func idleAfterARunningRead(t *testing.T) (*harness, runtime.Locator) {
	t.Helper()
	h, ended := workingOverTheProcessItsRefusedRelaunchKept(t)
	readRunning(t, h)
	h.must(StreamTurnEnd{Claim: h.token})
	h.reportActivity()
	c := h.claim()
	if c.State != StateIdle || !c.EndedWork.Outlived || c.EndedWork.Tells() {
		t.Fatalf("the claim is %s holding over the record %+v, want it idle with its task sent and unconfirmed and the cleared death's record told",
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
			t.Fatalf("the store holds the record %+v, want displaced's under %q, told by no delivery", got, endDisplaced)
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
	const task = "implement the plan"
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
	const task = "implement the plan"
	sends := func(t *testing.T, withTask, falseDeath bool, end runtime.Observation) (*harness, []string) {
		t.Helper()
		h := pacedHarness(t, wakeRate)
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: h.token})
		if withTask {
		}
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
		var sent []string
		return h, sent
	}
	for _, end := range []struct {
		name        string
		observation runtime.Observation
	}{
		{"a death", runtime.Observation{Kind: runtime.NotRecordedProcess}},
		{"a displacement", runtime.Observation{Kind: runtime.Gone, Displaced: true}},
		{"an end from outside the pod", runtime.Observation{Kind: runtime.Gone, EndReading: runtime.PodEndNotOurs}},
	} {
		for _, withTask := range []bool{true, false} {
			name := end.name + ", a role holding its task"
			if !withTask {
				name = end.name + ", a role holding no task"
			}
			t.Run(name, func(t *testing.T) {
				_, want := sends(t, withTask, false, end.observation)
				_, got := sends(t, withTask, true, end.observation)
				if withTask && len(want) != 2 {
					t.Fatalf("premise: with no false death the role was sent %q and holds, want its task at the turn's end and at the relaunch's ready where it holds one, and nothing where it holds none",
						want)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("after the false death and the read the role was sent\n%q\nwant what the same steps send with no false death\n%q", got, want)
				}
			})
		}
	}
}

func TestARunningReadTellsNothingOfTheDeathItEnded(t *testing.T) {
	t.Parallel()
	const task, next = "implement the plan", "the next task"
	told := func(t *testing.T, h *harness) {
		t.Helper()
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if e := c.EndedWork; e.Tells() || e.ToldBy != "" || !e.Outlived {
				t.Fatalf("%s holds the record %+v after the read, want the death's record told by no delivery", whose, e)
			}
		}
	}
	_ = func(t *testing.T, h *harness, want string, do ...Event) {
		t.Helper()
		for _, ev := range do {
			h.must(ev)
		}
	}
	t.Run("its take-back never landed", func(t *testing.T) {
		h, _ := judgedOverARefusedTakeBack(t)
		readRunning(t, h)
		told(t, h)
	})
	for _, restart := range []bool{false, true} {
		name := "its take-back landed"
		if restart {
			name += "; a restart before the task goes again"
		}
		t.Run(name, func(t *testing.T) {
			h, _ := workingOverTheProcessItsRefusedRelaunchKept(t)
			readRunning(t, h)
			if restart {
				h.restart()
			}
			told(t, h)
		})
	}
}

func TestARunningReadAfterARefusedTakeBackLeavesTheTaskAsTheDeathFoundIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), OutOfMemory: true}})
	h.relaunched()
	h.must(StreamTurnStart{Claim: h.token})
	h.store.fail("PutDelivery", errStoreRefused)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
		t.Fatal("the take-back was written, want the store's refusal of it")
	}
	h.store.fail("PutDelivery", nil)
	readRunning(t, h)
	for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
	}
}

func TestARunningReadAfterARefusedTakeBackKeepsTheMarksOfAnEndTheStoreLost(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	refused := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = refused
	h.store.fail("PutClaim", errStoreRefused)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		OutOfMemory: true}}); err == nil {
		t.Fatal("the death's claim write was taken, want the store's refusal of it")
	}
	h.store.fail("PutClaim", nil)
	h.restart()
	if c := h.claim(); c.EndedWork.Cause != "" || c.DeathCharged {
		t.Fatalf("premise: the restart restored the record %+v, charged=%v, over the task, want no record and no charge over the task the death took back, marked",
			c.EndedWork, c.DeathCharged)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(StreamTurnStart{Claim: h.token})
	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.store.fail("PutDelivery", errStoreRefused)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
		t.Fatal("the second death's take-back was written, want the store's refusal of it")
	}
	h.store.fail("PutDelivery", nil)
	readRunning(t, h)
	for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
	}
}

func landsAFalseDeath(t *testing.T, h *harness, ran string) string {
	t.Helper()
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store
	_ = h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		Detail: "a false death"}})
	store.failing = false
	c := h.claim()
	readRunning(t, h)
	return c.EndedWork.Cause
}

func TestAResultOfThePromptADeathReplacedIsStaleUntilTheTaskGoesAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)

	h.must(StreamTurnEnd{Claim: h.token})

}

func TestATaskSentAgainAfterACleanResultSaysNothingOfAnInterruption(t *testing.T) {
	t.Parallel()
	const oomDetail = "the pod's roles container was OOMKilled"
	sends := func(t *testing.T, falseDeath bool) ([]string, string) {
		t.Helper()
		h := newHarness(t)
		h.reach(StateWorking)
		h.reportActivity("subagent")
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
			Detail: oomDetail, OutOfMemory: true, Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}}})
		h.relaunched()
		h.must(StreamTurnStart{Claim: h.token})
		_ = h.claim().EndedWork
		var falseCause string
		if falseDeath {
			for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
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
		var got []string
		return got, falseCause
	}
	if want, _ := sends(t, false); len(want) != 0 {
		t.Fatalf("premise: with no false death the role was sent %q after the clean result, want nothing", want)
	}
	got, _ := sends(t, true)
	main := []string{}
	want := []string{}
	t.Logf("the role was sent\n%q\nmain sends\n%q", got, main)
	if !slices.Equal(got, want) {
		t.Errorf("after the clean result, the false death and the read the role was sent\n%q\nwant main's text with the false death's sentence replaced by the sentence of a task sent again, then without it\n%q\nmain sends\n%q",
			got, want, main)
	}
}

func TestATaskSentAgainTellsTheEarlierEndWhoseTellingItsTakeBackUndid(t *testing.T) {
	t.Parallel()
	const oomDetail = "the pod's roles container was OOMKilled"
	type then int
	const (
		laterDeath then = iota
		endFromOutside
		nothing
	)
	type result int
	const (
		providerError result = iota
		notInvoked
		clean
	)
	sends := func(t *testing.T, inTurn bool, r result, next then, falseDeath bool) (EndedWork, []string, string, string) {
		t.Helper()
		h := newHarness(t)
		if inTurn {
			h.reach(StateWorking)
			h.reportActivity("subagent")
		} else {
			h.reach(StateReady)
		}
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
			Detail: oomDetail, OutOfMemory: true, Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}}})
		earlier := h.claim().EndedWork
		if h.m.View().WakeWaiting != nil {
			h.advanceToTurn(h.m)
		}
		h.relaunched()
		h.must(StreamTurnStart{Claim: h.token})
		h.restart()
		var falseCause string
		if falseDeath {
			for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
				if e := c.EndedWork; e.Cause != earlier.Cause || e.Generation != earlier.Generation || !e.Tells() {
					t.Errorf("%s holds the record %+v after the read, want G-1's, put back untold", whose, e)
				}
			}
		}
		switch r {
		case providerError:
		case clean:
		}
		h.must(StreamTurnEnd{Claim: h.token})
		var note string
		switch next {
		case laterDeath:
			h.must(StreamTurnStart{Claim: h.token})
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				Detail: "a later death"}})
			h.relaunched()
		case endFromOutside:
			h.reportActivity()
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				EndReading: runtime.PodEndNotOurs}})
			if h.m.View().WakeWaiting != nil {
				h.advanceToTurn(h.m)
			}
			h.relaunched()
		}
		var got []string
		return earlier, got, note, falseCause
	}
	for _, row := range []struct {
		name   string
		inTurn bool
		r      result
		next   then
	}{
		{"G-1's death in its task's turn, a result not invoked, a later death", true, notInvoked, laterDeath},
		{"G-1's death in its task's turn, a provider error, a later death", true, providerError, laterDeath},
		{"G-1's death in its task's turn, a provider error, an end from outside the pod", true, providerError, endFromOutside},
		{"G-1's death in its task's turn, a clean result, an end from outside the pod", true, clean, endFromOutside},
		{"G-1's death in ready, a provider error", false, providerError, nothing},
		{"G-1's death in ready, a clean result", false, clean, nothing},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, want, note, _ := sends(t, row.inTurn, row.r, row.next, false)
			_, got, _, _ := sends(t, row.inTurn, row.r, row.next, true)
			if note != "" {
				for i := range want {
					want[i] = strings.Replace(want[i], note+"\n\n", "", 1)
				}
			}
			if row.inTurn {
			}
			said := []string{}
			switch row.next {
			case laterDeath:
				if len(want) != 2 {
					t.Fatalf("premise: with no false death the role was sent %q, want the retry and the next process's prompt", want)
				}
				said = append(said, strings.TrimSuffix(want[1], owedTask))
			case endFromOutside:
			}
			main := make([]string, len(said))
			wantGot := make([]string, len(said))
			for i := range said {
			}
			t.Logf("the role was sent\n%q\nmain sends\n%q", got, main)
			if !slices.Equal(got, wantGot) {
				t.Fatalf("after the false death and the read the role was sent\n%q\nwant main's text with the false death's sentence replaced by G-1's end, the later death's joined to it, and the sentence of a task sent again in the first\n%q\nmain sends\n%q",
					got, wantGot, main)
			}
			if row.r == clean {
				if len(want) != 0 {
					t.Fatalf("premise: with no false death the role was sent %q after a clean result, want nothing", want)
				}
				return
			}
			lessSentAgain := make([]string, len(got))
			for i, p := range got {
			}
			if !slices.Equal(lessSentAgain, want) {
				t.Fatalf("after the false death and the read the role was sent, less the sentence of a task sent again,\n%q\nwant what the same steps send with no false death, less the provider-error note of the replaced prompt\n%q",
					lessSentAgain, want)
			}
		})
	}
}

func TestADeathThatStandsTellsNothingOfTheToldRecordItKeeps(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, olderToldClaim())
	h.reach(StateWorking)
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		Detail: "the death that stands"}})
	first := h.claim().EndedWork
	if first.Earlier == nil || first.Earlier.Cause != olderCause || !first.Earlier.Told || !first.Tells() {
		t.Fatalf("premise: the death left the record %+v, want its own, untold, keeping the older told record whole", first)
	}
	h.relaunched()
	if e := h.claim().EndedWork; !e.Tells() || e.Cause != first.Cause || strings.Contains(RelaunchSentence(e), olderCause) {
		t.Fatalf("at the relaunch's ready the claim holds the record %+v, telling %q, want the death's own, which tells nothing of the older record",
			e, RelaunchSentence(e))
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.restart()
	for whose, c := range map[string]Claim{"the restored claim": h.claim(), "the store": h.store.load(h.token)} {
		if e := c.EndedWork; e.Tells() || e.Cause != first.Cause || e.Earlier == nil || !e.Earlier.Told {
			t.Fatalf("after the relaunch's turn and a restart %s holds the record %+v, want the death's own, told, keeping the older record told",
				whose, e)
		}
	}
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		Detail: "a later death"}})
	later := h.claim().EndedWork
	if later.Earlier == nil || later.Earlier.Cause != first.Cause || later.Earlier.Earlier != nil {
		t.Fatalf("the later death left the record %+v, want its own keeping the first death's, which keeps nothing", later)
	}
	h.relaunched()
	for i, cause := range []string{first.Cause, later.Cause} {
	}
}

func TestAFalseDeathErasesNoEarlierEndStillUntold(t *testing.T) {
	t.Parallel()
	const next = "the next task"
	const oomDetail = "the pod's roles container was OOMKilled"
	const memory = "the pod's roles container, which runs every role of this issue, was killed because it used more than its " +
		`8 GiB memory limit. The runtime's detail: "gone: ` + oomDetail + `"`
	const noLimit = `the process died: "gone: ` + oomDetail + `"`
	const cut = "Your tool calls in flight were never answered. The daemon has no report of the background work of that turn. " +
		"So the subagents and background jobs of that turn are gone. " +
		"Every other subagent and background job that you started in that process is gone too. " +
		"No result of that work will come to you. Your transcript does not say so. "
	const interrupted = "Your previous turn on this task was interrupted. Your process ended because "
	const instruction = "Before you do any of that work again, check what it already did. Then continue the task.\n\n"
	taskTurn := func(h *harness, _ fake.Prompt) { h.must(StreamTurnStart{Claim: h.token}) }
	for _, row := range []struct {
		name     string
		turn     func(h *harness, ready fake.Prompt)
		noLimit  bool
		tookBack bool
		want     string
	}{
		{name: "a turn the agent was in when its task came",
			turn: func(h *harness, ready fake.Prompt) {
				h.must(StreamTurnStart{Claim: h.token})
			},
			want: afterEarlierEnd + owedTask},
		{name: "the task's own turn, its prompt's result still to come", tookBack: true,
			turn: taskTurn},
		{name: "the task's own turn after an OOM kill with no recorded limit", tookBack: true, noLimit: true,
			turn: taskTurn},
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
				cause := runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}
				wantCause := memory
				if row.noLimit {
					cause, wantCause = runtime.DeathCause{}, noLimit
				}
				h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
					Detail: oomDetail, OutOfMemory: true, Cause: cause}})
				earlier := h.claim().EndedWork
				if !earlier.Tells() || earlier.Cause != wantCause || earlier.Death != cause.Kind {
					t.Fatalf("G-1's death left %+v, want cause %q and kind %q", earlier, wantCause, cause.Kind)
				}
				h.advanceToTurn(h.m)
				h.relaunched()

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
					if e := c.EndedWork; !e.Died || e.Generation != c.Generation || !e.Turn || !e.Tells() || e.Earlier == nil || !reflect.DeepEqual(*e.Earlier, earlier) || e.TookBackEarlierTask != row.tookBack || e.TookBackEarlierOutOfMemory != row.tookBack {
						t.Fatalf("%s holds the record %+v over the task after the false death, want it joined over G-1's, which it keeps whole, naming the task where it took it back",
							whose, e)
					}
				}
				handed.EndedWork.Earlier.Cause = "a copy's"
				if kept := h.claim().EndedWork.Earlier; kept.Cause != wantCause {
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
					h.conn.SetStreaming(true)
					h.observe(runtime.Alive)
					h.conn.SetStreaming(false)
					if held := h.m.View().WakeWaiting; held != nil {
						t.Fatalf("the claim still holds wake %+v after the sweep found G running, want the false death's relaunch dropped", *held)
					}
				} else {
					readRunning(t, h)
				}
				h.must(StreamTurnEnd{Claim: h.token})
				for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
					want := earlier
					if row.tookBack {
					}
					if !reflect.DeepEqual(c.EndedWork, want) {
						t.Fatalf("%s holds the record %+v after the read, want G-1's put back, untold: %+v", whose, c.EndedWork, want)
					}
				}

				h.must(StreamTurnStart{Claim: h.token})
				if e := h.claim().EndedWork; e.Tells() {
					t.Fatalf("the turn of the task left the record %+v, want it told by", e)
				}
				h.must(StreamTurnEnd{Claim: h.token})
			})
		}
	}
}
