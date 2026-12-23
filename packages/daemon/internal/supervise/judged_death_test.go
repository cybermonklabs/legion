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
			if c.ProcessGone && h.armed(TimerTurn) {
				t.Errorf("TimerTurn is armed over the process %s reported gone, want it disarmed", ended.Incarnation)
			}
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
			sent := len(h.prompts())
			h.relaunched()
			got := h.wantPrompts(sent + 1)[sent].Message
			if !strings.Contains(got, "ended because "+told) || !row.death && strings.Contains(got, "the process died") {
				t.Fatalf("the relaunched role was sent %q, want it told %q", got, told)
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
			sent := len(h.prompts())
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
				if got := c.EndedWork; got.Generation == read || got.Tells() || c.Pending != nil {
					t.Fatalf("%s holds the record %+v and the delivery %+v, want no record of the ended launch and nothing to tell", whose, got, c.Pending)
				}
			}
			h.wantBudgets(Budgets{LaunchFailures: 1})

			if !row.atOnce {
				h.store.fail("ClaimActivity", nil)
				h.advanceToTurn(h.m)
			}
			h.relaunched()
			h.wantPrompts(sent)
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
		sent := len(h.prompts())
		h.relaunched()
		h.wantBudgets(Budgets{})
		got := h.wantPrompts(sent + 1)[sent].Message
		if !strings.Contains(got, "ended because "+endDisplaced+".") || strings.Contains(got, "the process died") {
			t.Fatalf("the relaunched role was sent %q, want it told the replacement", got)
		}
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
		sent := len(h.prompts())
		h.relaunched()
		if got := h.wantPrompts(sent + 1)[sent].Message; !strings.Contains(got, "8 GiB memory limit") {
			t.Fatalf("the relaunched role was sent %q, want the plain words of the death that killed its process", got)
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
			h.must(RequestDeliver{Claim: h.token, Task: owedTask})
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
			sent := len(h.prompts())
			h.relaunched()
			told := h.wantPrompts(sent + 1)[sent].Message
			if !strings.Contains(told, "8 GiB memory limit") || strings.Contains(told, endDisplaced) || strings.Contains(told, endFromOutside) {
				t.Fatalf("the relaunched role was sent %q, want the plain words of the death that killed its process", told)
			}
			if !strings.HasSuffix(told, owedTask) {
				t.Fatalf("the relaunched role was sent %q, want the task %q", told, owedTask)
			}
		})
	}
}

// A death died decided and told — its task taken back, sent again and taken by its card in a turn
// — and then ended by a read that found the process running leaves its record of the launch told
// and outlived (EndedWork.Outlived). The process ran on, so a later end of it that cuts off the
// turn it is in is that end's own to record and to tell: recordEnd records it afresh, with its own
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
			h.take()
			h.must(StreamTurnEnd{Claim: h.token})
			const task = "the next task"
			h.must(RequestDeliver{Claim: h.token, Task: task})
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
			if got, p := h.claim().EndedWork, h.pending(); !got.Told || got.Tells() || p.Task != task || p.ConfirmedAt.IsZero() {
				t.Fatalf("the death's record is %+v over the task %+v, want it told by the task sent again and a new task's turn running", got, p)
			}
			end := tc.end
			end.Locator, end.At = ended, h.clock.Now()
			h.must(RuntimeObservation{Observation: end})
			if got := h.claim().EndedWork; !got.Tells() || !got.Turn || !got.TaskTurn || !strings.HasPrefix(got.Cause, tc.cause) {
				t.Fatalf("the end left the record %+v, want its own record of the turn it cut off, untold, under %q", got, tc.cause)
			}
			if h.m.View().WakeWaiting != nil {
				h.advanceToTurn(h.m)
			}
			sent := len(h.prompts())
			h.relaunched()
			told := h.wantPrompts(sent + 1)[sent].Message
			if !strings.Contains(told, "ended because "+tc.cause) || !strings.HasSuffix(told, task) {
				t.Fatalf("the relaunched role was sent %q, want it told the end that cut its turn off, %q, and its task", told, tc.cause)
			}
		})
	}
}

// was in, and the mark of that take-back names the task under the id it keeps; the process ran
// on, so that task, sent again and taken by its card in the next turn, is in no turn the death
// cut off. A suspension held for that turn runs at its end (suspendHeldAtEnd), whose let-go cuts
// off nothing: the turn is over and the activity report says nothing runs. So the suspension
// records nothing, the death's record stays told, and the resumed role is told nothing.
func TestASuspensionAtTheEndOfATurnAfterARunningReadRecordsNoTurnCutOff(t *testing.T) {
	t.Parallel()
	h, _ := workingOverTheProcessItsRefusedRelaunchKept(t)
	readRunning(t, h)
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	p := h.pending()
	if p.ConfirmedAt.IsZero() || !h.claim().EndedWork.Told {
		t.Fatalf("the task sent again is %+v under the record %+v, want it confirmed and the death's record told", p, h.claim().EndedWork)
	}
	h.reportActivity()
	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the suspension answered %v, want it held for the turn", err)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateSuspended)
	if got := h.claim().EndedWork; got.Tells() {
		t.Fatalf("the suspension at the turn's end left the record %+v telling, want nothing told of a turn no end cut off", got)
	}
	sent := len(h.prompts())
	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	if h.m.View().WakeWaiting != nil {
		h.advanceToTurn(h.m)
	}
	h.relaunched()
	h.wantPrompts(sent)
}

// process was in ends, the task the death took back is published again as a task sent again, no
// card of it is taken, and the process's activity report says nothing runs. So the next end of the
// process cuts off nothing, and the judgement it is types the record the cleared death left
// (unjudgedRecord, retype) rather than recording afresh (EndedWork.Outlived).
func idleAfterARunningRead(t *testing.T) (*harness, runtime.Locator) {
	t.Helper()
	h, ended := workingOverTheProcessItsRefusedRelaunchKept(t)
	readRunning(t, h)
	h.must(StreamTurnEnd{Claim: h.token})
	h.reportActivity()
	c := h.claim()
	if c.State != StateIdle || c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() || !c.EndedWork.Outlived || c.EndedWork.Tells() {
		t.Fatalf("the claim is %s holding %+v over the record %+v, want it idle with its task sent and unconfirmed and the cleared death's record told",
			c.State, c.Pending, c.EndedWork)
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
		task := h.pending()
		sent := len(h.prompts())
		h.relaunched()
		if told, want := h.wantPrompts(sent + 1)[sent].Message, copyTask(task.ID)+task.Task; told != want {
			t.Fatalf("the relaunched role was sent %q, want its task with only the copy notice %q", told, want)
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
	relaunched := func(t *testing.T, h *harness) string {
		t.Helper()
		if h.m.View().WakeWaiting != nil {
			h.advanceToTurn(h.m)
		}
		sent := len(h.prompts())
		h.relaunched()
		return h.wantPrompts(sent + 1)[sent].Message
	}
	t.Run("a later end that cuts off the turn in flight", func(t *testing.T) {
		h, ended := workingOverTheProcessItsRefusedRelaunchKept(t)
		readRunning(t, h)
		if got, p := h.claim().EndedWork, h.pending(); got.Turn || got.TaskTurn || p.Interrupted || p.OutOfMemory {
			t.Fatalf("after the read the record is %+v over the task %+v, want neither saying a turn was cut off", got, p)
		}
		sent := len(h.prompts())
		h.must(StreamTurnEnd{Claim: h.token})
		if again, want := h.wantPrompts(sent + 1)[sent].Message, sentAgainTask+task; again != want {
			t.Fatalf("the running process was sent\n%q\nwant\n%q", again, want)
		}
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), EndReading: runtime.PodEndNotOurs}})
		cutOff := "Your tool calls in flight were never answered. The daemon has no report of the background work of that turn. " +
			"So the subagents and background jobs of that turn are gone. " +
			"Every other subagent and background job that you started in that process is gone too. " + lost
		if got, want := RelaunchSentence(h.claim().EndedWork), "Your previous process ended because "+outside+". The turn you were in was interrupted. "+
			cutOff+"Before you start any of that work again, check what it already did."; got != want {
			t.Fatalf("the record's sentence is\n%q\nwant\n%q", got, want)
		}
		if got, want := relaunched(t, h), "Your previous turn on this task was interrupted. Your process ended because "+outside+". "+
			cutOff+"Before you do any of that work again, check what it already did. Then continue the task.\n\n"+task; got != want {
			t.Fatalf("the relaunched role was sent\n%q\nwant\n%q", got, want)
		}
	})
}

// before it: a role holding its task, which reached the agent in a turn of its own, is sent that
func TestAnEndThatCutsOffNothingAfterARunningReadTellsWhatItWouldWithNoFalseDeath(t *testing.T) {
	t.Parallel()
	const task = "implement the plan"
	sends := func(t *testing.T, withTask, falseDeath bool, end runtime.Observation) (*harness, []string) {
		t.Helper()
		h := pacedHarness(t, wakeRate)
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: h.token})
		if withTask {
			h.must(RequestDeliver{Claim: h.token, Task: task})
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
		for _, p := range h.prompts() {
			sent = append(sent, p.Message)
		}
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
				base, want := sends(t, withTask, false, end.observation)
				h, got := sends(t, withTask, true, end.observation)
				if withTask && len(want) != 2 || !withTask && (len(want) != 0 || base.claim().Pending != nil) {
					t.Fatalf("premise: with no false death the role was sent %q and holds %+v, want its task at its delivery and at the relaunch's ready where it holds one, and nothing where it holds none",
						want, base.claim().Pending)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("after the false death and the read the role was sent\n%q\nwant what the same steps send with no false death\n%q", got, want)
				}
				if !withTask && h.claim().Pending != nil {
					t.Fatalf("the role holding no task holds %+v after the relaunch, want it woken for nothing", *h.claim().Pending)
				}
			})
		}
	}
}

// empty), and nothing tells it: no message to that process, no relaunch task and no architect's
// reads the record from the store; its card's take confirms it and the end of its turn settles
// it, so the next task, of another id, is its text alone. Each row checks the whole text of each
// message the process gets after the read.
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
	sends := func(t *testing.T, h *harness, want string, do ...Event) {
		t.Helper()
		sent := len(h.prompts())
		for _, ev := range do {
			h.must(ev)
		}
		if got := h.wantPrompts(sent + 1)[sent].Message; got != want {
			t.Fatalf("the running process was sent\n%q\nwant\n%q", got, want)
		}
	}
	t.Run("its take-back never landed", func(t *testing.T) {
		h, _ := judgedOverARefusedTakeBack(t)
		readRunning(t, h)
		if p := h.pending(); p.ConfirmedAt.IsZero() || h.claim().EndedWork.SentAgain != "" {
			t.Fatalf("the read left the task %+v under the record %+v, want it confirmed and sent again never", p, h.claim().EndedWork)
		}
		sends(t, h, next, StreamTurnEnd{Claim: h.token}, RequestDeliver{Claim: h.token, Task: next})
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
			if p, e := h.pending(), h.store.load(h.token).EndedWork; e.SentAgain != p.ID || p.Interrupted || p.OutOfMemory {
				t.Fatalf("the read left the task %+v under the stored record %+v, want it named the task sent again, unmarked", p, e)
			}
			if restart {
				h.restart()
			}
			sends(t, h, sentAgainTask+task, StreamTurnEnd{Claim: h.token})
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
			sends(t, h, next, StreamTurnEnd{Claim: h.token}, RequestDeliver{Claim: h.token, Task: next})
			told(t, h)
		})
	}
}

// interrupted by a pod that ran out of memory; the relaunch's turn took its card, so that end's
// record is told. A death died judged then records the task's turn as
func TestARunningReadAfterARefusedTakeBackLeavesTheTaskAsTheDeathFoundIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), OutOfMemory: true}})
	h.relaunched()
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	before, earlier := h.pending(), h.claim().EndedWork
	if !before.Interrupted || !before.OutOfMemory || before.ConfirmedAt.IsZero() || earlier.Tells() {
		t.Fatalf("premise: the relaunch holds the task %+v under the record %+v, want it confirmed with the earlier end's marks, that end told",
			before, earlier)
	}
	h.store.fail("PutDelivery", errStoreRefused)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
		t.Fatal("the take-back was written, want the store's refusal of it")
	}
	h.store.fail("PutDelivery", nil)
	if e, p := h.claim().EndedWork, h.pending(); !e.Died || !e.TaskTurn || e.Earlier == nil || !reflect.DeepEqual(*e.Earlier, earlier) ||
		e.TookBack != "" || p.ID != before.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("the death left the record %+v over the task %+v, want died's record of the task's turn keeping the earlier end's told record %+v whole, the task still confirmed under %s",
			e, p, earlier, before.ID)
	}
	readRunning(t, h)
	for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
		if p := c.Pending; p == nil || c.EndedWork.SentAgain != "" || p.ID != before.ID || p.ConfirmedAt.IsZero() ||
			p.Interrupted != before.Interrupted || p.OutOfMemory != before.OutOfMemory {
			t.Fatalf("%s holds the task %+v under the record %+v after the read, want %s still confirmed with the marks it held, interrupted=%v outOfMemory=%v, and sent again never",
				whose, p, c.EndedWork, before.ID, before.Interrupted, before.OutOfMemory)
		}
		if !reflect.DeepEqual(c.EndedWork, earlier) {
			t.Fatalf("%s holds the record %+v after the read, want the earlier end's put back as it stood, told: %+v", whose, c.EndedWork, earlier)
		}
	}
}

// again, and the next turn takes its card, marks and all. A second death, judged afresh, records the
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
	if c := h.claim(); c.EndedWork.Cause != "" || c.DeathCharged || c.Pending == nil || !c.Pending.Interrupted || !c.Pending.OutOfMemory ||
		!c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("premise: the restart restored the record %+v, charged=%v, over the task %+v, want no record and no charge over the task the death took back, marked",
			c.EndedWork, c.DeathCharged, c.Pending)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	before := h.pending()
	if before.ConfirmedAt.IsZero() || !before.Interrupted || !before.OutOfMemory {
		t.Fatalf("premise: the next turn holds the task %+v, want it confirmed with the first death's marks", before)
	}
	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.store.fail("PutDelivery", errStoreRefused)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
		t.Fatal("the second death's take-back was written, want the store's refusal of it")
	}
	h.store.fail("PutDelivery", nil)
	if e, p := h.claim().EndedWork, h.pending(); !e.Died || !e.TaskTurn || e.Earlier != nil || p.ID != before.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("premise: the second death left the record %+v over the task %+v, want died's record of the task's turn, keeping no earlier one, the task still confirmed under %s",
			e, p, before.ID)
	}
	readRunning(t, h)
	for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
		if p := c.Pending; p == nil || c.EndedWork.SentAgain != "" || p.ID != before.ID || p.ConfirmedAt.IsZero() || !p.Interrupted || !p.OutOfMemory {
			t.Fatalf("%s holds the task %+v under the record %+v after the read, want %s still confirmed with the first death's marks, and sent again never",
				whose, p, c.EndedWork, before.ID)
		}
	}
}

// and a false death that a read found running names no end there: every message after the read is
// task sent again where the death's take-back landed, and the provider error of the turn that
// the task interrupted and out of memory. The turn of relaunch G takes the task's card, which
// tells G-1's record, and the daemon restarts before that turn ends. A death of G then comes, its
// it stood (reportedProcess). G's turn then ends on the provider's failure: the answer that
// stopped on "error" reaches the daemon before the read or after it, and the turn's end after it.
// Where the store refuses the death's take-back, the task is still confirmed at the turn's end,
// which takes the task back with its marks and takes back what the task's confirmation told
// (taskErrored, takeBackPending, untellBy), G-1's record among them where the death keeps it, so
// G-1's record tells again; the task goes again, behind that record's sentence, once the retry's
// wait has passed. Every message the two claims were sent after the restart is compared whole: the
// one retry, behind G-1's interruption under G-1's cause, its subagent and the out-of-memory note
// G-1's death gives, and the note of the provider error.
// Where the take-back lands, it takes the confirmation back from the turn G was running, so that
// turn's end keeps no provider error for a task it no longer holds, and no retry's wait comes of
// it. The take-back clears the confirmation that told G-1's record, so it stores that record
// untold (interrupted). The read puts it back untold and puts G-1's marks back on the task
// (EndedWork.TookBackEarlierTask), and the turn's end sends the task again to G behind G-1's end,
// told in its record's words with its out-of-memory note (Tells), and then the sentence of a task
// sent again (Delivery.message). That one message, with the sentence of a task sent again
// (sentAgainTask) taken out, is compared whole with the retry of the run with no false death, less
// the provider-error note that retry carries (Delivery.ProviderErrorNote, read off that run's
// task); and that sentence stands right in front of the task. Each row runs with G-1's memory
// limit recorded and without it, its run with no false death first, on a harness of its own.
// leaves it outlived, under the false death's cause and told by no delivery, and the retry names
// no G-1 end; and where the take-back landed, the read taking G-1's marks off the task fails the
// row at its check of the task after the read. untellBy leaving the telling of the record a death
// keeps as it stood fails the refused rows: the retry names no subagent and says the daemon has no
// report of that turn. The take-back leaving G-1's record told by the confirmation it clears fails
// every landed row at its check of the record after the read, the record put back told.
func TestARetryAfterARunningReadNamesTheEndItWouldWithNoFalseDeath(t *testing.T) {
	t.Parallel()
	const oomDetail = "the pod's roles container was OOMKilled"
	// message the claim was sent after the restart, and the task the claim holds at the end.
	sends := func(t *testing.T, cause runtime.DeathCause, falseDeath, landed, answerFirst bool) (string, []string, Delivery) {
		t.Helper()
		h := newHarness(t)
		h.reach(StateWorking)
		h.reportActivity("subagent")
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
			Detail: oomDetail, OutOfMemory: true, Cause: cause}})
		earlier := h.claim().EndedWork.Cause
		h.relaunched()
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		if p, e := h.pending(), h.claim().EndedWork; !p.Interrupted || !p.OutOfMemory || p.ConfirmedAt.IsZero() || e.Tells() {
			t.Fatalf("premise: G's turn holds the task %+v under the record %+v, want it confirmed with G-1's marks and G-1's record told", p, e)
		}
		h.restart()
		// ran is the task G's turn took.
		sent, ran := len(h.prompts()), h.pending().ID
		failed := func() {
			h.must(StreamAnswered{Claim: h.token, Model: "anthropic/claude", StopReason: stopReasonError, Generation: h.generation()})
		}
		if falseDeath {
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.m.deps.Store = store
			if !landed {
				h.store.fail("PutDelivery", errStoreRefused)
			}
			err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
				Detail: "a false death"}})
			h.store.fail("PutDelivery", nil)
			store.failing = false
			if p := h.pending(); landed && (p.ID != ran || !p.ConfirmedAt.IsZero()) || !landed && (err == nil || p.ID != ran) {
				t.Fatalf("premise: the false death answered %v and left the task %+v, want its take-back landed=%v", err, p, landed)
			}
			if answerFirst {
				failed()
			}
			readRunning(t, h)
			switch p, e := h.pending(), h.claim().EndedWork; {
			case landed && (!p.Interrupted || !p.OutOfMemory || !p.ConfirmedAt.IsZero() || e.SentAgain != p.ID || e.Cause != earlier || !e.Tells()):
				t.Fatalf("after the read G holds the task %+v under the record %+v, want it sent again with G-1's marks under G-1's record, put back untold", p, e)
			case !landed && (!p.Interrupted || !p.OutOfMemory || p.ConfirmedAt.IsZero()):
				t.Fatalf("premise: after the read G holds the task %+v, want it confirmed with G-1's marks", p)
			}
		}
		if !falseDeath || !answerFirst {
			failed()
		}
		h.must(StreamTurnEnd{Claim: h.token})
		if h.armed(TimerPromptRetry) {
			h.advance(promptRetryFirst)
		}
		var got []string
		for _, p := range h.prompts()[sent:] {
			got = append(got, p.Message)
		}
		return earlier, got, h.pending()
	}
	for _, limit := range []struct {
		name  string
		cause runtime.DeathCause
		note  string
	}{
		{"G-1's memory limit recorded", runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}, outOfMemoryGuidance},
		{"no memory limit recorded", runtime.DeathCause{}, outOfMemoryTask},
	} {
		for _, landed := range []bool{false, true} {
			for _, answerFirst := range []bool{false, true} {
				name := limit.name + ", the take-back refused"
				if landed {
					name = limit.name + ", the take-back landed"
				}
				if answerFirst {
					name += ", the provider's failure answered before the read"
				} else {
					name += ", the provider's failure answered after the read"
				}
				t.Run(name, func(t *testing.T) {
					earlier, want, held := sends(t, limit.cause, false, landed, answerFirst)
					_, got, _ := sends(t, limit.cause, true, landed, answerFirst)
					if len(want) != 1 || !strings.HasPrefix(want[0], "Your previous turn on this task was interrupted. Your process ended because "+earlier+". ") ||
						!strings.Contains(want[0], saysSubagentStopped) || !strings.Contains(want[0], limit.note) ||
						strings.Contains(want[0], outOfMemoryStatement) != (limit.note == outOfMemoryTask) ||
						held.ProviderErrorNote == "" || !strings.HasSuffix(want[0], held.Task) {
						t.Fatalf("premise: with no false death the role was sent %q holding %+v, want one retry of its task behind G-1's interruption under %q, its subagent, the note %q and a provider-error note",
							want, held, earlier, limit.note)
					}
					if !landed {
						if !slices.Equal(got, want) {
							t.Fatalf("after the false death and the read the role was sent\n%q\nwant what the same steps send with no false death\n%q", got, want)
						}
						return
					}
					retry := strings.Replace(want[0], held.ProviderErrorNote+"\n\n", "", 1)
					if len(got) != 1 || strings.Count(got[0], sentAgainTask) != 1 || !strings.HasSuffix(got[0], sentAgainTask+held.Task) ||
						strings.Replace(got[0], sentAgainTask, "", 1) != retry {
						t.Fatalf("after the false death, its take-back landed, and the read the role was sent\n%q\nwant, with the sentence of a task sent again in front of the task, what the same steps send with no false death less the provider-error note of the replaced turn\n%q",
							got, retry)
					}
				})
			}
		}
	}
}

// landsAFalseDeath is a death of G, read neither way, that takes back the task whose card the turn
// took (ran): its take-back lands, its relaunch is refused by the lifecycle recheck, and a read
func landsAFalseDeath(t *testing.T, h *harness, ran string) string {
	t.Helper()
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store
	err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		Detail: "a false death"}})
	store.failing = false
	c := h.claim()
	if p, e := c.Pending, c.EndedWork; p == nil || p.ID != ran || !p.ConfirmedAt.IsZero() || !e.Died || e.Generation != c.Generation {
		t.Fatalf("premise: the false death answered %v and left the task %+v under the record %+v, want its record and its take-back landed",
			err, p, e)
	}
	readRunning(t, h)
	return c.EndedWork.Cause
}

// A death's take-back replaces the message the agent took: the task keeps its id, and goes again
// under the key the take-back gave it (renewPublishKey), so a card of the message the take-back
// replaced, read before the task goes again, takes nothing, and the end of that turn on the
// provider's failure keeps no provider error for a task no turn holds. After a read finds the
// process running, the turn's end publishes the task again behind the sentence of a task sent
// again, with no provider-error note and no retry's wait; the card of that message takes it, the
// end of its turn settles it, and nothing is published twice.
func TestACardOfTheMessageADeathReplacedTakesNothingUntilTheTaskGoesAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	ran := h.pending().ID
	replaced := h.tasks.eventOf(ran)
	landsAFalseDeath(t, h, ran)
	sent := len(h.prompts())

	h.must(StreamCardTaken{Claim: h.token, EventID: replaced})
	h.must(StreamAnswered{Claim: h.token, Model: "anthropic/claude", StopReason: stopReasonError, Generation: h.generation()})
	if p := h.pending(); p.ID != ran || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the card of the replaced message the task is %+v, want %s untaken", p, ran)
	}

	h.must(StreamTurnEnd{Claim: h.token})
	if p := h.pending(); p.ID != ran || p.ProviderErrorNote != "" || h.armed(TimerPromptRetry) {
		t.Fatalf("after the replaced turn's end on the provider's failure the task is %+v (retry armed %v), want %s with no provider error taken from it",
			p, h.armed(TimerPromptRetry), ran)
	}
	resent := h.wantPrompts(sent + 1)[sent]
	if resent.DeliveryID != ran || !strings.HasSuffix(resent.Message, sentAgainTask+owedTask) {
		t.Fatalf("the turn's end sent %+v, want the task %s again behind the sentence of a task sent again", resent, ran)
	}
	if key := h.tasks.all()[sent].DedupeKey; key != ran+"."+replaced {
		t.Fatalf("the task went again under key %q, want %q, named by the message the take-back replaced", key, ran+"."+replaced)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})
	if c := h.claim(); c.Pending != nil {
		t.Fatalf("after the end of the turn that took the message published again the claim holds %+v, want the task settled", c.Pending)
	}
	h.wantPrompts(sent + 1)
}

// A false death's take-back undoes the telling of the take it takes back, so a read that finds the
// process running puts the told record of an earlier launch's end that the death's record kept
// back untold, and the next message tells it. Launch G-1 dies of its memory limit, either in its
// task's turn, in which a subagent ran, whose take-back marks the task interrupted and out of
// memory, or ready, holding its task published and not taken, a plain-cause death of a role
// holding its task that leaves the task unmarked. The turn of relaunch G takes the task's card
// behind G-1's sentence, which tells G-1's record, and the daemon restarts before that turn ends.
// A death of G then comes, its relaunch refused by the lifecycle recheck and its take-back
// landed: its record replaces G-1's told record and keeps it (EndedWork.Earlier), and the
// take-back stores it untold (interrupted). A read finds G running and puts it back
// (reportedProcess). G's turn ends, on the provider's failure or clean, with no task to keep or
// settle. Its end sends the task again behind G-1's sentence, the out-of-memory note G-1's marks
// give and the sentence of a task sent again (Delivery.message, Tells), and that message carries
// G-1's record. Then:
//   - a later death of G in the turn that takes that message: the take tells G-1's record, so the
//     later death's record is its own, and the next process is told that death.
//   - G's pod ended from outside it with nothing running, before a card of that message is
//     taken: G-1's record still tells, the end leaves it (leaveRecord), and the relaunch tells it.
//
// Each message after the restart is compared whole with main's text for the same events, where a
// with that sentence replaced by G-1's end, by the later death's in the next process's message, and
// with the sentence of a task sent again in the first. Where the run with no false death sends
// messages, those are the same less the note of the provider error of the turn the landed
// take-back replaced. Where that turn ended clean, that run sends nothing, and the task sent again
// repeats G-1's end.
// no message carries, and the task sent again goes behind the sentence of a task sent again alone,
// which fails every row at its first message.
func TestATaskSentAgainTellsTheEarlierEndWhoseTellingItsTakeBackUndid(t *testing.T) {
	t.Parallel()
	const oomDetail = "the pod's roles container was OOMKilled"
	type then int
	const (
		laterDeath then = iota
		endFromOutside
		nothing
	)
	// sends compares the messages after a false death with the messages from the same steps
	// without it. The task id identifies the copy notice when the resumed session has both copies.
	sends := func(t *testing.T, inTurn, errored bool, next then, falseDeath bool) (EndedWork, []string, string, string, string) {
		t.Helper()
		h := newHarness(t)
		if inTurn {
			h.reach(StateWorking)
			h.reportActivity("subagent")
		} else {
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: owedTask})
		}
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
			Detail: oomDetail, OutOfMemory: true, Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 8 << 30}}})
		earlier := h.claim().EndedWork
		if h.m.View().WakeWaiting != nil {
			h.advanceToTurn(h.m)
		}
		h.relaunched()
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		if p, e := h.pending(), h.claim().EndedWork; p.Interrupted != inTurn || p.OutOfMemory != inTurn || p.ConfirmedAt.IsZero() ||
			e.Tells() || e.ToldBy != p.ID || e.TaskTurn != inTurn {
			t.Fatalf("premise: G's turn holds the task %+v under the record %+v, want it confirmed, G-1's record told by it", p, e)
		}
		h.restart()
		sent, ran := len(h.prompts()), h.pending().ID
		var falseCause string
		if falseDeath {
			falseCause = landsAFalseDeath(t, h, ran)
			for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
				if e := c.EndedWork; e.Cause != earlier.Cause || e.Generation != earlier.Generation || !e.Tells() {
					t.Errorf("%s holds the record %+v after the read, want G-1's, put back untold", whose, e)
				}
			}
		}
		if errored {
			h.must(StreamAnswered{Claim: h.token, Model: "anthropic/claude", StopReason: stopReasonError, Generation: h.generation()})
		}
		h.must(StreamTurnEnd{Claim: h.token})
		if h.armed(TimerPromptRetry) {
			h.advance(promptRetryFirst)
		}
		var note string
		if p := h.claim().Pending; p != nil {
			note = p.ProviderErrorNote
		}
		switch next {
		case laterDeath:
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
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
		for _, p := range h.prompts()[sent:] {
			got = append(got, p.Message)
		}
		return earlier, got, note, falseCause, ran
	}
	for _, row := range []struct {
		name    string
		inTurn  bool
		errored bool
		next    then
	}{
		{"G-1's death in its task's turn, G's turn ending on the provider's failure, a later death", true, true, laterDeath},
		{"G-1's death in its task's turn, G's turn ending on the provider's failure, an end from outside the pod", true, true, endFromOutside},
		{"G-1's death in its task's turn, G's turn ending clean, an end from outside the pod", true, false, endFromOutside},
		{"G-1's death in ready, G's turn ending on the provider's failure", false, true, nothing},
		{"G-1's death in ready, G's turn ending clean", false, false, nothing},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, want, note, _, _ := sends(t, row.inTurn, row.errored, row.next, false)
			earlier, got, _, falseCause, id := sends(t, row.inTurn, row.errored, row.next, true)
			// The run with no false death, less the note of the provider error of the turn the
			if note != "" {
				for i := range want {
					want[i] = strings.Replace(want[i], note+"\n\n", "", 1)
				}
			}
			// said is what each message says in place of the false death's sentence: G-1's end,
			// the task G-1 took back or of a task it did not; and, in the next process's message
			// after a later death, that death's end, as the run with no false death tells it.
			g1 := relaunchSentence(earlier.inFrontOf(Delivery{Interrupted: row.inTurn}), true) + "\n\n"
			if row.inTurn {
				g1 += outOfMemoryNote(earlier)
			}
			said := []string{g1 + sentAgainTask}
			switch row.next {
			case laterDeath:
				if len(want) != 2 {
					t.Fatalf("premise: with no false death the role was sent %q, want the retry and the next process's message", want)
				}
				said = append(said, strings.TrimSuffix(want[1], owedTask))
			case endFromOutside:
				said = append(said, g1+copyTask(id))
			}
			falseEnd := interruptedTask(falseCause)
			main := make([]string, len(said))
			wantGot := make([]string, len(said))
			for i := range said {
				main[i] = falseEnd + owedTask
				wantGot[i] = strings.Replace(main[i], falseEnd, said[i], 1)
			}
			t.Logf("the role was sent\n%q\nmain sends\n%q", got, main)
			if !slices.Equal(got, wantGot) {
				t.Fatalf("after the false death and the read the role was sent\n%q\nwant main's text with the false death's sentence replaced by G-1's end, the later death's in the next process's, and the sentence of a task sent again in the first\n%q\nmain sends\n%q",
					got, wantGot, main)
			}
			if !row.errored {
				if len(want) != 0 {
					t.Fatalf("premise: with no false death the role was sent %q after a clean turn's end, want nothing", want)
				}
				return
			}
			withoutResendNotices := make([]string, len(got))
			for i, p := range got {
				withoutResendNotices[i] = strings.Replace(p, sentAgainTask, "", 1)
			}
			if row.next == endFromOutside {
				withoutResendNotices[1] = strings.Replace(withoutResendNotices[1], copyTask(id), "", 1)
			}
			if !slices.Equal(withoutResendNotices, want) {
				t.Fatalf("after the false death and the read the role was sent, less the resend and copy notices,\n%q\nwant what the same steps send with no false death, less the provider-error note of the replaced turn\n%q",
					withoutResendNotices, want)
			}
		})
	}
}

func TestADeathThatStandsTellsNothingOfTheToldRecordItKeeps(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, olderToldClaim())
	h.reach(StateWorking)
	from := len(h.prompts())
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
	h.take()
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
	sent := h.prompts()[from:]
	if len(sent) != 2 {
		t.Fatalf("the claim was sent %q after the first death, want its task at each relaunch's ready", sent)
	}
	for i, cause := range []string{first.Cause, later.Cause} {
		if p := sent[i].Message; !strings.HasPrefix(p, "Your previous turn on this task was interrupted. Your process ended because "+cause+". ") ||
			strings.Contains(p, olderCause) || strings.Count(p, "interrupted") != 1 {
			t.Fatalf("relaunch %d was sent %q, want the task behind the sentence of %q alone, naming nothing of %q", i+1, p, cause, olderCause)
		}
	}
}

// recorded memory limit. The relaunch G is published the task behind that record's sentence.
// Before the telling is certain, G is wrongly judged dead with a turn cut off, so that death's
// record joins the earlier one (joined), which it keeps whole (EndedWork.Earlier), in the claim, in
// the store and in a copy of the claim handed out of the machine (copyClaim). Either its relaunch
// is refused and a read finds G running, or its relaunch still waits for its turn in the wake
// pacing and the sweep's report finds G running, which drops that relaunch (judge,
// dropOutlivedRelaunch); each on the daemon that judged the death or after a restart, whose boot's
// replay parks the waiting relaunch again. The read or the report puts the earlier record back,
// untold, and the death goes with all it added (reportedProcess).
// In the first row the turn is the agent's own, in which it has not taken the task's card, so the
// death took nothing back and the ready's publication stands: nothing publishes the task again,
// and that message tells G-1's end in its own words as the end that interrupted the task's turn,
// with the note of the pod's memory, the marks G-1's take-back left on the task. The false death's
// record cleared what this daemon knew that message carried (recordEnd, Machine.carried), so its
// take tells nothing, and the next task tells G-1's end again: told twice, never not at all. In the
// other rows the turn is the task's own, whose take of the message that carried the sentence the
// death takes back with the task (interrupted), naming the id it gives the task
// (EndedWork.TookBack). The read restores the task's earlier interruption and memory marks, so the
// task published again reads as the first row's message, with the sent-again sentence after the
// memory guidance: published at the sweep's report, which finds G in its turn, or at that turn's
// end after a read. The take of that message tells the record, and the next task goes as its text
// alone.
//
// Marking the joined record told whole fails every row: no message carries G-1's record. Reading a
// joined record's take-back by its turn and the task's marks fails the first row: a task the false
// death never took back gets the sent-again sentence. Skipping the restoration of the earlier marks
// fails the task-turn rows: the message loses its task-specific interruption and memory guidance.
// Restoring the memory mark from the death kind instead of the task fails the rows with no
// recorded memory limit. judge leaving the waiting relaunch as it stood fails every row whose
// relaunch waits: the claim still holds it.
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
	const afterEarlierEnd = interrupted + memory + ". " + cut + instruction + outOfMemoryGuidance
	taskTurn := func(h *harness) {
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
	}
	for _, row := range []struct {
		name     string
		turn     func(h *harness)
		noLimit  bool
		tookBack bool
		want     string
	}{
		{name: "a turn of the agent's own, which has not taken the task's card",
			turn: func(h *harness) { h.must(StreamTurnStart{Claim: h.token}) },
			want: afterEarlierEnd + owedTask},
		{name: "the task's own turn, which took its card", tookBack: true,
			turn: taskTurn,
			want: afterEarlierEnd + sentAgainTask + owedTask},
		{name: "the task's own turn after an OOM kill with no recorded limit", tookBack: true, noLimit: true,
			turn: taskTurn,
			want: interrupted + noLimit + ". " + cut + instruction + outOfMemoryTask + sentAgainTask + owedTask},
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
				sent := len(h.prompts())
				h.relaunched()
				ready := h.wantPrompts(sent + 1)[sent]
				row.turn(h)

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
					if e := c.EndedWork; !e.Died || e.Generation != c.Generation || !e.Turn || !e.Tells() || e.Earlier == nil ||
						!reflect.DeepEqual(*e.Earlier, earlier) || (e.TookBack == c.Pending.ID) != row.tookBack ||
						e.TookBackEarlierTask != row.tookBack || e.TookBackEarlierOutOfMemory != row.tookBack {
						t.Fatalf("%s holds the record %+v over the task %+v after the false death, want it joined over G-1's, which it keeps whole, naming the task where it took it back",
							whose, e, *c.Pending)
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
				sent = len(h.prompts())
				if v.waits {
					// G is still in its turn, so the sweep's question of a restored claim finds it
					// streaming, and the working claim is published the task it owes.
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
				got := ready
				if row.tookBack {
					got = h.wantPrompts(sent + 1)[sent]
				} else {
					h.wantPrompts(sent)
				}
				if got.Message != row.want {
					t.Fatalf("after the read the message of the task that stands for G is\n%q\nwant\n%q", got.Message, row.want)
				}
				for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
					want := earlier
					if row.tookBack {
						want.SentAgain = got.DeliveryID
					}
					if !reflect.DeepEqual(c.EndedWork, want) {
						t.Fatalf("%s holds the record %+v after the read, want G-1's put back, untold: %+v", whose, c.EndedWork, want)
					}
					if p := c.Pending; p == nil || !p.Interrupted || !p.OutOfMemory {
						t.Fatalf("%s holds task %+v, want G-1's interruption and memory marks", whose, p)
					}
				}

				h.must(StreamTurnStart{Claim: h.token})
				h.take()
				e := h.claim().EndedWork
				if row.tookBack && (e.Tells() || e.ToldBy != got.DeliveryID) {
					t.Fatalf("the take of the task's message left the record %+v, want it told by %s", e, got.DeliveryID)
				}
				if !row.tookBack && !e.Tells() {
					t.Fatalf("the take of the message published before the false death left the record %+v told, want it untold: that death's record cleared what this daemon knew the message carried", e)
				}
				sent = len(h.prompts())
				h.must(StreamTurnEnd{Claim: h.token})
				h.must(RequestDeliver{Claim: h.token, Task: next})
				want := next
				if !row.tookBack {
					want = relaunchSentence(h.claim().EndedWork.inFrontOf(h.pending()), true) + "\n\n" + next
				}
				if again := h.wantPrompts(sent + 1)[sent].Message; again != want {
					t.Fatalf("G's next task went as %q, want %q", again, want)
				}
			})
		}
	}
}
