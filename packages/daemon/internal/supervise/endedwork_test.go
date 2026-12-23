package supervise

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const endedWorkLine = "supervise: the relaunch ended work the agent had running"

const (
	saysNoTurn             = "You were not in a turn then."
	saysTurnCut            = "The turn you were in was interrupted."
	saysTaskTurn           = "Your previous turn on this task was interrupted."
	saysSubagentStopped    = "Each subagent that you started stopped with that process."
	saysNoReport           = "The daemon has no report"
	saysTurnGoneUnreported = "So the subagents and background jobs of that turn are gone."
	saysEveryOtherGone     = "Every other subagent and background job that you started in that process is gone too."
	saysTurnGone           = "The subagents and background jobs of that turn are gone."
)

func (h *harness) reportActivity(kinds ...string) {
	h.t.Helper()
	report := ActivityReport{At: h.clock.Now(), Background: len(kinds) > 0, Kinds: kinds}
	if !h.store.reportActivity(h.token, h.generation(), report) {
		h.t.Fatalf("the store refused the report of launch %d", h.generation())
	}
}

func (h *harness) wantEnded(want EndedWork) {
	h.t.Helper()
	for where, got := range map[string]EndedWork{"the machine": h.claim().EndedWork, "the store": h.store.load(h.token).EndedWork} {
		if !reflect.DeepEqual(got, want) {
			h.t.Errorf("%s records the let-go's end as %+v, want %+v", where, got, want)
		}
	}
}

func (h *harness) wantNoEnded() {
	h.t.Helper()
	h.wantEnded(EndedWork{})
	if lines := h.records.of(endedWorkLine); len(lines) != 0 {
		h.t.Errorf("logged %d lines that the relaunch ended work, want none", len(lines))
	}
}

func (h *harness) wantEndedLine(cause string) {
	h.t.Helper()
	lines := h.records.of(endedWorkLine)
	if len(lines) != 1 {
		h.t.Fatalf("logged %d lines that the relaunch ended work, want one", len(lines))
	}
	if lines[0].level != slog.LevelWarn {
		h.t.Errorf("the line is %s, want WARN", lines[0].level)
	}
	if got, ok := lines[0].attr("cause"); !ok || got.String() != cause {
		h.t.Errorf("the line names the cause %q, want %q", got, cause)
	}
	for _, key := range []string{"turn", "kinds", "delivery"} {
		if _, ok := lines[0].attr(key); !ok {
			h.t.Errorf("the line names no %s", key)
		}
	}
}

func TestARelaunchRecordsAPromptRetirement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.reportActivity("subagent")
	h.must(RequestDeliver{Claim: h.token, Task: "the task"})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)
	retired, at := h.generation(), h.clock.Now().Add(testRPC)

	h.advance(testRPC)

	h.wantCalls("Suspend", 1)
	h.wantCalls("Resume", 1)
	h.wantState(StateLaunching)
	h.wantEnded(EndedWork{At: at, Cause: endRetired, Generation: retired,
		Background: true, Kinds: []string{"subagent"}, Reported: true})
	h.wantEndedLine(endRetired)
	if _, held, _ := h.store.ClaimActivity(h.ctx, h.token, h.generation()); held {
		t.Error("the relaunched launch reads a report, want the launch's write to have cleared the retired process's")
	}
}

func TestARelaunchRecordsAStalePluginRelaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		relaunch func(h *harness)
	}{
		{name: "the stale-plugin lane's relaunch", relaunch: func(h *harness) {
			h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
		}},
		{name: "the stale registration", relaunch: func(h *harness) {
			h.m.deps.PluginRelaunchable = true
			err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
				SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: 24})
			if err == nil {
				h.t.Fatal("the stale registration was accepted, want it refused for the relaunch")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			h.reportActivity("subagent", "async-job")
			h.m.deps.PluginContract = 25
			stale, at := h.generation(), h.clock.Now()

			tc.relaunch(h)

			h.wantState(StateLaunching)
			h.wantCalls("Resume", 1)
			h.wantEnded(EndedWork{At: at, Cause: endStalePlugin, Generation: stale,
				Background: true, Kinds: []string{"subagent", "async-job"}, Reported: true})
			h.wantEndedLine(endStalePlugin)
		})
	}
}

func TestARelaunchRecordsADeath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.reportActivity("subagent")
	died, at := h.generation(), h.clock.Now()
	observation := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: at,
		Detail: "pod legion-legion-209 (uid 8a1f) ended: OOMKilled"}

	h.must(RuntimeObservation{Observation: observation})

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	cause := endDied(observation)
	h.wantEnded(EndedWork{At: at, Cause: cause, Died: true, Generation: died, Turn: true, TaskTurn: true,
		Background: true, Kinds: []string{"subagent"}, Reported: true})
	h.wantEndedLine(cause)
}

func TestARelaunchRecordsADisplacement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.reportActivity("claude-background-task")
	displaced, at := h.generation(), h.clock.Now()

	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: at,
		Displaced: true, Detail: "the daemon replaced the pod to launch another role"}})

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	h.wantEnded(EndedWork{At: at, Cause: endDisplaced, Displaced: true, Generation: displaced, Turn: true, TaskTurn: true,
		Background: true, Kinds: []string{"claude-background-task"}, Reported: true})
	h.wantEndedLine(endDisplaced)
}

func TestARelaunchRecordsARepoint(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.reportActivity("async-job")
	repointed, at := h.generation(), h.clock.Now()

	h.observe(runtime.StaleAddress)

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	if p := h.pending(); !p.Interrupted || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the task after the repoint is %+v, want it taken back from the turn", p)
	}
	h.wantEnded(EndedWork{At: at, Cause: endRepointed, Generation: repointed, Turn: true, TaskTurn: true,
		Background: true, Kinds: []string{"async-job"}, Reported: true})
	h.wantEndedLine(endRepointed)
}

func TestARelaunchRecordsTheStallBackstop(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	last := stalledFor(h)
	h.reportActivity("subagent")
	stalled, at := h.generation(), h.clock.Now()

	h.must(h.backstop(last))

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	cause := endStalled(backstopBound, true)
	h.wantEnded(EndedWork{At: at, Cause: cause, Generation: stalled, Turn: true, TaskTurn: true,
		Background: true, Kinds: []string{"subagent"}, Reported: true})
	h.wantEndedLine(cause)
}

func TestARelaunchRecordsAtAParkedWakesTurn(t *testing.T) {
	t.Parallel()
	t.Run("the stale-plugin lane's refresh", func(t *testing.T) {
		h, waiting := refreshParkedIdle(t)
		if got := h.store.load(h.token).EndedWork; got.Cause != "" {
			t.Fatalf("the park recorded %+v, want nothing before the turn lets the process go", got)
		}
		h.reportActivity("subagent")
		parked := h.generation()

		h.advance(waiting.At.Sub(h.clock.Now()))

		h.wantState(StateLaunching)
		h.wantEnded(EndedWork{At: waiting.At, Cause: endStalePlugin, Generation: parked,
			Background: true, Kinds: []string{"subagent"}, Reported: true})
		h.wantEndedLine(endStalePlugin)
	})

	t.Run("a repoint whose process began its task's turn in the wait", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
		sent := h.pending().ID
		h.observe(runtime.StaleAddress)
		waiting := h.wantWaitingWake(WakeLaunch)
		if got := h.store.load(h.token).EndedWork; got.Cause != "" {
			t.Fatalf("the park recorded %+v, want nothing before the turn lets the process go", got)
		}
		h.must(StreamTurnStart{Claim: h.token, DeliveryID: sent})
		h.reportActivity("async-job")
		parked := h.generation()

		h.advance(waiting.At.Sub(h.clock.Now()))

		h.wantState(StateLaunching)
		h.wantEnded(EndedWork{At: waiting.At, Cause: endRepointed, Generation: parked, Turn: true, TaskTurn: true,
			Background: true, Kinds: []string{"async-job"}, Reported: true})
		h.wantEndedLine(endRepointed)
	})
}

func TestARelaunchRecordsTheRegistrationDeadline(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.connect()
	h.register()
	h.reportActivity("async-job")
	retired, at := h.generation(), h.clock.Now().Add(deadline)

	h.advance(deadline)

	h.wantCalls("Suspend", 1)
	h.wantState(StateLaunching)
	cause := "its agent registered and never said it was ready, so the daemon retired it"
	h.wantEnded(EndedWork{At: at, Cause: cause, Generation: retired,
		Background: true, Kinds: []string{"async-job"}, Reported: true})
	h.wantEndedLine(cause)
	because := "Your previous process ended because " + cause + ". " + saysNoTurn
	if got := RelaunchSentence(h.claim().EndedWork); !strings.HasPrefix(got, because) {
		t.Errorf("the relaunch is told %q, want it to begin %q", got, because)
	}
}

func TestARelaunchRecordsASuspension(t *testing.T) {
	t.Parallel()
	t.Run("the held suspension's deadline stops the turn", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateWorking)
		h.reportActivity("subagent")
		if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("suspend mid-turn = %v, want ErrSuspendHeld", err)
		}
		stopped, at := h.generation(), h.clock.Now().Add(testStop)

		h.advance(testStop)

		h.wantState(StateSuspended)
		cause := endSuspended(SuspendedByOperator)
		h.wantEnded(EndedWork{At: at, Cause: cause, Generation: stopped, Turn: true, TaskTurn: true,
			Background: true, Kinds: []string{"subagent"}, Reported: true})
		h.wantEndedLine(cause)
	})

	t.Run("the idle pod's release", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.reportActivity("async-job")
		released, at := h.generation(), h.clock.Now()

		h.must(RequestSuspend{Claim: h.token, Reason: "the issue's pod is released", By: SuspendedByReleased})

		h.wantState(StateSuspended)
		cause := endSuspended(SuspendedByReleased)
		h.wantEnded(EndedWork{At: at, Cause: cause, Generation: released,
			Background: true, Kinds: []string{"async-job"}, Reported: true})
		h.wantEndedLine(cause)
	})
}

func TestARelaunchRecordsADeathASuspensionLandsOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		died bool
		gone func(h *harness) runtime.Observation
	}{
		{name: "the recovery's read is the first to find the process gone", gone: func(h *harness) runtime.Observation {
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
				h.t.Fatalf("the read of the claim's process answered %q, want %q", got, ProcessGone)
			}
			return runtime.Observation{Kind: runtime.Gone}
		}},
		{name: "the death the sweep judged could not take its task back", died: true, gone: func(h *harness) runtime.Observation {
			observation := runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}
			h.store.fail("PutDelivery", errBoom)
			if err := h.handle(RuntimeObservation{Observation: observation}); err == nil {
				h.t.Fatal("the death was judged whole, want the take-back the store would not write")
			}
			h.store.fail("PutDelivery", nil)
			return observation
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateWorking)
			h.reportActivity("subagent")
			dead, at := h.generation(), h.clock.Now()
			observation := tc.gone(h)

			h.must(RequestSuspend{Claim: h.token, Reason: "a fresh session was asked for", By: SuspendedByOperator, NeverHold: true})

			h.wantState(StateSuspended)
			cause := endDied(observation)
			h.wantEnded(EndedWork{At: at, Cause: cause, Died: tc.died, Generation: dead, Turn: true, TaskTurn: true,
				Background: true, Kinds: []string{"subagent"}, Reported: true})
			h.wantEndedLine(cause)
		})
	}
}

func TestARelaunchRecordsAFailure(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	h.reportActivity("async-job")
	failed, at := h.generation(), h.clock.Now()

	h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})

	h.wantState(StateFailed)
	cause := endFailed(h.claim().Failure)
	h.wantEnded(EndedWork{At: at, Cause: cause, Generation: failed,
		Background: true, Kinds: []string{"async-job"}, Reported: true})
	h.wantEndedLine(cause)
}

func TestARelaunchRecordsAndDoesNotWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.reportActivity("subagent")
	h.store.fail("ClaimActivity", errBoom)
	died, at := h.generation(), h.clock.Now()

	h.observe(runtime.Gone)

	h.wantCalls("Resume", 1)
	h.wantState(StateLaunching)
	h.wantEnded(EndedWork{At: at, Cause: endDied(runtime.Observation{Kind: runtime.Gone}), Died: true, Generation: died,
		Turn: true, TaskTurn: true})
}

func TestARelaunchRecordsNoReportOfAnEarlierLaunch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.reportActivity()
	first := h.generation()
	h.observe(runtime.Gone)
	h.wantNoEnded()

	h.advance(time.Minute)
	if h.store.reportActivity(h.token, first, ActivityReport{At: h.clock.Now(), Background: true, Kinds: []string{"subagent"}}) {
		t.Fatal("the dead process's late report was written over the relaunched launch")
	}
	h.relaunched()
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	second, at := h.generation(), h.clock.Now()
	if second == first {
		t.Fatalf("the relaunch kept launch %d, want a new one", first)
	}

	h.observe(runtime.Gone)

	h.wantEnded(EndedWork{At: at, Cause: endDied(runtime.Observation{Kind: runtime.Gone}), Died: true, Generation: second, Turn: true, TaskTurn: true})
}

func TestARelaunchRecordsAProcessWithNoReportAsUnknown(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	died, at := h.generation(), h.clock.Now()

	h.observe(runtime.Gone)

	cause := endDied(runtime.Observation{Kind: runtime.Gone})
	h.wantEnded(EndedWork{At: at, Cause: cause, Died: true, Generation: died})
	h.wantEndedLine(cause)
}

func TestARelaunchRecordsAReportOlderThanTheCutTurnAsNoReport(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		before        bool
		kinds         []string
		reported      bool
		says, saysNot []string
	}{
		{name: "a report before the turn began said nothing runs", before: true,
			says: []string{saysNoReport, saysTurnGoneUnreported, saysEveryOtherGone}, saysNot: []string{"stopped with that process", saysTurnGone}},
		{name: "a report before the turn began named a subagent", before: true, kinds: []string{"subagent"},
			says: []string{saysSubagentStopped, saysNoReport, saysTurnGoneUnreported}, saysNot: []string{saysEveryOtherGone, saysTurnGone}},
		{name: "a report after the turn began said nothing runs", reported: true,
			says: []string{saysTurnGone}, saysNot: []string{saysNoReport, saysTurnGoneUnreported, saysEveryOtherGone, "stopped with that process"}},
		{name: "a report after the turn began named a subagent", kinds: []string{"subagent"}, reported: true,
			says: []string{saysSubagentStopped, saysTurnGone}, saysNot: []string{saysNoReport, saysTurnGoneUnreported, saysEveryOtherGone}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			if row.before {
				h.reportActivity(row.kinds...)
				h.advance(time.Second)
			}
			h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
			h.must(StreamTurnStart{Claim: h.token})
			if !row.before {
				h.advance(time.Second)
				h.reportActivity(row.kinds...)
			}
			died, at := h.generation(), h.clock.Now()

			h.observe(runtime.Gone)

			h.wantState(StateLaunching)
			h.wantEnded(EndedWork{At: at, Cause: endDied(runtime.Observation{Kind: runtime.Gone}), Died: true,
				Generation: died, Turn: true, TaskTurn: true, Background: len(row.kinds) > 0, Kinds: row.kinds,
				Reported: row.reported})
			p := h.pending()
			if !p.Interrupted {
				t.Fatalf("the task after the death is %+v, want it taken back from the turn", p)
			}
			message, _ := p.message(h.claim(), false)
			wantSays(t, message, row.says...)
			wantSaysNot(t, message, row.saysNot...)
		})
	}
}

func TestARelaunchRecordsTheWorkAnOlderReportSawOfAProcessThatDiesIdle(t *testing.T) {
	t.Parallel()
	const (
		saysNoLastTurnReport = "The daemon has no report of the background work of your last turn."
		saysEveryOneGone     = "So every subagent and background job that you started in that process is gone."
	)
	for _, row := range []struct {
		name          string
		before        bool
		kinds         []string
		reported      bool
		says, saysNot []string
	}{
		{name: "a report before the last turn began named a subagent", before: true, kinds: []string{"subagent"},
			says:    []string{saysSubagentStopped, saysNoLastTurnReport, saysEveryOneGone},
			saysNot: []string{"Your tool calls in flight", saysTurnGoneUnreported}},
		{name: "a report before the last turn began said nothing runs", before: true,
			says:    []string{saysNoTurn, saysNoLastTurnReport, saysEveryOneGone},
			saysNot: []string{"stopped with that process", "Your tool calls in flight", saysTurnGoneUnreported}},
		{name: "a report after the last turn began named a subagent", kinds: []string{"subagent"}, reported: true,
			says:    []string{saysSubagentStopped, saysNoTurn},
			saysNot: []string{saysNoReport, saysEveryOneGone}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			if row.before {
				h.reportActivity(row.kinds...)
				h.advance(time.Second)
			}
			h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
			h.must(StreamTurnStart{Claim: h.token})
			if !row.before {
				h.advance(time.Second)
				h.reportActivity(row.kinds...)
			}
			h.advance(time.Second)
			h.must(StreamTurnEnd{Claim: h.token})
			h.wantState(StateIdle)
			died, at := h.generation(), h.clock.Now()

			h.observe(runtime.Gone)

			h.wantEnded(EndedWork{At: at, Cause: endDied(runtime.Observation{Kind: runtime.Gone}), Died: true,
				Generation: died, Background: len(row.kinds) > 0, Kinds: row.kinds, Reported: row.reported})
			ended := h.claim().EndedWork
			sentence := RelaunchSentence(ended)
			wantSays(t, sentence, row.says...)
			wantSaysNot(t, sentence, row.saysNot...)
		})
	}
}

func TestARelaunchRecordsAReportOlderThanABusyAnswersTurnAsNoReport(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		before        bool
		kinds         []string
		reported      bool
		says, saysNot []string
	}{
		{name: "a report before the busy answer said nothing runs", before: true,
			says: []string{saysNoReport, saysTurnGoneUnreported, saysEveryOtherGone}, saysNot: []string{"stopped with that process", saysTurnGone}},
		{name: "a report before the busy answer named a subagent", before: true, kinds: []string{"subagent"},
			says: []string{saysSubagentStopped, saysNoReport, saysTurnGoneUnreported}, saysNot: []string{saysEveryOtherGone, saysTurnGone}},
		{name: "a report after the busy answer said nothing runs", reported: true,
			says: []string{saysTurnGone}, saysNot: []string{saysNoReport, saysTurnGoneUnreported, saysEveryOtherGone, "stopped with that process"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			if row.before {
				h.reportActivity(row.kinds...)
				h.advance(time.Second)
			}
			h.conn.FailPrompt(busyRefusal())
			h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
			h.wantState(StateWorking)
			answered := h.clock.Now()
			for where, start := range map[string]time.Time{"the machine": h.claim().LastTurnStart, "the store": h.store.load(h.token).LastTurnStart} {
				if !start.Equal(answered) {
					t.Errorf("%s dates the turn the busy answer recorded from %v, want the answer's %v", where, start, answered)
				}
			}
			if !row.before {
				h.advance(time.Second)
				h.reportActivity(row.kinds...)
			}
			died, at := h.generation(), h.clock.Now()

			h.observe(runtime.Gone)

			h.wantState(StateLaunching)
			h.wantEnded(EndedWork{At: at, Cause: endDied(runtime.Observation{Kind: runtime.Gone}), Died: true,
				Generation: died, Turn: true, Background: len(row.kinds) > 0, Kinds: row.kinds, Reported: row.reported})
			p := h.pending()
			if p.Interrupted || !p.ConfirmedAt.IsZero() {
				t.Fatalf("the task after the death is %+v, want the one the busy answer left waiting, in no turn", p)
			}
			message, _ := p.message(h.claim(), false)
			wantSays(t, message, row.says...)
			wantSaysNot(t, message, row.saysNot...)
		})
	}
}

func TestARelaunchRecordsAReportOlderThanATurnTheAgentSaysItIsInAsNoReport(t *testing.T) {
	t.Parallel()
	for _, through := range []struct {
		name  string
		drops bool
	}{
		{name: "the answer confirms the task an earlier daemon sent"},
		{name: "the answer follows the drop of that task", drops: true},
	} {
		for _, row := range []struct {
			name          string
			before        bool
			says, saysNot []string
		}{
			{name: "a report before the answer said nothing runs", before: true,
				says: []string{saysNoReport, saysTurnGoneUnreported, saysEveryOtherGone}, saysNot: []string{saysTurnGone}},
			{name: "a report after the answer said nothing runs",
				says: []string{saysTurnGone}, saysNot: []string{saysNoReport, saysTurnGoneUnreported, saysEveryOtherGone}},
		} {
			t.Run(through.name+": "+row.name, func(t *testing.T) {
				h := newBareHarness(t)
				holds := true
				h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return holds, nil }
				if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
					t.Fatal(err)
				}
				h.start(queuedClaim())
				h.reach(StateIdle)
				h.advance(time.Second)
				if row.before {
					h.reportActivity()
					h.advance(time.Second)
				}
				h.must(RequestDeliver{Claim: h.token, Task: "the next task", Phase: phase.Implementing})
				h.wantPrompts(2)

				h.restart()
				if _, askFirst := h.marks(); !askFirst {
					t.Fatal("the restored claim has nothing to ask its agent; this test needs the question a restart leaves open")
				}
				holds = !through.drops
				h.conn.SetStreaming(true)
				h.advance(time.Second)
				h.connect()

				h.wantState(StateWorking)
				h.wantPrompts(2)
				answered := h.clock.Now()
				for where, start := range map[string]time.Time{"the machine": h.claim().LastTurnStart, "the store": h.store.load(h.token).LastTurnStart} {
					if !start.Equal(answered) {
						t.Errorf("%s dates the turn the agent says it is in from %v, want the answer's %v", where, start, answered)
					}
				}
				if p := h.claim().Pending; through.drops != (p == nil) || (p != nil && p.ConfirmedAt.IsZero()) {
					t.Fatalf("after the answer the claim holds %+v, want the task dropped = %v, else confirmed", p, through.drops)
				}
				if !row.before {
					h.advance(time.Second)
					h.reportActivity()
				}
				died, at := h.generation(), h.clock.Now()

				h.observe(runtime.Gone)

				h.wantState(StateLaunching)
				h.wantEnded(EndedWork{At: at, Cause: endDied(runtime.Observation{Kind: runtime.Gone}), Died: true,
					Generation: died, Turn: true, TaskTurn: !through.drops, Reported: !row.before})
				sentence := RelaunchSentence(h.claim().EndedWork)
				if !through.drops {
					p := h.pending()
					if !p.Interrupted {
						t.Fatalf("the task after the death is %+v, want it taken back from the turn", p)
					}
					sentence, _ = p.message(h.claim(), false)
				}
				wantSays(t, sentence, row.says...)
				wantSaysNot(t, sentence, row.saysNot...)
			})
		}
	}
}

func TestARelaunchRecordsNothingWhenNothingRan(t *testing.T) {
	t.Parallel()
	t.Run("a turn ran and its report says nothing runs", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.reportActivity()

		h.must(RequestSuspend{Claim: h.token, Reason: "the issue's pod is released", By: SuspendedByReleased})

		h.wantState(StateSuspended)
		h.wantNoEnded()
	})

	t.Run("no turn ran and nothing was reported", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)

		h.observe(runtime.Gone)

		h.wantState(StateLaunching)
		h.wantNoEnded()
	})
}

func TestARelaunchRecordsTheUnionWithAnUntoldRecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.reportActivity("subagent")
	h.observe(runtime.Gone)
	if !h.claim().EndedWork.Tells() {
		t.Fatalf("the death recorded %+v, want a record still to tell", h.claim().EndedWork)
	}
	h.relaunched()
	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("the task after the relaunch is %+v, want it sent and not yet in a turn", p)
	}
	h.reportActivity("async-job")
	h.m.deps.PluginContract = 25
	stale, at := h.generation(), h.clock.Now()

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.wantEnded(EndedWork{At: at, Cause: endStalePlugin, Generation: stale, Turn: true, TaskTurn: true,
		Background: true, Kinds: []string{"subagent", "async-job"}, Reported: true})
}

func compactingIdle(t *testing.T) (h *harness, release func(), compacted chan error) {
	t.Helper()
	h = newHarness(t)
	h.reach(StateIdle)
	h.reportActivity("subagent")
	release, compacted = h.compactHeld()
	return h, release, compacted
}

func (h *harness) compactHeld() (release func(), compacted chan error) {
	h.t.Helper()
	release = h.conn.HoldCompact()
	compacted = make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(h.t, h)
	return release, compacted
}

func (h *harness) wantRelaunchTold(says string) string {
	h.t.Helper()
	sent := len(h.prompts())
	h.relaunched()
	testwait.Returns(h.t, "the machine's decisions in flight to end", h.m.Wait)
	told := h.wantPrompts(sent + 1)[sent]
	if !relaunchTask(told.DeliveryID) || !strings.Contains(told.Message, says) {
		h.t.Errorf("the relaunched claim was sent %+v, want the daemon's own delivery of its record saying %q", told, says)
	}
	return told.Message
}

func TestARelaunchRecordsNoTurnForAProcessLostDuringACompaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		lose      func(h *harness)
		cause     string
		died      bool
		displaced bool
	}{
		{name: "a death", lose: func(h *harness) { h.observe(runtime.Gone) },
			cause: endDied(runtime.Observation{Kind: runtime.Gone}), died: true},
		{name: "a displacement", lose: func(h *harness) { h.observeDisplaced(runtime.Gone) }, cause: endDisplaced, displaced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, release, compacted := compactingIdle(t)
			lost, at := h.generation(), h.clock.Now()

			tc.lose(h)

			h.wantState(StateLaunching)
			h.wantEnded(EndedWork{At: at, Cause: tc.cause, Died: tc.died, Displaced: tc.displaced, Generation: lost,
				Background: true, Kinds: []string{"subagent"}, Reported: true})
			h.wantEndedLine(tc.cause)
			release()
			if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
				t.Fatalf("the compaction whose process was lost answered %v, want ErrCompactProcessGone", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			h.wantRelaunchTold(saysNoTurn)
		})
	}
}

func TestARelaunchRecordsTheTurnStartedUnderACompaction(t *testing.T) {
	t.Parallel()
	h, release, compacted := compactingIdle(t)
	h.must(StreamTurnStart{Claim: h.token})
	died, at := h.generation(), h.clock.Now()

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	cause := endDied(runtime.Observation{Kind: runtime.Gone})
	h.wantEnded(EndedWork{At: at, Cause: cause, Died: true, Generation: died, Turn: true,
		Background: true, Kinds: []string{"subagent"}, Reported: true})
	h.wantEndedLine(cause)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("the compaction whose process died answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantRelaunchTold(saysTurnCut)
}

func TestARelaunchRecordsNoTurnForASuspensionDuringACompaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		land   func(h *harness, release func())
		answer error
	}{
		{name: "at the hold's deadline", land: func(h *harness, release func()) {
			h.advance(testStop)
			release()
		}, answer: ErrCompactProcessGone},
		{name: "at the compaction's end", land: func(_ *harness, release func()) { release() }, answer: ErrCompactSuspended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, release, compacted := compactingIdle(t)
			held := RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator is draining the daemon"}
			if err := h.handle(held); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("the suspension answered %v, want it held for the compaction's end", err)
			}
			stopped := h.generation()

			tc.land(h, release)

			if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, tc.answer) {
				t.Fatalf("the compaction answered %v, want %v", err, tc.answer)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			h.wantState(StateSuspended)
			cause := endSuspended(SuspendedByOperator)
			h.wantEnded(EndedWork{At: h.clock.Now(), Cause: cause, Generation: stopped,
				Background: true, Kinds: []string{"subagent"}, Reported: true})
			h.wantEndedLine(cause)
			if got := RelaunchSentence(h.claim().EndedWork); !strings.Contains(got, saysNoTurn) {
				t.Errorf("the record is told as %q, want it to say %q", got, saysNoTurn)
			}
		})
	}
}

func TestARelaunchRecordsTheStallBackstopDuringACompaction(t *testing.T) {
	t.Parallel()
	h, release, compacted := compactingIdle(t)
	last := h.store.step(h.token).LastStep()
	if last.IsZero() {
		t.Fatal("the claim records no last step, want the start of the turn before the compaction")
	}
	h.advance(backstopBound + time.Minute)
	stalled, at := h.generation(), h.clock.Now()

	h.must(h.backstop(last))

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	cause := endStalled(backstopBound, false)
	h.wantEnded(EndedWork{At: at, Cause: cause, Generation: stalled,
		Background: true, Kinds: []string{"subagent"}, Reported: true})
	h.wantEndedLine(cause)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("the compaction whose process the backstop let go answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	told := h.wantRelaunchTold("Your previous process ended because " + cause + ". " + saysNoTurn)
	if strings.Contains(told, "its turn showed no progress") {
		t.Errorf("the relaunched claim was told %q, want no word of a turn that showed no progress", told)
	}
}

func TestARelaunchRecordsNoTurnAtAParkedWakesTurnAfterACompactionLostItsProcess(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	release, compacted := h.compactHeld()

	h.observe(runtime.Gone)
	waiting := h.wantWaitingWake(WakeLaunch)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("the compaction whose process died answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateWorking)
	h.wantNoEnded()

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateLaunching)
	h.wantNoEnded()
}

func TestARealDeathAfterAFalseDeathDuringACompactionRecordsWhetherATurnRan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		turn, before bool
		says         string
	}{
		{name: "a turn started before the running read", turn: true, before: true, says: saysTurnCut},
		{name: "a turn started after the running read", turn: true, says: saysTurnCut},
		{name: "no turn", says: saysNoTurn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateIdle)
			h.reportActivity("subagent")
			release, compacted := h.compactHeld()
			kept := h.locator()
			store := &unansweredCheckLaunchStore{memStore: h.store}
			h.m.deps.Store = store

			h.observe(runtime.Gone)
			waiting := h.wantWaitingWake(WakeLaunch)
			if e := h.claim().EndedWork; !e.Died || e.Turn || e.Generation != h.generation() {
				t.Fatalf("premise: the false death recorded %+v, want a death of launch %d that cut off no turn", e, h.generation())
			}
			store.failing = true
			h.advance(waiting.At.Sub(h.clock.Now()))
			store.failing = false
			if view := h.m.View(); view.State != StateWorking || view.Locator == nil || *view.Locator != kept || view.WakeWaiting != nil {
				t.Fatalf("premise: after the refused relaunch the claim is %s over %+v naming wake %+v, want it working over %+v naming none",
					view.State, view.Locator, view.WakeWaiting, kept)
			}
			if tc.turn && tc.before {
				h.must(StreamTurnStart{Claim: h.token})
			}
			readRunning(t, h)
			if c := h.claim(); c.State != StateWorking || c.Locator == nil || *c.Locator != kept || c.ProcessGone {
				t.Fatalf("premise: after the read the claim is %s over %+v with ProcessGone %v, want it working over the process the read found running, %+v",
					c.State, c.Locator, c.ProcessGone, kept)
			}
			if tc.turn && !tc.before {
				h.must(StreamTurnStart{Claim: h.token})
			}

			died := h.generation()
			h.observe(runtime.Gone)
			h.advanceToTurn(h.m)

			h.wantState(StateLaunching)
			for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
				if e := c.EndedWork; !e.Died || e.Generation != died || e.Turn != tc.turn {
					t.Errorf("%s records the real death as %+v, want the death of launch %d with Turn %t", whose, e, died, tc.turn)
				}
			}
			h.wantRelaunchTold(tc.says)
			release()
			if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
				t.Errorf("the compaction held through the real death answered %v, want ErrCompactProcessGone", err)
			}
		})
	}
}

func TestARelaunchRecordsNoTurnForAHoldThatLandsAtTheTurnsEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		land func(h *harness)
		turn bool
		says string
	}{
		{name: "at the turn's end", land: func(h *harness) { h.must(StreamTurnEnd{Claim: h.token}) }, says: saysNoTurn},
		{name: "at the hold's deadline, in the turn", land: func(h *harness) { h.advance(testStop) }, turn: true, says: saysTaskTurn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateWorking)
			h.reportActivity("subagent")
			held := RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator is draining the daemon"}
			if err := h.handle(held); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("the suspension answered %v, want it held for the turn's end", err)
			}
			stopped := h.generation()

			tc.land(h)

			h.wantState(StateSuspended)
			cause := endSuspended(SuspendedByOperator)
			h.wantEnded(EndedWork{At: h.clock.Now(), Cause: cause, Generation: stopped, Turn: tc.turn, TaskTurn: tc.turn,
				Background: true, Kinds: []string{"subagent"}, Reported: true})
			h.wantEndedLine(cause)
			sent := len(h.prompts())
			h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
			h.reach(StateReady)
			told := h.wantPrompts(sent + 1)[sent]
			if !strings.Contains(told.Message, tc.says) {
				t.Errorf("the resumed claim was sent %+v, want it to say %q", told, tc.says)
			}
			if !tc.turn && strings.Contains(told.Message, saysTaskTurn) {
				t.Errorf("the resumed claim was sent %+v, want no word of a turn of its task cut off", told)
			}
		})
	}
}

func idleWithItsResultToCome(t *testing.T, kinds ...string) (h *harness, task string) {
	t.Helper()
	h = newHarness(t)
	h.reach(StateIdle)
	h.turnEndsWithItsResultToCome(h.taskTheAgentTook())
	h.advance(time.Second)
	h.reportActivity(kinds...)
	return h, h.pending().Task
}

func TestARelaunchRecordsTheTaskTakenBackFromATurnWhoseResultWasStillToCome(t *testing.T) {
	t.Parallel()
	for _, report := range []struct {
		name          string
		kinds         []string
		says, saysNot []string
	}{
		{name: "its report names a subagent", kinds: []string{"subagent"}, says: []string{saysSubagentStopped}},
		{name: "its report says nothing runs", saysNot: []string{"stopped with that process"}},
	} {
		for _, tc := range []struct {
			name      string
			end       func(h *harness)
			cause     string
			died      bool
			displaced bool
		}{
			{name: "a death", end: func(h *harness) { h.observe(runtime.Gone) },
				cause: endDied(runtime.Observation{Kind: runtime.Gone}), died: true},
			{name: "a repoint", end: func(h *harness) { h.observe(runtime.StaleAddress) }, cause: endRepointed},
			{name: "a stale-plugin relaunch", end: func(h *harness) {
				h.deps.PluginContract, h.m.deps.PluginContract = 25, 25
				h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
			}, cause: endStalePlugin},
			{name: "a displacement", end: func(h *harness) { h.observeDisplaced(runtime.Gone) }, cause: endDisplaced, displaced: true},
		} {
			t.Run(tc.name+": "+report.name, func(t *testing.T) {
				h, task := idleWithItsResultToCome(t, report.kinds...)
				cutOff, at := h.generation(), h.clock.Now()

				tc.end(h)

				h.wantState(StateLaunching)
				if p := h.pending(); !p.Interrupted || !p.ConfirmedAt.IsZero() {
					t.Fatalf("the task after the let-go is %+v, want it taken back", p)
				}
				h.wantEnded(EndedWork{At: at, Cause: tc.cause, Died: tc.died, Displaced: tc.displaced, Generation: cutOff, TaskTurn: true,
					Background: len(report.kinds) > 0, Kinds: report.kinds, Reported: true})
				sent := len(h.prompts())
				h.relaunched()
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				told := h.wantPrompts(sent + 1)[sent]
				if told.DeliveryID != h.pending().ID || !strings.HasSuffix(told.Message, "\n\n"+task) {
					t.Fatalf("the relaunched claim was sent %+v, want the task taken back, %q, behind the sentence of its let-go", told, task)
				}
				wantSays(t, told.Message, append([]string{saysTaskTurn, "Your process ended because " + tc.cause + ".", saysTurnGone},
					report.says...)...)
				wantSaysNot(t, told.Message, append([]string{saysNoReport, "the daemon recorded no cause"}, report.saysNot...)...)
				h.wantEndedLine(tc.cause)
			})
		}
	}
}

func TestARelaunchRecordsNoTaskTurnForAnIdleClaimsSuspensionThatTakesNothingBack(t *testing.T) {
	t.Parallel()
	h, _ := idleWithItsResultToCome(t, "subagent")
	stopped, at := h.generation(), h.clock.Now()

	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator is draining the daemon"})

	h.wantState(StateSuspended)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the suspended claim holds %+v, want the task its turn confirmed retired rather than taken back", p)
	}
	cause := endSuspended(SuspendedByOperator)
	h.wantEnded(EndedWork{At: at, Cause: cause, Generation: stopped,
		Background: true, Kinds: []string{"subagent"}, Reported: true})
	h.wantEndedLine(cause)
	sentence := RelaunchSentence(h.claim().EndedWork)
	wantSays(t, sentence, saysNoTurn, saysSubagentStopped)
	wantSaysNot(t, sentence, saysTaskTurn, saysTurnCut)
}
