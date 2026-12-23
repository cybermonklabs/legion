package supervise

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// sendsWhole fails unless the process's next message, after do, is want whole.
func sendsWhole(t *testing.T, h *harness, want string, do ...Event) {
	t.Helper()
	sent := len(h.prompts())
	for _, ev := range do {
		h.must(ev)
	}
	if got := h.wantPrompts(sent + 1)[sent].Message; got != want {
		t.Fatalf("the running process was sent\n%q\nwant\n%q", got, want)
	}
}

// tells the death. Where the death took the task back, the working claim is published the task
// again at the report, behind the one sentence of a task sent again, or once the pause has ended
// where the pause holds every task back; no relaunch starts once the turn the dropped place would
// have taken has passed, or once the pause has ended, and the turn that takes the task's card and
// ends settles it, so the next task is its text alone: on the daemon that judged the death, after
// a restart whose boot's replay parked the relaunch again, and over a relaunch the pause's gate
// held. Those rows check the whole text of each message the process gets after the report. A
func TestASweepReportThatFindsTheProcessRunningDropsTheWaitingRelaunchOfItsDeath(t *testing.T) {
	t.Parallel()
	const task, next = "implement the plan", "the next task"
	parked := func(t *testing.T, h *harness) *wakepace.Place {
		t.Helper()
		h.wantWaitingWake(WakeLaunch)
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.wake.place
	}
	report := func(t *testing.T, h *harness, failures int) {
		t.Helper()
		if c := h.claim(); c.Budgets.LaunchFailures != 1 || c.PendingCause != CauseDied {
			t.Fatalf("the death's relaunch left %d launch failures and %q pending, want its one charge and %q", c.Budgets.LaunchFailures,
				c.PendingCause, CauseDied)
		}
		h.conn.SetStreaming(true)
		h.observe(runtime.Alive)
		h.conn.SetStreaming(false)
		h.m.mu.Lock()
		held := h.m.wake
		h.m.mu.Unlock()
		if held != nil {
			t.Fatalf("the claim holds a %s wake (pause %d) after the sweep found its process running, want the death's relaunch dropped",
				held.kind, held.pause)
		}
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if e := c.EndedWork; c.DeathCharged || e.Died || e.Tells() || e.ToldBy != "" {
				t.Fatalf("%s holds deathCharged=%v over the record %+v, want the death over and its record told by no delivery",
					whose, c.DeathCharged, e)
			}
			if c.Budgets.LaunchFailures != failures || c.PendingCause != "" {
				t.Fatalf("%s holds %d launch failures and %q pending after the sweep found the process running, want %d and nothing pending",
					whose, c.Budgets.LaunchFailures, c.PendingCause, failures)
			}
		}
	}
	running := func(t *testing.T, h *harness, place *wakepace.Place, failures int) {
		t.Helper()
		report(t, h, failures)
		if _, out := place.Let(); out || !place.Estimate().IsZero() {
			t.Fatal("the dropped relaunch still holds its place in the pacing, want the place given up")
		}
	}
	sentAgain := func(t *testing.T, h *harness) {
		t.Helper()
		if p, e := h.pending(), h.store.load(h.token).EndedWork; e.SentAgain != p.ID || p.Interrupted || p.OutOfMemory {
			t.Fatalf("the report left the task %+v under the stored record %+v, want it named the task sent again, unmarked", p, e)
		}
	}
	for _, restart := range []bool{false, true} {
		name := "the death's take-back landed"
		if restart {
			name += "; a restart, whose boot's replay parks the relaunch again"
		}
		t.Run(name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateWorking)
			queueAhead(h, 1)
			h.observe(runtime.Gone)
			if restart {
				restartBehindAWave(t, h)
				h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})
			}
			place := parked(t, h)
			starts, due := h.starts(h.token), place.Estimate()
			sent := len(h.prompts())
			running(t, h, place, 0)
			sentAgain(t, h)
			if got := h.wantPrompts(sent + 1)[sent].Message; got != sentAgainTask+task {
				t.Fatalf("the report published to the running process\n%q\nwant\n%q", got, sentAgainTask+task)
			}
			h.advance(due.Sub(h.clock.Now()) + wakeInterval)
			h.wantStarts(h.token, starts)
			h.wantState(StateWorking)
			h.must(StreamTurnEnd{Claim: h.token})
			h.wantPrompts(sent + 1)
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
			sendsWhole(t, h, next, StreamTurnEnd{Claim: h.token}, RequestDeliver{Claim: h.token, Task: next})
		})
	}
	t.Run("the death's take-back landed; the pause's gate holds the relaunch, and the pause ends", func(t *testing.T) {
		h, flag, stops := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
		h.reach(StateWorking)
		flag.set(7)
		h.observe(runtime.Gone)
		h.m.mu.Lock()
		gated := h.m.wake != nil && h.m.wake.pause == 7
		h.m.mu.Unlock()
		if !gated || !h.armed(TimerPause) {
			t.Fatal("the death's relaunch is not held by the pause's gate with the gate's stop posted, want both")
		}
		starts, sent := h.starts(h.token), len(h.prompts())
		report(t, h, 0)
		if h.armed(TimerPause) {
			t.Fatal("the gate's stop of the claim is still posted, want it given up with the dropped relaunch")
		}
		sentAgain(t, h)
		h.wantPrompts(sent)
		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})
		h.advance(testProbe)
		h.wantStarts(h.token, starts)
		h.wantState(StateWorking)
		stops.wantStops(t)
		if got := h.wantPrompts(sent + 1)[sent].Message; got != sentAgainTask+task {
			t.Fatalf("the pause's end published to the running process\n%q\nwant\n%q", got, sentAgainTask+task)
		}
		h.must(StreamTurnEnd{Claim: h.token})
		h.wantPrompts(sent + 1)
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		sendsWhole(t, h, next, StreamTurnEnd{Claim: h.token}, RequestDeliver{Claim: h.token, Task: next})
	})
	t.Run("a process still coming up, which keeps its count until its own ready", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		h.reach(StateRegistered)
		queueAhead(h, 1)
		h.observe(runtime.Gone)
		place := parked(t, h)
		if h.armed(TimerRegistration) {
			t.Fatal("the park left the registration deadline of the process its relaunch replaces armed, want it disarmed")
		}
		running(t, h, place, 1)
		h.wantState(StateRegistered)
		if !h.armed(TimerRegistration) {
			t.Fatal("no registration deadline watches the process the dropped relaunch kept, want it armed again")
		}
		h.ready()
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if c.Budgets.LaunchFailures != 0 {
				t.Fatalf("%s holds %d launch failures after the kept agent's ready, want 0: its own ready resets them", whose, c.Budgets.LaunchFailures)
			}
		}
	})
}

func TestASweepReportThatFindsTheProcessRunningKeepsALaunchNoDeathRaised(t *testing.T) {
	t.Parallel()
	overARefusedRelaunch := func(t *testing.T) *harness {
		t.Helper()
		h := pacedHarness(t, wakeRate)
		h.reach(StateReady)
		h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
		if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
			t.Fatal("the death's relaunch was taken, want the lifecycle recheck's refusal of it")
		}
		h.m.deps.Store = h.store
		if held := h.m.View().WakeWaiting; !h.claim().chargedDeath() || held != nil {
			t.Fatalf("the death left deathCharged=%v and wake %+v, want the death decided and no wake", h.claim().DeathCharged, held)
		}
		h.m.deps.PluginContract = refreshContract
		return h
	}
	kept := func(t *testing.T, h *harness, kind WakeKind) {
		t.Helper()
		waiting := h.wantWaitingWake(kind)
		starts, stale := h.starts(h.token), h.locator()
		h.observe(runtime.Alive)
		if c := h.claim(); c.DeathCharged || c.judgedDeath() {
			t.Fatalf("the claim reads deathCharged=%v over the record %+v after the sweep found its process running, want the death over",
				c.DeathCharged, c.EndedWork)
		}
		if held := h.m.View().WakeWaiting; held == nil || held.Kind != kind {
			t.Fatalf("the claim holds wake %+v after the sweep found its process running, want the %s launch no death raised kept", held, kind)
		}
		h.advance(waiting.At.Sub(h.clock.Now()))
		h.wantStarts(h.token, starts+1)
		if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != stale {
			t.Fatalf("the kept launch's turn replaced %+v, want the process the sweep found running, %+v", resume.Previous, stale)
		}
		if got := h.claim().PluginRelaunchFor; got != refreshContract {
			t.Fatalf("the claim after the kept launch ran is marked for %d, want %d", got, refreshContract)
		}
	}
	t.Run("the stale-plugin refresh lane's relaunch", func(t *testing.T) {
		h := overARefusedRelaunch(t)
		h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
		kept(t, h, WakePluginRefresh)
	})
	t.Run("a stale registration's relaunch", func(t *testing.T) {
		h := overARefusedRelaunch(t)
		h.m.deps.PluginRelaunchable = true
		err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
			SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: staleContract})
		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
			t.Fatalf("the stale registration = %v, want the refusal naming %d and %d", err, staleContract, refreshContract)
		}
		kept(t, h, WakeLaunch)
	})
}

func TestAPausesOwnStopEndsTheLiveClaimWhoseGateHeldRelaunchARunningReportDropped(t *testing.T) {
	t.Parallel()
	gated := func(t *testing.T, inTurn bool) (*harness, *stopTransaction) {
		t.Helper()
		h, flag, stops := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
		h.reach(StateIdle)
		h.reportActivity()
		if inTurn {
			h.must(StreamTurnStart{Claim: h.token})
		}
		flag.set(7)
		h.observe(runtime.Gone)
		h.m.mu.Lock()
		held := h.m.wake != nil && h.m.wake.pause == 7
		h.m.mu.Unlock()
		if !held || !h.armed(TimerPause) || !h.claim().DeathCharged || h.claim().Pending != nil {
			t.Fatalf("the death left the claim holding %+v, want its relaunch held by the pause's gate with that gate's stop posted, the death charged and no task held",
				h.claim())
		}
		return h, stops
	}
	running := func(t *testing.T, h *harness) {
		t.Helper()
		h.conn.SetStreaming(true)
		h.observe(runtime.Alive)
		h.conn.SetStreaming(false)
		if h.claim().DeathCharged || h.armed(TimerPause) {
			t.Fatal("the report left the death charged or the gate's stop posted, want both gone with the dropped relaunch")
		}
	}
	held := func(t *testing.T, h *harness) {
		t.Helper()
		if err := h.handle(pauseStop(h.token, 7)); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the pause's stop of the claim in its turn answered %v, want it held for the turn's end", err)
		}
	}
	stopped := func(t *testing.T, h *harness, stops *stopTransaction, starts int) {
		t.Helper()
		h.wantState(StateSuspended)
		if by := h.claim().SuspendedBy; by != SuspendedByReleased {
			t.Fatalf("the claim is suspended by %q, want released", by)
		}
		stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: false}, landed: true})
		h.advance(testProbe)
		h.wantStarts(h.token, starts)
	}
	t.Run("idle: the pause's stop after the report stops the claim at once", func(t *testing.T) {
		h, stops := gated(t, false)
		starts := h.starts(h.token)
		running(t, h)
		h.must(pauseStop(h.token, 7))
		stopped(t, h, stops, starts)
	})
	t.Run("in a turn: the pause's stop after the report stops the claim at the turn's end", func(t *testing.T) {
		h, stops := gated(t, true)
		starts := h.starts(h.token)
		running(t, h)
		held(t, h)
		h.wantState(StateWorking)
		stops.wantStops(t)
		h.must(StreamTurnEnd{Claim: h.token})
		stopped(t, h, stops, starts)
	})
	t.Run("in a turn: the pause's stop held before the report stops the claim at the turn's end", func(t *testing.T) {
		h, stops := gated(t, true)
		starts := h.starts(h.token)
		held(t, h)
		running(t, h)
		if pause, holds := h.heldPause(); !holds || pause != 7 {
			t.Fatalf("the report left held pause %d (held %v), want the pause's stop still held for the turn", pause, holds)
		}
		h.must(StreamTurnEnd{Claim: h.token})
		stopped(t, h, stops, starts)
	})
}

// sentence of a task sent again (EndedWork.SentAgain), and it keeps that sentence until it
// retires at the end of the turn that took it, the process is let go or a newer task replaces it
// task back (taskErrored), so the ladder's send carries the sentence, then the provider's, and a
// send that rewrites the task for news of the approved design the record no longer reads as it
// did (currentNews, rewritePending) keeps it too, so the rewritten task carries the sentence. A
// second false death before the task is taken keeps the mark: in the turn the process was in, on
// the record that death writes (recordEnd); in no turn, cutting off nothing, on the record of the
// first death it types (retype), the message published after the first read still standing; and
// through the read that ends it, which took nothing back (reportedProcess). Each row checks the
// whole text of each message the process gets after the first read, and that the end of the turn
// that takes the task retires it and ends the mark, in the claim and in the store, so the next
// task is its text alone. A newer task that takes the place of the task sent again while the
// provider error's ladder holds it retires that task, and the retirement ends the mark.
// took back fails both rows of a second false death; and retirePending leaving the mark fails every
// row at its next task.
func TestATaskSentAgainKeepsItsSentenceUntilItRetires(t *testing.T) {
	t.Parallel()
	const task, next = "implement the plan", "the next task"
	diesAgain := func(t *testing.T, h *harness, ended runtime.Locator) {
		t.Helper()
		h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
		if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.NotRecordedProcess, At: h.clock.Now()}}); err == nil {
			t.Fatal("the second death's relaunch was taken, want the lifecycle recheck's refusal of it")
		}
		h.m.deps.Store = h.store
		if c := h.claim(); !c.DeathCharged || !c.judgedDeath() {
			t.Fatalf("the second death left deathCharged=%v over the record %+v, want it decided", c.DeathCharged, c.EndedWork)
		}
	}
	named := func(t *testing.T, h *harness, after string, want func(p Delivery) string) {
		t.Helper()
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if c.Pending == nil {
				t.Fatalf("%s holds no task after %s, want the task still held", whose, after)
			}
			if got, w := c.EndedWork.SentAgain, want(*c.Pending); got != w {
				t.Fatalf("%s names %q sent again over the task %s after %s, want %q", whose, got, c.Pending.ID, after, w)
			}
		}
	}
	itsOwn := func(p Delivery) string { return p.ID }
	none := func(Delivery) string { return "" }
	// ran is the end of the turn that took the task sent again, and fails unless that end, which
	// retires the task, ended the mark in the claim and in the store, and the next task goes as
	// its text alone.
	ran := func(t *testing.T, h *harness) {
		t.Helper()
		sendsWhole(t, h, next, StreamTurnEnd{Claim: h.token}, RequestDeliver{Claim: h.token, Task: next})
		named(t, h, "the next task", none)
	}
	errored := func(t *testing.T) *harness {
		t.Helper()
		h, _ := workingOverTheProcessItsRefusedRelaunchKept(t)
		readRunning(t, h)
		sendsWhole(t, h, sentAgainTask+task, StreamTurnEnd{Claim: h.token})
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
		named(t, h, "the provider error's take-back", itsOwn)
		return h
	}
	t.Run("a provider error ends the turn of the task sent again", func(t *testing.T) {
		h := errored(t)
		provider := providerErrorTask(classifyProviderError(0, "").cause) + "\n\n"
		if got, want := h.climbs(len(h.prompts()), promptRetryFirst), sentAgainTask+provider+task; got != want {
			t.Fatalf("the ladder sent the running process\n%q\nwant\n%q", got, want)
		}
		ran(t, h)
	})
	t.Run("a newer task takes the place of the task sent again on the provider error's ladder", func(t *testing.T) {
		h := errored(t)
		sendsWhole(t, h, next, RequestDeliver{Claim: h.token, Task: next})
		named(t, h, "the newer task took the place of the one sent again", none)
	})
	t.Run("design news rewrites the task sent again before its turn", func(t *testing.T) {
		const narrowed = `{"task":"Review the change. Issue: LEGION-209. Phase: reviewing.",` +
			`"items":[{"issue":"LEGION-209","audience":"holder","step":"spec","artifact":"artifact-spec","from":3,"to":5}]}`
		const text = "Review the change. Issue: LEGION-209. Phase: reviewing.\n\nThe approved design of LEGION-208 changed for LEGION-209."
		answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
		h := pacedHarness(t, wakeRate, func(d *Deps) { d.DesignNews = answer.answer })
		h.reach(StateReady)
		h.must(newsStart("outbox:41", 41))
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		store := &unansweredCheckLaunchStore{memStore: h.store}
		h.m.deps.Store = store
		h.observe(runtime.Gone)
		waiting := h.wantWaitingWake(WakeLaunch)
		store.failing = true
		h.advance(waiting.At.Sub(h.clock.Now()))
		store.failing = false
		readRunning(t, h)
		was := h.pending().ID
		named(t, h, "the read", itsOwn)
		answer.task, answer.news = text, []byte(narrowed)
		sendsWhole(t, h, sentAgainTask+text, StreamTurnEnd{Claim: h.token})
		if h.pending().ID != was {
			t.Fatalf("the rewrite moved the task to %s, want its own id %s", h.pending().ID, was)
		}
		named(t, h, "the rewrite", itsOwn)
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		ran(t, h)
	})
	t.Run("a second false death in the turn the process was in", func(t *testing.T) {
		h, ended := workingOverTheProcessItsRefusedRelaunchKept(t)
		readRunning(t, h)
		diesAgain(t, h, ended)
		readRunning(t, h)
		sendsWhole(t, h, sentAgainTask+task, StreamTurnEnd{Claim: h.token})
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		ran(t, h)
	})
	t.Run("a second false death in no turn, which cuts off nothing", func(t *testing.T) {
		h, ended := idleAfterARunningRead(t)
		if standing := h.prompts()[len(h.prompts())-1]; standing.Message != sentAgainTask+task {
			t.Fatalf("after the first read the running process was sent\n%q\nwant\n%q", standing.Message, sentAgainTask+task)
		}
		diesAgain(t, h, ended)
		if e := h.claim().EndedWork; !e.Died || e.Tells() || e.ToldBy != "" || e.Turn || e.TaskTurn {
			t.Fatalf("the second death left the record %+v, want the first death's record typed as this death's, cutting off nothing and told by no delivery", e)
		}
		sent := len(h.prompts())
		readRunning(t, h)
		named(t, h, "the second read", itsOwn)
		// The second death took nothing back and let no process go, so the message published
		// after the first read still stands, and the agent takes its card.
		h.wantPrompts(sent)
		h.must(StreamTurnStart{Claim: h.token})
		h.take()
		ran(t, h)
	})
}

func TestADroppedDeathRelaunchClearsOnlyTheCauseItsDeathLeftPending(t *testing.T) {
	t.Parallel()
	pending := func(t *testing.T, h *harness, when string, failures int, cause FailureCause) {
		t.Helper()
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if c.Budgets.LaunchFailures != failures || c.PendingCause != cause {
				t.Fatalf("%s counts %d launch failures with %q pending %s, want %d and %q", whose, c.Budgets.LaunchFailures,
					c.PendingCause, when, failures, cause)
			}
		}
	}
	running := func(t *testing.T, h *harness) {
		t.Helper()
		h.wantWaitingWake(WakeLaunch)
		h.observe(runtime.Alive)
		if held, c := h.m.View().WakeWaiting, h.claim(); held != nil || c.DeathCharged {
			t.Fatalf("the claim holds wake %+v and deathCharged=%v after the sweep found its process running, want the death over and its relaunch dropped",
				held, c.DeathCharged)
		}
	}
	c := byIDQueued(1)
	c.PendingCause = CauseDied
	r := newByIDRig(t, c, func(h *harness) {
		olderLauncher(h)
		h.pace = pacedDeps(wakeRate)
		h.pace(&h.deps)
	})
	r.startByAgentLookup()
	queueAhead(r.harness, 1)
	r.observe(runtime.Gone)
	if ends := r.records.prefixed(unchargedEndLine); len(ends) != 1 {
		t.Fatalf("the end was logged %d times by %q, want once: an end charged nothing", len(ends), unchargedEndLine)
	}
	pending(t, r.harness, "after the end", 1, CauseDied)
	running(t, r.harness)
	pending(t, r.harness, "after the report", 1, CauseDied)
}

func TestADroppedDeathRelaunchResetsTheLaunchFailuresAsItsReadyWould(t *testing.T) {
	t.Parallel()
	counts := func(t *testing.T, h *harness, when string, stored bool, failures int, cause FailureCause) {
		t.Helper()
		of := map[string]Claim{"the claim": h.claim()}
		if stored {
			of["the store"] = h.store.load(h.token)
		}
		for whose, c := range of {
			if c.Budgets != (Budgets{LaunchFailures: failures}) || c.PendingCause != cause {
				t.Fatalf("%s counts %+v with %q pending %s, want %d launch failures, no death and %q pending", whose, c.Budgets,
					c.PendingCause, when, failures, cause)
			}
		}
	}
	marked := func(t *testing.T, h *harness) {
		t.Helper()
		h.wantWaitingWake(WakeLaunch)
		h.m.mu.Lock()
		death := h.m.wake.deathRelaunch
		h.m.mu.Unlock()
		if !death {
			t.Fatal("the death's waiting relaunch is not marked as the death's, want it marked")
		}
	}
	overruled := func(t *testing.T, h *harness) {
		t.Helper()
		alive, starts := h.locator(), h.starts(h.token)
		h.observe(runtime.Alive)
		if held := h.m.View().WakeWaiting; held != nil {
			t.Fatalf("the claim holds wake %+v after the sweep found its process running, want the death's relaunch dropped", held)
		}
		if c := h.claim(); c.Locator == nil || *c.Locator != alive || c.DeathCharged {
			t.Fatalf("the claim records %+v with deathCharged=%v after the report, want %+v kept and the death over", c.Locator, c.DeathCharged, alive)
		}
		h.wantStarts(h.token, starts)
	}
	for _, restart := range []bool{false, true} {
		name := "three false deaths of an idle claim that holds nothing"
		if restart {
			name += ", each with a restart before its report, whose boot's replay charges the relaunch again"
		}
		t.Run(name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateIdle)
			for death := 1; death <= 3; death++ {
				queueAhead(h, 1)
				h.observe(runtime.Gone)
				counts(t, h, fmt.Sprintf("after death %d", death), false, 1, CauseDied)
				if restart {
					restartBehindAWave(t, h)
					h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})
					counts(t, h, fmt.Sprintf("after the boot's replay of death %d", death), false, 1, CauseDied)
				}
				marked(t, h)
				overruled(t, h)
				h.wantState(StateIdle)
				counts(t, h, fmt.Sprintf("after the report of death %d", death), true, 0, "")
				h.advance(time.Minute)
			}
			h.wantStarts(h.token, 1)
		})
	}
	t.Run("a false death whose launch failure a task's write stored while its relaunch waited, a restart, and the boot's replay, which charges nothing",
		func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateIdle)
			queueAhead(h, 1)
			h.observe(runtime.Gone)
			h.must(RequestDeliver{Claim: h.token, Task: "the phase's task", ID: "outbox:7", Row: 7})
			counts(t, h, "after the task's write", true, 1, CauseDied)
			restartBehindAWave(t, h)
			h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})
			counts(t, h, "after the boot's replay", false, 1, CauseDied)
			marked(t, h)
			overruled(t, h)
			counts(t, h, "after the report", true, 0, "")
		})
	t.Run("a ready from the process, still coming up, while its relaunch waits", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		h.reach(StateRegistered)
		queueAhead(h, 1)
		h.observe(runtime.Gone)
		counts(t, h, "after the death", false, 1, CauseDied)
		h.ready()
		counts(t, h, "after the ready", true, 0, "")
		marked(t, h)
		overruled(t, h)
		h.wantState(StateReady)
		counts(t, h, "after the report", true, 0, "")
	})
	t.Run("a launch failure left over from an earlier death a running read ended, then a false death", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		h.reach(StateIdle)
		queueAhead(h, 1)
		store := &unansweredCheckLaunchStore{memStore: h.store}
		h.m.deps.Store = store
		h.observe(runtime.Gone)
		waiting := h.wantWaitingWake(WakeLaunch)
		store.failing = true
		h.advance(waiting.At.Sub(h.clock.Now()))
		h.m.deps.Store = h.store
		if held := h.m.View().WakeWaiting; held != nil || !h.claim().DeathCharged {
			t.Fatalf("the refused turn left wake %+v and deathCharged=%v, want no wake over the death decided", held, h.claim().DeathCharged)
		}
		readRunning(t, h)
		counts(t, h, "after the running read", true, 1, CauseDied)
		queueAhead(h, 1)
		h.observe(runtime.Gone)
		counts(t, h, "after the false death", false, 2, CauseDied)
		marked(t, h)
		overruled(t, h)
		h.wantState(StateIdle)
		counts(t, h, "after the report", true, 0, "")
	})
	t.Run("the roll edge: an earlier release's process the fence refuses, its uncharged false death, a restart and the boot's replay, twice",
		func(t *testing.T) {
			const n = 1
			c := byIDClaim(StateLaunching, 3)
			c.Budgets.LaunchFailures, c.PendingCause = n, CauseDied
			r := newByIDRig(t, c, func(h *harness) {
				h.pace = pacedDeps(wakeRate)
				h.pace(&h.deps)
			})
			var negative []Budgets
			r.store.onPut = func(c Claim) {
				if c.Budgets.LaunchFailures < 0 {
					negative = append(negative, c.Budgets)
				}
			}
			refused := func(t *testing.T) {
				t.Helper()
				if err := r.registerAs(otherSession, otherSessionFile, r.olderContract()); !errors.Is(err, claim.SameAgentRefusal) {
					t.Fatalf("the registration on contract %d = %v, want the same-agent refusal", r.olderContract(), err)
				}
			}
			r.connect()
			refused(t)
			for cycle := 1; cycle <= 2; cycle++ {
				queueAhead(r.harness, 1)
				r.observe(runtime.Gone)
				if s := r.store.load(r.token); !s.DeathCharged || s.Budgets != (Budgets{LaunchFailures: n}) || s.PendingCause != CauseDied {
					t.Fatalf("cycle %d: the store holds %+v with %q pending and deathCharged=%v after the uncharged death, want the death decided over %d launch failures and died pending",
						cycle, s.Budgets, s.PendingCause, s.DeathCharged, n)
				}
				restartBehindAWave(t, r.harness)
				r.must(RecordedDeath{Claim: r.token, Generation: r.claim().Generation})
				counts(t, r.harness, fmt.Sprintf("after the boot's replay of cycle %d", cycle), false, n, CauseDied)
				marked(t, r.harness)
				refused(t)
				overruled(t, r.harness)
				counts(t, r.harness, fmt.Sprintf("after the report of cycle %d", cycle), true, n, CauseDied)
			}
			if len(negative) > 0 {
				t.Fatalf("the claim was written counting %+v, want no write below 0: the store's check refuses it", negative)
			}
		})
}

func TestARunningVerdictBeforeTheBootsReplayGivesNothingBack(t *testing.T) {
	t.Parallel()
	counts := func(t *testing.T, h *harness, when string) {
		t.Helper()
		for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
			if c.Budgets != (Budgets{LaunchFailures: 1}) || c.PendingCause != CauseDied || c.DeathCharged {
				t.Fatalf("%s counts %+v with %q pending and deathCharged=%v %s, want main's one launch failure, no death, %q pending and the death over",
					whose, c.Budgets, c.PendingCause, c.DeathCharged, when, CauseDied)
			}
		}
	}
	for _, verdict := range []struct {
		name string
		run  func(t *testing.T, h *harness)
	}{
		{"a read at a caller's request", readRunning},
		{"the sweep's report", func(_ *testing.T, h *harness) { h.observe(runtime.Alive) }},
	} {
		t.Run(verdict.name+" finding the process running before the boot's replay", func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateIdle)
			queueAhead(h, 1)
			h.observe(runtime.Gone)
			h.must(RequestDeliver{Claim: h.token, Task: "the phase's task", ID: "outbox:7", Row: 7})
			if s := h.store.load(h.token); s.Budgets != (Budgets{LaunchFailures: 1}) || s.PendingCause != CauseDied || !s.DeathCharged {
				t.Fatalf("the store holds %+v with %q pending and deathCharged=%v before the restart, want the death decided and its relaunch's launch failure stored",
					s.Budgets, s.PendingCause, s.DeathCharged)
			}
			restartBehindAWave(t, h)
			verdict.run(t, h)
			counts(t, h, "after the running verdict")
			starts := h.starts(h.token)
			h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})
			if held := h.m.View().WakeWaiting; held != nil {
				t.Fatalf("the boot's replay left wake %+v, want none: the running verdict ended the death", held)
			}
			h.wantStarts(h.token, starts)
			counts(t, h, "after the boot's replay")
		})
	}
}

func TestTheBootsReplayOfAnEndFromOutsideThePodMarksNoDeathsRelaunch(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	queueAhead(h, 1)
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		EndReading: runtime.PodEndNotOurs}})
	if stored := h.store.load(h.token); !stored.DeathCharged || !stored.decidedFromOutside() {
		t.Fatalf("the store holds deathCharged=%v over the record %+v, want the end decided from outside the pod", stored.DeathCharged,
			stored.EndedWork)
	}
	restartBehindAWave(t, h)
	h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})
	h.wantWaitingWake(WakeLaunch)
	h.m.mu.Lock()
	marked := h.m.wake.deathRelaunch
	h.m.mu.Unlock()
	if marked {
		t.Fatal("the boot's replay of the end from outside the pod parked a wake marked as a death's relaunch, want no mark: no death raised it")
	}
	starts, ended := h.starts(h.token), h.locator()
	h.observe(runtime.Alive)
	if held := h.m.View().WakeWaiting; held == nil || held.Kind != WakeLaunch {
		t.Fatalf("the claim holds wake %+v after the sweep found its process running, want the replay's launch kept", held)
	}
	h.advanceToTurn(h.m)
	h.wantStarts(h.token, starts+1)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != ended {
		t.Fatalf("the replay's launch replaced %+v, want the process of the end from outside the pod, %+v", resume.Previous, ended)
	}
}

func TestADeathsRelaunchParkedAtItsPodsGateIsDroppedByNoReport(t *testing.T) {
	t.Parallel()
	h := podHarness(t, "")
	first, second := h.podRole(claim.RoleArchitect, StateSuspended), h.podRole(claim.RoleImplementer, StateSuspended)
	h.runs(second)
	dead := *second.m.View().Claim.Locator
	h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
	h.wantStarts(first.token, 1)
	h.parks(second, RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}, 1)
	parked := func() bool {
		second.m.mu.Lock()
		defer second.m.mu.Unlock()
		w := second.m.wake
		return w != nil && w.park != nil
	}
	if !parked() {
		t.Fatal("the death's relaunch is not parked at the gate, want it parked behind the first's load")
	}
	if c := second.m.View().Claim; c.Locator != nil || c.DeathCharged {
		t.Fatalf("the claim records %+v with deathCharged=%v while its relaunch waits at the gate, want the dead process let go with the death's charge",
			c.Locator, c.DeathCharged)
	}
	const staleLine = "supervise: dropped a stale event"
	stale := len(h.podRecords(staleLine, second.token))
	if err := h.postPromptly(second, RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
		t.Fatalf("the sweep's report of the process the relaunch let go answered %v, want no failure", err)
	}
	if got := len(h.podRecords(staleLine, second.token)); got != stale+1 {
		t.Fatalf("the second's machine dropped %d stale events after the sweep's report, want %d: the report is of a process the launch let go",
			got, stale+1)
	}
	if !parked() {
		t.Fatal("the start no longer waits at the gate after the sweep's report, want it kept: no report drops a launch that let its process go")
	}
	h.loadEnds(first)
	h.wantGrantedStart(second, 2)
}
