package supervise

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// askingHarness is a queued exact task claim whose asks of the task roster (Deps.TaskStartDue) are counted.
func askingHarness(t *testing.T) (*harness, *atomic.Int32) {
	t.Helper()
	asks := &atomic.Int32{}
	h, _ := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
		h.deps.TaskStartDue = func(Claim, func()) { asks.Add(1) }
	})
	return h, asks
}

// A launch of an exact task claim that nobody asked for (a relaunch the machine makes itself) asks the task roster
// for nothing and offers no read of the claim's issue, as main did: the roster's own passes start a task worker's
// process. A start the machine was asked for (a start row's retry) asks the roster, and the machine keeps it until
// the roster's pass answers. The test fails while an unrequested launch also offers the read (askTaskStart).
func TestAnUnrequestedLaunchOfATaskClaimAsksTheRosterForNothing(t *testing.T) {
	t.Parallel()
	h, asks := askingHarness(t)

	h.m.mu.Lock()
	err := h.m.launchGated(h.ctx, false, false, false, nil, "a relaunch of the machine's own", false)
	asked := h.m.taskStartAsked
	h.m.mu.Unlock()
	if err != nil || asks.Load() != 0 || asked != nil {
		t.Fatalf("the unrequested launch returned %v, asked the roster %d times and keeps the ask %+v; want no error, no ask and nothing kept",
			err, asks.Load(), asked)
	}
	h.wantCalls("Spawn", 0)

	h.m.mu.Lock()
	err = h.m.launchGated(h.ctx, false, false, true, nil, "a start row's retry", false)
	asked = h.m.taskStartAsked
	h.m.mu.Unlock()
	if err != nil || asks.Load() != 1 || asked == nil {
		t.Fatalf("the requested start returned %v, asked the roster %d times and keeps the ask %+v; want no error, one ask and the ask kept",
			err, asks.Load(), asked)
	}
	h.wantCalls("Spawn", 0)
}

// The roster's answer to a machine that holds no ask is no answer at all, so it reads nothing first: in the window
// after a refused claim write it returns that the machine asks for nothing, with no error. A machine that holds an
// ask still waits out that window and keeps the ask. The test fails while AnswerTaskStart reads the window before it
// checks for an ask.
func TestTheRostersAnswerToAMachineWithNoAskWaitsForNothing(t *testing.T) {
	t.Parallel()
	h, _ := askingHarness(t)
	h.m.mu.Lock()
	h.m.writesWaitUntil = h.clock.Now().Add(testProbe)
	h.m.mu.Unlock()

	still, err := h.m.AnswerTaskStart(h.ctx, false)
	if still || err != nil {
		t.Fatalf("the answer to a machine with no ask, in the writes window, = (%t, %v); want (false, nil)", still, err)
	}

	h.m.mu.Lock()
	h.m.taskStartAsked = &askedTaskStart{requested: true, cause: "a start row's retry"}
	h.m.mu.Unlock()
	still, err = h.m.AnswerTaskStart(h.ctx, false)
	h.m.mu.Lock()
	kept := h.m.taskStartAsked
	h.m.mu.Unlock()
	if err == nil || kept == nil {
		t.Fatalf("the answer to a machine with an ask, in the writes window, = (%t, %v) and the ask kept is %+v; want the window's wait and the ask kept",
			still, err, kept)
	}
	h.wantCalls("Spawn", 0)
	h.wantCalls("Resume", 0)
}

// A start the roster's pass handed back to the machine (AnswerTaskStart) that waits and is tried again later goes
// through the task gate again (launchGated) once the claim holds a task launch's delivery: the roster starts that
// process itself, so the machine starts nothing. Here the read of the claim's bound reports fails first, so the start
// is tried again at the probe interval, and the roster's pass gives the claim a task launch meanwhile. The test fails
// while the handed-back retry goes past the gate and launches the process. The control is the same retry with no task
// launch meanwhile: it starts the claim's process once, so the test also fails while a handed-back retry starts nothing.
func TestAHandedBackStartTriedAgainGoesThroughTheTaskGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		taskLaunch bool
		starts     int
	}{
		{name: "the roster's pass gives the claim a task launch meanwhile", taskLaunch: true},
		{name: "control: the claim takes no task launch meanwhile", starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var exact atomic.Bool
			var failReports atomic.Bool
			h, _ := refusingHarness(t, queuedClaim(), func(h *harness) {
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
					return exact.Load() && token == testToken, nil
				}
				h.deps.TaskStartDue = func(Claim, func()) {}
				h.deps.RetireBoundReports = func(context.Context, Claim) (ReportRetirement, error) {
					if failReports.CompareAndSwap(true, false) {
						return ReportRetirement{}, errBoom
					}
					return ReportRetirement{}, nil
				}
			})
			h.ended()
			exact.Store(true)
			failReports.Store(true)
			h.m.mu.Lock()
			h.m.taskStartAsked = &askedTaskStart{requested: true, cause: "a start row's retry"}
			h.m.mu.Unlock()
			resumes := launchesOf(h)

			still, err := h.m.AnswerTaskStart(h.ctx, false)
			if failReports.Load() || launchesOf(h) != resumes {
				t.Fatalf("the premise: the handed-back start = (%t, %v), the read of the bound reports was not asked (%t), and %d processes started; "+
					"want the read failed and no start", still, err, failReports.Load(), launchesOf(h)-resumes)
			}
			if tc.taskLaunch {
				h.must(RequestDeliver{Claim: h.token, Task: "Test it.", ID: "task-launch-2",
					TaskLaunch: &claim.TaskLaunch{Issue: "LEGION-209", Task: "test-1", Attempt: "attempt-1", Launch: 2}})
				if p := h.claim().Pending; p == nil || p.TaskLaunch == nil {
					t.Fatalf("the premise: the claim holds %+v, want the task launch's delivery", p)
				}
			}

			h.advance(testProbe)

			if started := launchesOf(h) - resumes; started != tc.starts {
				t.Fatalf("the handed-back start tried again started %d processes (the claim took a task launch's delivery meanwhile: %t); want %d: "+
					"the roster starts a claim that holds a task launch's delivery, and the machine starts one that holds no task", started, tc.taskLaunch, tc.starts)
			}
		})
	}
}

// A start that the roster's pass handed back to the machine (AnswerTaskStart) is made exactly once after its launch
// waits, for an exact task claim that holds no task of its own (the worker of a by-command start row, which gives it no
// task, say) (INFRA-10393). The launch waits for its pod's update round, or for the end of the hour that its failed
// launches fill, and the machine tries it again after the wait. That retry is not a start anybody asked for, yet the
// roster's pass has already said that it starts nothing for the claim, so the retry must start the claim, and the start
// row that asked must stay open until a process starts (TaskStartWait). The test fails while the retry goes back
// through the task gate, which asks the roster for nothing because nobody asked for the retry: the claim then stays
// launching with no process, and nothing starts it.
func TestAHandedBackStartThatWaitsStartsOnceAfterTheWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		claim  func() Claim
		spawns []fake.SpawnResult
		waited int
		wait   func(h *harness) (time.Duration, bool)
	}{
		{name: "the launch waits for its pod's update round", claim: queuedClaim, waited: 1, wait: podRoundRetryWait,
			spawns: []fake.SpawnResult{{Err: fmt.Errorf("launch %s: %w", testToken, runtime.ErrAwaitingPodRound)}}},
		{name: "the launch waits out the hour that its failed launches fill", claim: queuedWithinTheHour, wait: launchFailureHoldWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _ := refusingHarness(t, tc.claim(), func(h *harness) {
				windowLimits(&h.deps)
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
				h.deps.TaskStartDue = func(Claim, func()) {}
			})
			h.rt.ScriptSpawn(tc.spawns...)
			h.m.mu.Lock()
			h.m.taskStartAsked = &askedTaskStart{requested: true, cause: "a by-command start row's retry"}
			h.m.mu.Unlock()

			still, err := h.m.AnswerTaskStart(h.ctx, false)
			waiting := h.claim()
			wait, waits := tc.wait(h)
			if launchesOf(h) != tc.waited || waiting.Locator != nil || !waits {
				t.Fatalf("the premise: the handed-back start = (%t, %v) made %d launch attempts, and the claim is %s over %+v and waits %t; "+
					"want %d attempts, no process and the launch's wait", still, err, launchesOf(h), waiting.State, waiting.Locator, waits, tc.waited)
			}
			if err := h.m.TaskStartWait(); err == nil {
				t.Errorf("while the handed-back start waits (the claim is %s with no process), TaskStartWait = nil; want the start row kept open until a process starts",
					waiting.State)
			}

			h.advance(wait)

			c := h.claim()
			if launchesOf(h) != tc.waited+1 || c.Locator == nil {
				t.Fatalf("after the wait (%s) the handed-back start made %d launch attempts in all, and the claim is %s over %+v; want exactly one more attempt "+
					"and a process: the start the roster's pass handed back was lost on its launch wait", wait, launchesOf(h), c.State, c.Locator)
			}
			if err := h.m.TaskStartWait(); err != nil {
				t.Fatalf("after the start TaskStartWait = %v; want nil: the start row finishes once a process started", err)
			}
			// Duplicates: a later answer of the roster's pass finds no ask, and starts nothing more.
			if still, err := h.m.AnswerTaskStart(h.ctx, false); still || err != nil || launchesOf(h) != tc.waited+1 {
				t.Fatalf("a later answer of the roster's pass = (%t, %v) with %d launch attempts in all; want (false, nil) and %d attempts",
					still, err, launchesOf(h), tc.waited+1)
			}
		})
	}
}

// A start that the roster's pass handed back to the machine (AnswerTaskStart) and whose launch waits is kept, and made
// once, when a later pass answers it again during the wait (INFRA-10393). The roster's pass keeps an ask whose answer
// returned an error (answerTaskStarts), as the answer of a handed-back start whose launch waits can, so the next pass
// answers the same start again. That answer must launch nothing and keep the start standing (TaskStartWait), since the
// machine's retry after the wait makes it (handedBackLaunchUnderWay), and the retry must then make the start exactly
// once. The sibling test TestAHandedBackStartThatWaitsStartsOnceAfterTheWait has no second answer. The round-6 tester
// found this gap with a probe, which this test reuses. The test fails while a later answer during the wait goes past
// the early return for a handed-back launch under way.
func TestAHandedBackStartAnsweredAgainWhileItsLaunchWaitsIsMadeOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		claim  func() Claim
		spawns []fake.SpawnResult
		waited int
		wait   func(h *harness) (time.Duration, bool)
	}{
		{name: "the launch waits for its pod's update round", claim: queuedClaim, waited: 1, wait: podRoundRetryWait,
			spawns: []fake.SpawnResult{{Err: fmt.Errorf("launch %s: %w", testToken, runtime.ErrAwaitingPodRound)}}},
		{name: "the launch waits out the hour that its failed launches fill", claim: queuedWithinTheHour, wait: launchFailureHoldWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _ := refusingHarness(t, tc.claim(), func(h *harness) {
				windowLimits(&h.deps)
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
				h.deps.TaskStartDue = func(Claim, func()) {}
			})
			h.rt.ScriptSpawn(tc.spawns...)
			h.m.mu.Lock()
			h.m.taskStartAsked = &askedTaskStart{requested: true, cause: "a by-command start row's retry"}
			h.m.mu.Unlock()

			still, err := h.m.AnswerTaskStart(h.ctx, false)
			wait, waits := tc.wait(h)
			if c := h.claim(); launchesOf(h) != tc.waited || c.Locator != nil || !waits || h.m.TaskStartWait() == nil {
				t.Fatalf("the premise: the handed-back start = (%t, %v) made %d launch attempts, and the claim is %s over %+v, waits %t, and "+
					"TaskStartWait = %v; want %d attempts, no process, the launch's wait and the start standing", still, err, launchesOf(h),
					c.State, c.Locator, waits, h.m.TaskStartWait(), tc.waited)
			}

			again, err := h.m.AnswerTaskStart(h.ctx, false)
			if c := h.claim(); again || err != nil || launchesOf(h) != tc.waited || c.Locator != nil || h.m.TaskStartWait() == nil {
				t.Fatalf("a later pass's answer while the handed-back launch waits = (%t, %v); the claim made %d launch attempts, is %s over "+
					"%+v, and TaskStartWait = %v; want (false, nil), no new attempt, no process and the start still standing",
					again, err, launchesOf(h), c.State, c.Locator, h.m.TaskStartWait())
			}

			h.advance(wait)

			c := h.claim()
			if launchesOf(h) != tc.waited+1 || c.Locator == nil {
				t.Fatalf("after the wait (%s) the handed-back start made %d launch attempts in all, and the claim is %s over %+v; want exactly "+
					"one more attempt and a process: the later pass's answer during the wait lost the start", wait, launchesOf(h), c.State,
					c.Locator)
			}
			if err := h.m.TaskStartWait(); err != nil {
				t.Fatalf("after the start TaskStartWait = %v; want nil: the start row finishes once a process started", err)
			}
		})
	}
}

// A start that the roster's pass handed back to the machine (AnswerTaskStart) ends when an end that the machine makes
// on its own ends the launch that waits for it (INFRA-10393). Here the launch waits for its pod's update round, and the
// tree's cleanup is reserved before the retry: the retry's launch check refuses it, and the machine ends the claim's
// session for the tree's close (relaunchRefused), which queues the claim and arms nothing. Such an end does not drop the
// start (dropTaskStartAsk is for an end that a request makes), so the end of the machine's section drops it
// (endHandedBackStart): the start no longer stands, and a later pass of the roster over the issue finds no ask and
// answers nothing. The test fails while the machine keeps the start after that end: the later pass's answer then tries
// the launch again, and the machine keeps the start for the pass after it.
func TestAHandedBackStartEndsWithTheWaitingLaunchThatTheMachineEnds(t *testing.T) {
	t.Parallel()
	store := &lifecycleStore{}
	h, _ := refusingHarness(t, queuedClaim(), func(h *harness) {
		store.memStore = h.store
		h.deps.Store = store
		h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
		h.deps.TaskStartDue = func(Claim, func()) {}
	})
	h.rt.ScriptSpawn(fake.SpawnResult{Err: fmt.Errorf("launch %s: %w", testToken, runtime.ErrAwaitingPodRound)})
	h.m.mu.Lock()
	h.m.taskStartAsked = &askedTaskStart{requested: true, cause: "a by-command start row's retry"}
	h.m.mu.Unlock()

	still, err := h.m.AnswerTaskStart(h.ctx, false)
	if c := h.claim(); launchesOf(h) != 1 || c.State != StateLaunching || c.Locator != nil || h.m.TaskStartWait() == nil {
		t.Fatalf("the premise: the handed-back start = (%t, %v) made %d launch attempts, and the claim is %s over %+v, and TaskStartWait = %v; "+
			"want 1 attempt, launching with no process and the start standing", still, err, launchesOf(h), c.State, c.Locator, h.m.TaskStartWait())
	}

	store.reserved = true
	h.advance(podRoundRetry)
	closed := len(h.records.of("supervise: the tree's cleanup is reserved and the retired process is stopped; ending the claim's session for the tree's close"))
	if c := h.claim(); launchesOf(h) != 1 || c.State != StateQueued || c.Locator != nil || closed != 1 {
		t.Fatalf("the premise: after the retry over the reserved cleanup the claim made %d launch attempts in all, is %s over %+v, and logged "+
			"%d ends for the tree's close; want no new attempt, queued with no process, and one end", launchesOf(h), c.State, c.Locator, closed)
	}

	h.m.mu.Lock()
	kept := h.m.taskStartAsked
	h.m.mu.Unlock()
	still, err = h.m.AnswerTaskStart(h.ctx, false)
	if kept != nil || still || err != nil || launchesOf(h) != 1 || h.m.TaskStartWait() != nil {
		t.Fatalf("after the machine ended the waiting launch it keeps the start %+v, a later pass's answer = (%t, %v), the claim made %d "+
			"launch attempts in all, and TaskStartWait = %v; want no start kept, (false, nil), no new attempt and no start standing",
			kept, still, err, launchesOf(h), h.m.TaskStartWait())
	}
}

// A start that the roster's pass handed back to the machine (AnswerTaskStart) is made exactly once when the wake pacing
// holds its launch, also for a task worker whose process died (INFRA-10393). The death of an exact task claim's process
// queues the claim over its ended process for the roster (taskProcessDied); a start row's retry then asks the roster for
// a start, and the roster's pass hands it back. Another claim has just taken the pacing's turn, so the launch waits for
// the next turn, and the start row that asked must stay open while it waits (TaskStartWait). At the turn the launch
// runs once, or waits for its pod's update round and runs after it. The control is a queued worker with no process:
// its waiting launch is written launching, and the turn runs it. The test fails while the launch held for a worker
// queued over its ended process leaves the worker queued: the turn of a queued claim runs only a task process start
// that the roster's pass makes (taskStartTurn), so the handed-back start is never made, and the start row waits for
// ever. The tester of round 6 found this with a probe, which this test reuses.
func TestAHandedBackStartWhoseLaunchWaitsForItsWakeTurnStartsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		dead, podRound bool
	}{
		{name: "a worker whose process died, the launch at the wake's turn starts", dead: true},
		{name: "a worker whose process died, the launch at the wake's turn waits for its pod's update round", dead: true, podRound: true},
		{name: "control: a queued worker with no process, the launch at the wake's turn starts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var exact atomic.Bool
			h := pacedHarness(t, wakeRate, func(d *Deps) {
				d.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
					return exact.Load() && token == testToken, nil
				}
				d.TaskStartDue = func(Claim, func()) {}
			})
			if tc.dead {
				h.reach(StateIdle)
				exact.Store(true)
				if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err != nil {
					t.Logf("the death: %v", err)
				}
				h.advance(testLaunchBackoff)
				// The worker's own launch spent the pacing's turn: a turn comes free again before the claim ahead takes it.
				h.advance(2 * wakeInterval)
			}
			exact.Store(true)
			waiting := h.claim()
			ended := waiting.Locator != nil && !waiting.ProcessEndedAt().IsZero()
			if waiting.State != StateQueued || waiting.Pending != nil || ended != tc.dead || !tc.dead && waiting.Locator != nil {
				t.Fatalf("the premise: the worker is %s over %+v, its process ended at %s, holding %+v; want it queued, holding no task, over its ended "+
					"process (%t)", waiting.State, waiting.Locator, waiting.ProcessEndedAt(), waiting.Pending, tc.dead)
			}
			ahead := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.mustPostTo(ahead, RequestSpawn{Claim: secondToken})
			if h.starts(secondToken) != 1 {
				t.Fatalf("the premise: the claim ahead made %d starts; want 1, which takes the pacing's turn", h.starts(secondToken))
			}
			before := h.starts(testToken)
			if tc.podRound {
				refusal := fake.SpawnResult{Err: fmt.Errorf("launch %s: %w", testToken, runtime.ErrAwaitingPodRound)}
				if waiting.Session != "" {
					h.rt.ScriptResume(refusal)
				} else {
					h.rt.ScriptSpawn(refusal)
				}
			}
			h.m.mu.Lock()
			h.m.taskStartAsked = &askedTaskStart{requested: true, cause: "a by-command start row's retry"}
			h.m.mu.Unlock()

			still, err := h.m.AnswerTaskStart(h.ctx, false)
			held, c := h.m.View().WakeWaiting, h.claim()
			if h.starts(testToken) != before || held == nil {
				t.Fatalf("the premise: the handed-back start = (%t, %v) made %d launch attempts, and its wake is %+v (the worker is %s over %+v); "+
					"want no launch yet, its launch held by the wake pacing", still, err, h.starts(testToken)-before, held, c.State, c.Locator)
			}
			if err := h.m.TaskStartWait(); err == nil {
				t.Errorf("while the wake pacing holds the launch of the handed-back start (the worker is %s over %+v), TaskStartWait = nil; "+
					"want the start standing, so that the start row that asked stays open", c.State, c.Locator)
			}

			live := func(c Claim) bool { return c.Locator != nil && c.ProcessEndedAt().IsZero() }
			for step := 0; step < 24 && !live(h.claim()); step++ {
				h.advance(wakeInterval)
			}
			c, want := h.claim(), 1
			if tc.podRound {
				want = 2
			}
			if h.starts(testToken)-before != want || !live(c) {
				t.Fatalf("after the wake's turn and the waits after it the handed-back start made %d launch attempts, and the worker is %s over %+v, "+
					"its process ended at %s; want %d attempts and a running process: the start the roster's pass handed back was lost while the "+
					"wake pacing held its launch", h.starts(testToken)-before, c.State, c.Locator, c.ProcessEndedAt(), want)
			}
			if err := h.m.TaskStartWait(); err != nil {
				t.Fatalf("after the start TaskStartWait = %v; want nil: the start row finishes once a process started", err)
			}
		})
	}
}

// A start of a task worker whose process died, by a start row that gives it a task of its own, is made exactly once
// when the wake pacing holds its launch (INFRA-10393). The death queues the worker over its ended process
// (taskProcessDied); the start row then gives it its task and starts it (RequestDeliver, RequestSpawn), and the machine
// makes that launch itself, as it makes the launch of every worker that holds a task of its own. Another claim has just
// taken the pacing's turn, so the launch waits for the next turn. The control is the same start when the pacing lets
// it out at once. The test fails while the launch held for a worker queued over its ended process leaves the worker
// queued, as TestAHandedBackStartWhoseLaunchWaitsForItsWakeTurnStartsOnce does for a start that the roster's pass
// hands back. The tester of round 6 found this with a probe, which this test reuses.
func TestADeadWorkersStartWithATaskOfItsOwnWhoseLaunchWaitsForItsWakeTurnStartsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "the wake pacing holds the launch until its next turn", held: true},
		{name: "control: the wake pacing lets the launch out at once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var exact atomic.Bool
			h := pacedHarness(t, wakeRate, func(d *Deps) {
				d.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
					return exact.Load() && token == testToken, nil
				}
				d.TaskStartDue = func(Claim, func()) {}
			})
			h.reach(StateIdle)
			exact.Store(true)
			if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err != nil {
				t.Logf("the death: %v", err)
			}
			h.advance(testLaunchBackoff)
			dead := h.claim()
			if dead.State != StateQueued || dead.Locator == nil || dead.ProcessEndedAt().IsZero() || dead.Pending != nil {
				t.Fatalf("the premise: after the death the worker is %s over %+v, its process ended at %s, holding %+v; want it queued over its "+
					"ended process, holding no task", dead.State, dead.Locator, dead.ProcessEndedAt(), dead.Pending)
			}
			// The worker's own launch spent the pacing's turn: a turn comes free again before the claim ahead takes it.
			h.advance(2 * wakeInterval)
			if tc.held {
				ahead := h.machineFor(wakeClaim(secondToken, StateQueued))
				h.mustPostTo(ahead, RequestSpawn{Claim: secondToken})
				if h.starts(secondToken) != 1 {
					t.Fatalf("the premise: the claim ahead made %d starts; want 1, which takes the pacing's turn", h.starts(secondToken))
				}
			}
			before := h.starts(testToken)
			err := h.handle(RequestDeliver{Claim: h.token, ID: "start-row-1", Task: "Check the release notes.", Reason: "a start row's task"})
			if err == nil {
				err = h.handle(RequestSpawn{Claim: h.token})
			}
			held, c := h.m.View().WakeWaiting, h.claim()
			t.Logf("the start: %v; %d launch attempts; the worker is %s over %+v holding %+v, its wake %+v", err, h.starts(testToken)-before,
				c.State, c.Locator, c.Pending, held)
			if tc.held && (h.starts(testToken) != before || held == nil) {
				t.Fatalf("the premise: the start made %d launch attempts, and its wake is %+v; want no launch yet, its launch held by the wake pacing",
					h.starts(testToken)-before, held)
			}

			live := func(c Claim) bool { return c.Locator != nil && c.ProcessEndedAt().IsZero() }
			for step := 0; step < 24 && !live(h.claim()); step++ {
				h.advance(wakeInterval)
			}
			c = h.claim()
			if h.starts(testToken)-before != 1 || !live(c) {
				t.Fatalf("after the wake's turn the start of the worker queued over its ended process made %d launch attempts, and the worker is %s "+
					"over %+v, its process ended at %s, its wake %+v; want one attempt and a running process", h.starts(testToken)-before, c.State,
					c.Locator, c.ProcessEndedAt(), h.m.View().WakeWaiting)
			}
		})
	}
}

// A task worker that dies holding a task of its own is started again by its machine exactly once, also when the wake
// pacing holds that relaunch (INFRA-10393). The death of such a worker goes to the machine's death relaunch (died), not
// to the roster: the roster's pass starts a worker that holds a task of its own only for a role that an agent program
// runs. Another claim has just taken the pacing's turn, so the relaunch waits for the next turn. The control is the
// same death when the pacing lets the relaunch out at once. The test fails while a relaunch held by the pacing for a
// worker over its ended process never runs, as a held start of a worker queued over its ended process did
// (TestADeadWorkersStartWithATaskOfItsOwnWhoseLaunchWaitsForItsWakeTurnStartsOnce).
func TestATaskWorkerThatDiesHoldingItsOwnTaskStartsOnceWhenThePacingHoldsItsRelaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "the wake pacing holds the relaunch until its next turn", held: true},
		{name: "control: the wake pacing lets the relaunch out at once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var exact atomic.Bool
			h := pacedHarness(t, wakeRate, func(d *Deps) {
				d.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
					return exact.Load() && token == testToken, nil
				}
				d.TaskStartDue = func(Claim, func()) {}
			})
			h.reach(StateIdle)
			exact.Store(true)
			if err := h.handle(RequestDeliver{Claim: h.token, ID: "start-row-1", Task: "Check the release notes.", Reason: "a start row's task"}); err != nil {
				t.Fatalf("the premise: the start row's task to the idle worker: %v", err)
			}
			if c := h.claim(); !holdsMachineTask(c.Pending) || c.Locator == nil || !c.ProcessEndedAt().IsZero() {
				t.Fatalf("the premise: the worker is %s over %+v, its process ended at %s, holding %+v; want a running process that holds the "+
					"start row's task", c.State, c.Locator, c.ProcessEndedAt(), c.Pending)
			}
			// The worker's own launch spent the pacing's turn: a turn comes free again before the claim ahead takes it.
			h.advance(2 * wakeInterval)
			if tc.held {
				ahead := h.machineFor(wakeClaim(secondToken, StateQueued))
				h.mustPostTo(ahead, RequestSpawn{Claim: secondToken})
				if h.starts(secondToken) != 1 {
					t.Fatalf("the premise: the claim ahead made %d starts; want 1, which takes the pacing's turn", h.starts(secondToken))
				}
			}
			before := h.starts(testToken)
			if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err != nil {
				t.Logf("the death: %v", err)
			}
			h.advance(testLaunchBackoff)
			held, c := h.m.View().WakeWaiting, h.claim()
			t.Logf("after the death: %d launch attempts; the worker is %s over %+v, its process ended at %s, holding %+v, its wake %+v",
				h.starts(testToken)-before, c.State, c.Locator, c.ProcessEndedAt(), c.Pending, held)
			if tc.held && (h.starts(testToken) != before || held == nil) {
				t.Fatalf("the premise: after the death the worker made %d launch attempts, and its wake is %+v; want no launch yet, its relaunch "+
					"held by the wake pacing", h.starts(testToken)-before, held)
			}

			live := func(c Claim) bool { return c.Locator != nil && c.ProcessEndedAt().IsZero() }
			for step := 0; step < 24 && !live(h.claim()); step++ {
				h.advance(wakeInterval)
			}
			c = h.claim()
			if h.starts(testToken)-before != 1 || !live(c) {
				t.Fatalf("after the wake's turn the relaunch of the worker that died holding its own task made %d launch attempts, and the worker "+
					"is %s over %+v, its process ended at %s, holding %+v, its wake %+v; want one attempt and a running process",
					h.starts(testToken)-before, c.State, c.Locator, c.ProcessEndedAt(), c.Pending, h.m.View().WakeWaiting)
			}
		})
	}
}

// A task worker that dies holding a task of its own is started exactly once when the task roster's pass starts it while
// the machine's own relaunch of it waits (INFRA-10393). The death goes to the machine's death relaunch (died), and the
// roster's pass also starts such a worker for a role that an agent program runs: it finds a worker over its ended
// process. Here the relaunch waits because the read of the claim's bound reports failed, so it is tried again at the
// probe interval (retryLaunchAtProbe): the claim is launching over its ended process, and the relaunch is armed. Two
// guards stop a second start. The roster's start writes the claim's next generation, so the armed relaunch's timer,
// which carries the generation it was armed in, is dropped as stale when it fires (fence). The roster's start also lets
// the ended process go (letGo in startTaskProcess), which disarms the relaunch. The control is the same death with no
// start of the roster's: the armed relaunch starts the worker once. The test fails only while both guards are gone: at
// the probe interval the armed relaunch then starts the worker a second time, over the process that the roster started.
func TestTheRostersStartOfAWorkerWhoseDeathRelaunchWaitsStartsItOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		roster bool
	}{
		{name: "the roster's pass starts the worker while its relaunch waits", roster: true},
		{name: "control: nothing else starts the worker, and its relaunch starts it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var exact, failReports atomic.Bool
			h, _ := refusingHarness(t, queuedClaim(), func(h *harness) {
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
					return exact.Load() && token == testToken, nil
				}
				h.deps.TaskStartDue = func(Claim, func()) {}
				h.deps.RetireBoundReports = func(context.Context, Claim) (ReportRetirement, error) {
					if failReports.CompareAndSwap(true, false) {
						return ReportRetirement{}, errBoom
					}
					return ReportRetirement{}, nil
				}
			})
			h.reach(StateIdle)
			exact.Store(true)
			if err := h.handle(RequestDeliver{Claim: h.token, ID: "start-row-1", Task: "Check the release notes.", Reason: "a start row's task"}); err != nil {
				t.Fatalf("the premise: the start row's task to the idle worker: %v", err)
			}
			if c := h.claim(); !holdsMachineTask(c.Pending) || c.Locator == nil || !c.ProcessEndedAt().IsZero() {
				t.Fatalf("the premise: the worker is %s over %+v, its process ended at %s, holding %+v; want a running process that holds the "+
					"start row's task", c.State, c.Locator, c.ProcessEndedAt(), c.Pending)
			}

			before := launchesOf(h)
			failReports.Store(true)
			if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err != nil {
				t.Logf("the death: %v", err)
			}
			h.m.mu.Lock()
			armed := h.m.relaunch != nil
			h.m.mu.Unlock()
			if dead := h.claim(); failReports.Load() || launchesOf(h) != before || dead.State != StateLaunching || dead.Locator == nil ||
				dead.ProcessEndedAt().IsZero() || !armed {
				t.Fatalf("the premise: after the death the read of the bound reports was not asked (%t), the worker made %d launch attempts, and is "+
					"%s over %+v, its process ended at %s, its relaunch armed %t; want the read failed, no attempt, launching over its ended process "+
					"and the relaunch armed", failReports.Load(), launchesOf(h)-before, dead.State, dead.Locator, dead.ProcessEndedAt(), armed)
			}
			if tc.roster {
				if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil {
					t.Fatalf("the premise: the roster's start of the worker: %v", err)
				}
				if launchesOf(h) != before+1 {
					t.Fatalf("the premise: the roster's start made %d launch attempts; want 1", launchesOf(h)-before)
				}
			}

			h.advance(testProbe)

			if c := h.claim(); launchesOf(h)-before != 1 || c.Locator == nil || !c.ProcessEndedAt().IsZero() {
				t.Fatalf("after the probe interval the worker that died holding its own task made %d launch attempts (the roster started it: %t), "+
					"and is %s over %+v, its process ended at %s; want one attempt and a running process", launchesOf(h)-before, tc.roster,
					c.State, c.Locator, c.ProcessEndedAt())
			}
		})
	}
}

// An end of the claim's session while a start that the roster's pass handed back to the machine (AnswerTaskStart)
// waits for its launch leaves no standing ask (INFRA-10393). The daemon ends the session (RequestEnd, as an
// end_session row, a lingering or moved tree, a pause or a project release ends it), and the end clears the launch's
// retry (ended, letGo): nothing makes the start any more, and the pass has already answered it. So the start must
// stand no more, or the start row that asked, and every later start row of the claim, waits for it for ever
// (TaskStartWait), and the end must start nothing. The launch waits for its pod's update round, or for the end of the
// hour that its failed launches fill. The control has no end: the retry after the wait makes the start, and the ask
// ends. The test fails while a handed-back start stands after an end, with nothing to make it.
func TestAnEndWhileAHandedBackStartWaitsLeavesNoStandingAsk(t *testing.T) {
	t.Parallel()
	podRound := []fake.SpawnResult{{Err: fmt.Errorf("launch %s: %w", testToken, runtime.ErrAwaitingPodRound)}}
	for _, tc := range []struct {
		name   string
		claim  func() Claim
		spawns []fake.SpawnResult
		waited int
		wait   func(h *harness) (time.Duration, bool)
		end    bool
	}{
		{name: "the daemon ends the claim's session while the launch waits for its pod's update round", claim: queuedClaim, spawns: podRound,
			waited: 1, wait: podRoundRetryWait, end: true},
		{name: "the daemon ends the claim's session while the launch waits out the hour that its failed launches fill", claim: queuedWithinTheHour,
			wait: launchFailureHoldWait, end: true},
		{name: "control: no end while the launch waits for its pod's update round", claim: queuedClaim, spawns: podRound,
			waited: 1, wait: podRoundRetryWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _ := refusingHarness(t, tc.claim(), func(h *harness) {
				windowLimits(&h.deps)
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
				h.deps.TaskStartDue = func(Claim, func()) {}
			})
			h.rt.ScriptSpawn(tc.spawns...)
			h.m.mu.Lock()
			h.m.taskStartAsked = &askedTaskStart{requested: true, cause: "a by-command start row's retry"}
			h.m.mu.Unlock()

			still, err := h.m.AnswerTaskStart(h.ctx, false)
			wait, waits := tc.wait(h)
			if c := h.claim(); launchesOf(h) != tc.waited || c.Locator != nil || !waits || h.m.TaskStartWait() == nil {
				t.Fatalf("the premise: the handed-back start = (%t, %v) made %d launch attempts, the claim is %s over %+v and waits %t, and TaskStartWait = %v; "+
					"want %d attempts, no process, the launch's wait and the ask standing", still, err, launchesOf(h), c.State, c.Locator, waits, h.m.TaskStartWait(), tc.waited)
			}
			if tc.end {
				h.must(RequestEnd{Claim: h.token, Reason: "the daemon ends the idle session"})
				if c := h.claim(); c.State != StateQueued || c.Over || c.StopHolds() {
					t.Fatalf("the premise: after the end the claim is %s, over %t, its stop holding %t; want it queued, not over, with no stop",
						c.State, c.Over, c.StopHolds())
				}
			}

			h.advance(wait)

			h.m.mu.Lock()
			armed, asked := h.m.launchMet(), h.m.taskStartAsked
			h.m.mu.Unlock()
			c, left := h.claim(), h.m.TaskStartWait()
			t.Logf("after the wait: %d launch attempts; the claim %s over %+v; TaskStartWait %v; ask %+v; a retry or wake armed %t",
				launchesOf(h), c.State, c.Locator, left, asked, armed)
			if !tc.end {
				if launchesOf(h) != tc.waited+1 || c.Locator == nil || left != nil {
					t.Fatalf("control: after the wait %d launch attempts, the claim is %s over %+v, and TaskStartWait = %v; want one more attempt, a process and no wait",
						launchesOf(h), c.State, c.Locator, left)
				}
				return
			}
			if left != nil {
				t.Fatalf("after the daemon ended the claim while its handed-back launch waited, the claim is %s with process %+v after %d launch attempts, "+
					"no retry or wake is armed (%t), and TaskStartWait = %v (ask %+v); want no standing ask: nothing makes or answers it, "+
					"so the start row that asked and every later start row of the claim would wait for ever", c.State, c.Locator, launchesOf(h), armed, left, asked)
			}
			if launchesOf(h) != tc.waited || c.Locator != nil {
				t.Fatalf("after the end the claim made %d launch attempts in all and is %s over %+v; want no attempt after the end and no process",
					launchesOf(h), c.State, c.Locator)
			}
		})
	}
}

// An end of an exact task claim's session that acts after the machine asked the task roster for the claim's start
// (askTaskStart), and before the roster's pass answers, ends that start (INFRA-10393). The end is newer than the start:
// an end_session or issue_close row acts only when no start row newer than it has run (workflow.StopActs), and a project
// release or a close of the tree acts on the claim as it is. The claim's session is already ended, so the end changes
// nothing else of the queued claim (endQueuedSession), but the start must stand no more (TaskStartWait), and the roster's
// answer must start nothing. An end that the machine's fences keep from acting leaves the start standing, and the
// roster's answer makes it once, as with no end: an end of another pod's process or an end older than the claim's last
// start row (endFenced), and an end of another start (endNamesAnotherStart). The test fails while an end of the queued
// claim leaves the plain ask standing, and the controls fail while a fenced end drops it.
func TestAnEndBeforeTheRostersAnswerEndsTheStartTheMachineAskedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		end    func(h *harness)
		stands bool
	}{
		{name: "the daemon ends the claim's session, as an end_session row does", end: func(h *harness) {
			h.must(RequestEnd{Claim: h.token, Reason: "the workflow ends the session"})
		}},
		{name: "the project release's end", end: func(h *harness) {
			h.must(RequestEnd{Claim: h.token, ProjectRelease: true, Reason: "the project release's bound passed"})
		}},
		{name: "the workflow's close of the issue", end: func(h *harness) { h.must(RequestIssueClose{Claim: h.token}) }},
		{name: "the workflow's close of the tree", end: func(h *harness) { h.must(RequestTreeClose{Claim: h.token}) }},
		{name: "control: an end of another pod's process", stands: true, end: func(h *harness) {
			h.must(RequestEnd{Claim: h.token, PodUID: "pod-of-another-launch", Reason: "the workflow ends the session"})
		}},
		{name: "control: an end older than the claim's last start row", stands: true, end: func(h *harness) {
			h.must(RequestEnd{Claim: h.token, StartRow: 41, Reason: "the workflow ends the session"})
		}},
		{name: "control: an end of another start", stands: true, end: func(h *harness) {
			h.must(RequestEnd{Claim: h.token, StartAttempt: "another-start", Reason: "the workflow ends the session"})
		}},
		{name: "control: no end", stands: true, end: func(*harness) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, asks := askingHarness(t)
			h.m.mu.Lock()
			h.m.claim.LastStartRow = 42
			err := h.m.launchGated(h.ctx, false, false, true, nil, "a start row's retry", false)
			asked := h.m.taskStartAsked
			h.m.mu.Unlock()
			if err != nil || asks.Load() != 1 || asked == nil || asked.handedBack || h.m.TaskStartWait() == nil || launchesOf(h) != 0 {
				t.Fatalf("the premise: the requested start returned %v, asked the roster %d times, keeps %+v, waits %v and made %d launches; "+
					"want one plain ask kept and standing, and no launch", err, asks.Load(), asked, h.m.TaskStartWait(), launchesOf(h))
			}

			tc.end(h)
			c, left := h.claim(), h.m.TaskStartWait()
			if c.State != StateQueued || c.Locator != nil || c.StopHolds() {
				t.Fatalf("the premise: after the end the claim is %s over %+v, its stop holding %t; want it queued with no process and no stop",
					c.State, c.Locator, c.StopHolds())
			}
			still, err := h.m.AnswerTaskStart(h.ctx, false)
			c = h.claim()
			t.Logf("after the end: TaskStartWait %v; the roster's answer = (%t, %v); %d launch attempts; the claim %s over %+v",
				left, still, err, launchesOf(h), c.State, c.Locator)
			if tc.stands {
				if left == nil || launchesOf(h) != 1 || c.Locator == nil {
					t.Fatalf("control: after an end that does not act, TaskStartWait = %v, the roster's answer = (%t, %v) made %d launch attempts, and the claim is "+
						"%s over %+v; want the start standing and made once", left, still, err, launchesOf(h), c.State, c.Locator)
				}
				return
			}
			if left != nil || still || launchesOf(h) != 0 || c.Locator != nil {
				t.Fatalf("after an end newer than the start the machine asked the roster for, TaskStartWait = %v, and the roster's answer = (%t, %v) made %d launch "+
					"attempts (the claim is %s over %+v); want no standing start and no launch: the end ended the start", left, still, err, launchesOf(h), c.State, c.Locator)
			}
		})
	}
}

// An end of the session of a queued exact task claim whose boot relaunch is owed ends the start that the machine asked
// the task roster for (INFRA-10393). Such an end goes to endSession, not to the queued claim's end (endQueuedSession
// reads the owed boot relaunch and hands the end on), so endSession must drop the ask too, after its fences, and the
// roster's answer must start nothing. The controls: an end of another pod's process is fenced and leaves the start
// standing, and the roster's answer makes it once, as with no end. The round-6 tester found this gap with a probe,
// which this test reuses. The test fails while endSession keeps the ask, and the fenced control fails while endSession
// drops the ask before its fences.
func TestAnEndOfAQueuedClaimOwedABootRelaunchEndsTheStartTheMachineAskedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		end    func(h *harness)
		stands bool
	}{
		{name: "the daemon ends the claim's session", end: func(h *harness) {
			h.must(RequestEnd{Claim: h.token, Reason: "the workflow ends the session"})
		}},
		{name: "control: an end of another pod's process", stands: true, end: func(h *harness) {
			_ = h.handle(RequestEnd{Claim: h.token, PodUID: "pod-of-another-launch", Reason: "the workflow ends the session"})
		}},
		{name: "control: no end", stands: true, end: func(*harness) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := queuedClaim()
			c.Generation, c.BootRelaunchOwed = 1, true
			asks := &atomic.Int32{}
			h, _ := refusingHarness(t, c, func(h *harness) {
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
				h.deps.TaskStartDue = func(Claim, func()) { asks.Add(1) }
			})
			h.m.mu.Lock()
			h.m.claim.LastStartRow = 42
			err := h.m.launchGated(h.ctx, false, false, true, nil, "a start row's retry", false)
			asked := h.m.taskStartAsked
			h.m.mu.Unlock()
			stored, found, rerr := h.store.ReadClaim(h.ctx, h.token)
			if err != nil || asks.Load() != 1 || asked == nil || asked.handedBack || h.m.TaskStartWait() == nil || launchesOf(h) != 0 ||
				rerr != nil || !found || !stored.BootRelaunchOwed || stored.State != StateQueued {
				t.Fatalf("the premise: the requested start returned %v, asked the roster %d times, keeps %+v, waits %v and made %d launches; "+
					"the stored claim is %s, boot relaunch owed %t (found %t, %v); want one plain ask kept and standing, no launch and the "+
					"boot relaunch owed", err, asks.Load(), asked, h.m.TaskStartWait(), launchesOf(h), stored.State, stored.BootRelaunchOwed,
					found, rerr)
			}

			tc.end(h)
			after, left := h.claim(), h.m.TaskStartWait()
			// An end that goes past endSession's fences ends the session (ended), and that end writes the boot relaunch as no
			// longer owed. The machine's mark of the cancel (BootRelaunchCancelled) is in memory only, and the end's own write
			// clears it (writeClaim), so the premise reads the stored claim.
			stored, found, rerr = h.store.ReadClaim(h.ctx, h.token)
			if !tc.stands && (rerr != nil || !found || stored.BootRelaunchOwed) {
				t.Fatalf("the premise: the end did not reach endSession: the stored claim is %s, its boot relaunch owed %t (found %t, %v); "+
					"the claim is %s over %+v", stored.State, stored.BootRelaunchOwed, found, rerr, after.State, after.Locator)
			}
			still, err := h.m.AnswerTaskStart(h.ctx, false)
			done := h.claim()
			t.Logf("after the end: the claim %s, the stored boot relaunch owed %t; TaskStartWait %v; the roster's answer = (%t, %v); %d launch "+
				"attempts; the claim %s over %+v", after.State, stored.BootRelaunchOwed, left, still, err, launchesOf(h), done.State, done.Locator)
			if tc.stands {
				if left == nil || launchesOf(h) != 1 {
					t.Fatalf("control: after an end that does not act, TaskStartWait = %v, and the roster's answer = (%t, %v) made %d launch "+
						"attempts; want the start standing and made once", left, still, err, launchesOf(h))
				}
				return
			}
			if left != nil || launchesOf(h) != 0 {
				t.Fatalf("after an end of the queued claim whose boot relaunch was owed (endSession), TaskStartWait = %v, and the roster's "+
					"answer = (%t, %v) made %d launch attempts; want no standing start and no launch: the end ended the start", left, still,
					err, launchesOf(h))
			}
		})
	}
}

// A daemon's stop of an exact task claim whose session the project release already ended ends the start that the
// machine asked the task roster for, as every other stop does (round-6 review G). The project releaser stops each claim
// it holds with the daemon's stop (projectReleaser.stopHeld), which writes no stop mark, and a start can be asked
// between the release's end of the session and that stop. The stop of such a claim reaches no runtime: it ends the
// claim as stopped at once (stop, Claim.ProjectReleased), so it went past the end that drops the ask (Machine.end), and
// the roster's later answer started the stopped claim. The control is the same stop of a claim that the release did
// not end, which goes through Machine.end. The test fails while the stop of a released claim keeps the ask.
func TestADaemonStopOfAClaimTheProjectReleaseEndedEndsTheStartTheMachineAskedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		released bool
	}{
		{name: "the project release ended the claim's session", released: true},
		{name: "control: the claim's session ended otherwise"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, asks := askingHarness(t)
			h.m.mu.Lock()
			h.m.claim.ProjectReleaseStopped = tc.released
			err := h.m.launchGated(h.ctx, false, false, true, nil, "a start row's retry", false)
			asked, released := h.m.taskStartAsked, h.m.claim.ProjectReleased()
			h.m.mu.Unlock()
			if err != nil || asks.Load() != 1 || asked == nil || h.m.TaskStartWait() == nil || launchesOf(h) != 0 || released != tc.released {
				t.Fatalf("the premise: the requested start returned %v, asked the roster %d times, keeps %+v, waits %v and made %d launches, and the "+
					"claim is released by the project release: %t; want one ask kept and standing, no launch, and the claim released: %t",
					err, asks.Load(), asked, h.m.TaskStartWait(), launchesOf(h), released, tc.released)
			}

			h.must(RequestStop{Claim: h.token, By: AskedByDaemon})
			c, left := h.claim(), h.m.TaskStartWait()
			if c.State != StateQueued || c.Locator != nil || c.StopHolds() || c.ProjectReleased() {
				t.Fatalf("the premise: after the daemon's stop the claim is %s over %+v, its stop holding %t, released %t; want it queued with no "+
					"process, no stop mark and no release mark", c.State, c.Locator, c.StopHolds(), c.ProjectReleased())
			}
			still, err := h.m.AnswerTaskStart(h.ctx, false)
			c = h.claim()
			t.Logf("after the daemon's stop: TaskStartWait %v; the roster's answer = (%t, %v); %d launch attempts; the claim %s over %+v",
				left, still, err, launchesOf(h), c.State, c.Locator)
			if left != nil || still || launchesOf(h) != 0 || c.Locator != nil {
				t.Fatalf("after the daemon stopped the claim, TaskStartWait = %v, and the roster's answer = (%t, %v) made %d launch attempts (the claim "+
					"is %s over %+v); want no standing start and no launch: the stop ended the start", left, still, err, launchesOf(h), c.State, c.Locator)
			}
		})
	}
}

// The first registration on another plugin contract of a process that the machine started for an exact task claim
// that holds no task, such as a start that the task roster's pass handed back, relaunches the claim onto the current
// plugin at once and charges nothing, as a stale registration relaunches any claim (round-6 review J). The relaunch
// replaces the machine's own process, so it goes past the task gate (relaunchFailed): the gate asks the roster for
// nothing for a relaunch that nobody asked for, and the machine dropped the start it made when the process started.
// Before, nothing was relaunched: the stale process ran on until the registration deadline, which relaunched it and
// charged it as a process that never registered. The control is a claim that is no task claim: its stale registration
// relaunches it at once.
func TestAStaleRegistrationOfAHandedBackStartRelaunchesItOntoTheCurrentPluginAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		notTask bool
	}{
		{name: "a handed-back start of an exact task claim that holds no task"},
		{name: "control: a claim that is no task claim", notTask: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _ := askingHarness(t)
			h.m.mu.Lock()
			h.m.taskStartAsked = &askedTaskStart{requested: true, cause: "a start row's retry"}
			h.m.mu.Unlock()
			still, err := h.m.AnswerTaskStart(h.ctx, false)
			started := h.claim()
			if err != nil || still || launchesOf(h) != 1 || started.Locator == nil || started.Pending != nil || h.m.TaskStartWait() != nil {
				t.Fatalf("the premise: the roster's answer = (%t, %v), %d launch attempts, the claim %s over %+v holding %+v, TaskStartWait %v; want one "+
					"launch of the handed-back start, a process, no task and no ask left", still, err, launchesOf(h), started.State, started.Locator,
					started.Pending, h.m.TaskStartWait())
			}
			h.m.mu.Lock()
			if tc.notTask {
				h.m.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return false, nil }
			}
			h.m.deps.PluginContract, h.m.deps.PluginRelaunchable = 24, true
			h.m.mu.Unlock()

			err = h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
				CapabilityHash: []byte("capability"), PluginContract: 1})
			c := h.claim()
			t.Logf("the stale registration answered %v; %d launch attempts; the claim %s over %+v, launch failures %d, relaunch made for %d",
				err, launchesOf(h), c.State, c.Locator, c.Budgets.LaunchFailures, c.PluginRelaunchFor)
			if err == nil {
				t.Fatalf("the stale registration was not refused; the claim is %s over %+v", c.State, c.Locator)
			}
			if launchesOf(h) != 2 || c.Locator == nil || c.Locator.Incarnation == started.Locator.Incarnation || c.Budgets.LaunchFailures != 0 ||
				c.PluginRelaunchFor != 24 {
				t.Fatalf("after the stale registration of %s the claim made %d launch attempts in all, is %s over %+v with %d launch failures charged, "+
					"and its relaunch was made for contract %d; want a second launch at once, a new process, nothing charged and the relaunch made "+
					"for contract 24", started.Locator.Incarnation, launchesOf(h), c.State, c.Locator, c.Budgets.LaunchFailures, c.PluginRelaunchFor)
			}
		})
	}
}

// A start row waits for a claim whose launch a daemon restart or a rebuild of its machine dropped (launchDropped) until
// the machine decides that launch: a look at the claim's ended process that gets an answer, or else the launch's
// registration deadline. When the process is gone, the look queues the claim, and the row asks for its start (the
// daemon test TestADeadTestersStartRowWhosePacedLaunchADaemonRestartDropsStartsOnce). A row that stopped waiting at a
// look that got no answer (the runtime could not probe, or its answer was uncertain) finished with the claim still
// launching over its ended process; a later look that found the process gone queued the claim with no start asked, so
// the start was lost (round-7 review L-C). A row that waited on while the claim keeps that state would also hold back
// the close of its issue's bundle with no bound, so the registration deadline decides the launch: it queues the claim
// for the task roster, as after the end. The machine decides a claim that holds its own task through a look that finds
// its process gone (died), so the deadline leaves such a claim launching when the looks still get no answer, but it
// ends the row's wait all the same: the claim holds its task, and its machine starts it. Here the first look gets no
// answer, and a second look finds the process gone, or the looks get no answer until the deadline. The control is the
// same machine before the first look: the row waits, with no mark. The test fails while the row stops waiting at a look
// that got no answer, or while it waits on after the machine decided the launch or after the deadline.
func TestAStartRowWaitsForADroppedLaunchUntilTheMachineDecidesIt(t *testing.T) {
	t.Parallel()
	noAnswer := fake.ProbeResult{Err: fmt.Errorf("the runtime is not reachable")}
	uncertain := fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pod does not answer"}
	for _, tc := range []struct {
		name     string
		look     fake.ProbeResult
		deadline bool
		own      bool
	}{
		{name: "the runtime gives no answer, and the next look finds the process gone", look: noAnswer},
		{name: "the runtime's answer is uncertain, and the next look finds the process gone", look: uncertain},
		{name: "the runtime's answers are uncertain until the registration deadline", look: uncertain, deadline: true},
		{name: "the claim holds its own task, and the runtime's answers are uncertain until the registration deadline", look: uncertain,
			deadline: true, own: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			process := &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
				Tmux: &runtime.TmuxLocator{Window: "@77", Pane: "%77"}}
			c := queuedClaim()
			c.State, c.Session, c.Generation, c.Locator = StateLaunching, "ses_kept", 2, process
			c.ProcessEnded = EndedProcess{At: time.Now().UTC(), Generation: 2, Incarnation: process.Incarnation}
			if tc.own {
				c.Pending = &Delivery{ID: "start-row-1", Task: "Check the release notes.", Reason: "a start row's task"}
			}
			h, _ := refusingHarness(t, c, func(h *harness) {
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
				h.deps.TaskStartDue = func(Claim, func()) {}
			})
			built := h.claim()
			if built.State != StateLaunching || built.ProcessEndedAt().IsZero() || built.DeathCharged {
				t.Fatalf("the premise: the built machine holds the claim %s, its process ended at %v, its death charged %t; want it launching "+
					"over its ended process with no death charged", built.State, built.ProcessEndedAt(), built.DeathCharged)
			}
			if err := h.m.TaskStartWaitOf(7); err == nil || h.m.WaitedForTaskStart(7) {
				t.Fatalf("control: before the boot timer's first look, start row 7 waits %v for the claim whose launch the build dropped, and the "+
					"row is marked %t; want a wait with no mark", err, h.m.WaitedForTaskStart(7))
			}

			h.rt.ScriptProbeOf(testToken, tc.look)
			h.advance(testBoot)
			looked, err := h.claim(), h.m.TaskStartWaitOf(7)
			t.Logf("after the boot timer's first look: the claim %s over %+v, its process ended at %v; TaskStartWaitOf(7) = %v; %d probes",
				looked.State, looked.Locator, looked.ProcessEndedAt(), err, len(h.calls("Probe")))
			if len(h.calls("Probe")) != 1 || looked.State != StateLaunching || looked.ProcessEndedAt().IsZero() {
				t.Fatalf("the premise: the boot timer made %d probes, and the claim is %s with its process ended at %v; want one look that "+
					"leaves the claim launching over its ended process", len(h.calls("Probe")), looked.State, looked.ProcessEndedAt())
			}
			if err == nil || h.m.WaitedForTaskStart(7) {
				t.Fatalf("after the boot timer's first look, which got no answer, start row 7 waits %v for the claim, which stays launching "+
					"over its ended process, and the row is marked %t; want a wait with no mark: a row that finished now would leave the "+
					"claim with no start when a later look finds its process gone", err, h.m.WaitedForTaskStart(7))
			}

			if tc.deadline {
				for range 2 * intervals {
					h.rt.ScriptProbeOf(testToken, uncertain)
				}
				for range intervals - 1 {
					h.advance(testBoot)
				}
			} else {
				h.rt.ScriptProbeOf(testToken, fake.ProbeResult{Kind: runtime.Gone})
				h.advance(testBoot)
			}
			decided, err := h.claim(), h.m.TaskStartWaitOf(7)
			t.Logf("after the machine decided the launch (at the registration deadline: %t): the claim %s over %+v, its process ended at %v; "+
				"TaskStartWaitOf(7) = %v; %d probes", tc.deadline, decided.State, decided.Locator, decided.ProcessEndedAt(), err,
				len(h.calls("Probe")))
			want := StateQueued
			if tc.own {
				want = StateLaunching
			}
			if decided.State != want || decided.ProcessEndedAt().IsZero() || err != nil || h.m.WaitedForTaskStart(7) {
				t.Fatalf("after %s the claim (own task %t) is %s with its process ended at %v, start row 7 waits %v, and the row is marked "+
					"%t; want the claim %s over its ended process (queued for the task roster, or left to its machine, which starts a claim "+
					"that holds its own task) and the wait ended with no mark", map[bool]string{true: "the registration deadline",
					false: "the look that found the process gone"}[tc.deadline], tc.own, decided.State, decided.ProcessEndedAt(), err,
					h.m.WaitedForTaskStart(7), want)
			}
		})
	}
}

// A boot look that finds gone the process whose end an exact task claim had already recorded, while the claim is
// launching over that process with no process of its own (a daemon restart or a rebuild of its machine dropped the
// launch, launchDropped), counts that one end a second time. Since main's #20339 a death of a claim that is not ready
// ends as a failed start (taskProcessDied, finishTaskLaunchFailure), so the look charges a second failed launch, and
// a claim whose failed launches then fill the hour waits an hour for its start (the daemon test
// TestADeadTestersStartRowWhosePacedLaunchADaemonRestartDropsStartsOnce). Before #20339 the look charged no budget, but it
// reported the end again as a failed start of the role. The look must charge and report nothing for that end, and
// queue the claim for the task roster, as after the end. A claim that holds a task of its own (a start row's task)
// goes past taskProcessDied to the machine's death relaunch (died), which charges the death and a failed launch
// (round-7 review L-A): for such a claim the look must charge and report nothing either, and start the claim once, as
// the machine makes the start of a claim that holds its own task. The controls are the same claims launching over a
// live process that dies: the start failed, and the look charges it, as main does. The test fails while the look
// counts the recorded end again.
func TestABootLookAtTheRecordedEndOfADroppedLaunchsProcessCountsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		endRecorded bool
		own         bool
	}{
		{name: "the claim launches over the process whose end it recorded", endRecorded: true},
		{name: "the claim holds its own task and launches over the process whose end it recorded", endRecorded: true, own: true},
		{name: "control: the claim launches over a live process, which dies"},
		{name: "control: the claim holds its own task and launches over a live process, which dies", own: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			process := &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
				Tmux: &runtime.TmuxLocator{Window: "@77", Pane: "%77"}}
			c := queuedClaim()
			c.State, c.Session, c.Generation, c.Locator = StateLaunching, "ses_kept", 2, process
			if tc.endRecorded {
				c.ProcessEnded = EndedProcess{At: time.Now().UTC(), Generation: 2, Incarnation: process.Incarnation}
			}
			if tc.own {
				c.Pending = &Delivery{ID: "start-row-1", Task: "Check the release notes.", Reason: "a start row's task"}
			}
			reported := &atomic.Int32{}
			h, _ := refusingHarness(t, c, func(h *harness) {
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
				h.deps.TaskStartDue = func(Claim, func()) {}
				h.deps.RoleFailed = func(RoleFailure) { reported.Add(1) }
			})
			built := h.claim()
			if built.State != StateLaunching || built.ProcessEndedAt().IsZero() == tc.endRecorded || built.DeathCharged ||
				built.Budgets != (Budgets{}) || len(built.LaunchFailureTimes) != 0 || holdsMachineTask(built.Pending) != tc.own {
				t.Fatalf("the premise: the built machine holds the claim %s, its process ended at %v, its death charged %t, budgets %+v, %d "+
					"failed launch times, holding %+v; want it launching, its end recorded %t, nothing charged, and its own task held %t",
					built.State, built.ProcessEndedAt(), built.DeathCharged, built.Budgets, len(built.LaunchFailureTimes), built.Pending,
					tc.endRecorded, tc.own)
			}
			before := launchesOf(h)

			h.rt.ScriptProbeOf(testToken, fake.ProbeResult{Kind: runtime.Gone})
			h.advance(testBoot)
			looked := h.claim()
			t.Logf("after the boot timer's first look: the claim %s over %+v, its process ended at %v, its death charged %t, budgets %+v, "+
				"%d failed launch times, %d failed starts reported; %d launch attempts; %d probes", looked.State, looked.Locator,
				looked.ProcessEndedAt(), looked.DeathCharged, looked.Budgets, len(looked.LaunchFailureTimes), reported.Load(),
				launchesOf(h)-before, len(h.calls("Probe")))
			if len(h.calls("Probe")) != 1 || !tc.own && (looked.State != StateQueued || looked.ProcessEndedAt().IsZero()) {
				t.Fatalf("the premise: the boot timer made %d probes, and the claim is %s with its process ended at %v; want one look "+
					"that finds the process gone and, for a claim that holds no task, queues the claim over its ended process",
					len(h.calls("Probe")), looked.State, looked.ProcessEndedAt())
			}
			if !tc.endRecorded {
				exactly := looked.Budgets.LaunchFailures == 1 && len(looked.LaunchFailureTimes) == 1 && reported.Load() == 1
				charged := looked.Budgets.LaunchFailures+looked.Budgets.Deaths > 0 || len(looked.LaunchFailureTimes) > 0
				if !tc.own && !exactly || tc.own && !charged {
					t.Fatalf("control: the boot look that found the live process gone (own task %t) left budgets %+v and %d failed launch "+
						"times, and reported %d failed starts of the role; want the failed start charged, as main charges it: one launch "+
						"failure, one failed launch time and one report for a claim that holds no task", tc.own, looked.Budgets,
						len(looked.LaunchFailureTimes), reported.Load())
				}
				return
			}
			if looked.Budgets != (Budgets{}) || len(looked.LaunchFailureTimes) != 0 || reported.Load() != 0 || looked.DeathCharged {
				t.Fatalf("the boot look that found gone the process whose end the claim recorded before the look (own task %t) left "+
					"budgets %+v and %d failed launch times in the hour, reported %d failed starts of the role, and charged its death "+
					"%t; want nothing charged or reported: a recorded end was counted when it was recorded", tc.own, looked.Budgets,
					len(looked.LaunchFailureTimes), reported.Load(), looked.DeathCharged)
			}
			if live := looked.Locator != nil && looked.Locator.Incarnation != process.Incarnation && looked.ProcessEndedAt().IsZero(); tc.own &&
				(launchesOf(h)-before != 1 || !live) || !tc.own && launchesOf(h) != before {
				t.Fatalf("the boot look (own task %t) made %d launch attempts, and the claim is %s over %+v, its process ended at %v; want "+
					"one launch and a new process for a claim that holds its own task, which the machine starts, and none for a claim "+
					"that holds no task, which the task roster starts", tc.own, launchesOf(h)-before, looked.State, looked.Locator,
					looked.ProcessEndedAt())
			}
		})
	}
}

// The registration deadline of a launch that a daemon restart or a rebuild of the claim's machine dropped
// (launchDropped) counts nothing for the end of the process that the launch was written over (round-7 tester, F-B).
// The exact task claim holds no task, and it is launching over the process whose end it recorded, with nothing of the
// machine's armed to make the launch. The boot timer's looks at that process get no answer (uncertain), so the claim is
// still in that state at the launch's registration deadline. The task roster holds the claim's process, so the
// deadline ends that process as a failed start (finishTaskLaunchFailure), with no look, since its end is recorded: it
// counts the one end a second time, as the boot look of TestABootLookAtTheRecordedEndOfADroppedLaunchsProcessCountsNothing
// did. The deadline must charge and report nothing, and queue the claim for the task roster, as after the end. The
// control is the same claim launching over a live process whose agent never registers: the deadline ends it as a
// failed start, charged once, as main charges it. The test fails while the deadline counts the recorded end again.
func TestTheRegistrationDeadlineOfADroppedLaunchCountsNothingForTheEndItWasWrittenOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		endRecorded bool
	}{
		{name: "the claim launches over the process whose end it recorded, and the looks get no answer", endRecorded: true},
		{name: "control: the claim launches over a live process whose agent never registers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			process := &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
				Tmux: &runtime.TmuxLocator{Window: "@77", Pane: "%77"}}
			c := queuedClaim()
			c.State, c.Session, c.Generation, c.Locator = StateLaunching, "ses_kept", 2, process
			if tc.endRecorded {
				c.ProcessEnded = EndedProcess{At: time.Now().UTC(), Generation: 2, Incarnation: process.Incarnation}
			}
			reported := &atomic.Int32{}
			h, _ := refusingHarness(t, c, func(h *harness) {
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == testToken, nil }
				h.deps.TaskProcessHeld = func(context.Context, Claim) (bool, error) { return true, nil }
				h.deps.TaskStartDue = func(Claim, func()) {}
				h.deps.RoleFailed = func(RoleFailure) { reported.Add(1) }
			})
			built := h.claim()
			if built.State != StateLaunching || built.ProcessEndedAt().IsZero() == tc.endRecorded || built.DeathCharged ||
				built.Budgets != (Budgets{}) || len(built.LaunchFailureTimes) != 0 {
				t.Fatalf("the premise: the built machine holds the claim %s, its process ended at %v, its death charged %t, budgets %+v and %d "+
					"failed launch times; want it launching, its end recorded %t, and nothing charged", built.State, built.ProcessEndedAt(),
					built.DeathCharged, built.Budgets, len(built.LaunchFailureTimes), tc.endRecorded)
			}
			before := launchesOf(h)
			if tc.endRecorded {
				for range 2 * intervals {
					h.rt.ScriptProbeOf(testToken, fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pod does not answer"})
				}
			}

			for range intervals {
				h.advance(testBoot)
			}
			after := h.claim()
			t.Logf("after the registration deadline: the claim %s over %+v, its process ended at %v, its death charged %t, budgets %+v, %d "+
				"failed launch times, %d failed starts reported, %d launch attempts, %d probes", after.State, after.Locator, after.ProcessEndedAt(),
				after.DeathCharged, after.Budgets, len(after.LaunchFailureTimes), reported.Load(), launchesOf(h)-before, len(h.calls("Probe")))
			if len(h.calls("Probe")) == 0 || after.State != StateQueued || after.ProcessEndedAt().IsZero() {
				t.Fatalf("the premise: the claim's machine made %d probes, and the claim is %s with its process ended at %v; want the boot "+
					"timer's looks, and the claim queued over its ended process by the deadline", len(h.calls("Probe")), after.State,
					after.ProcessEndedAt())
			}
			if !tc.endRecorded {
				if after.Budgets.LaunchFailures != 1 || len(after.LaunchFailureTimes) != 1 {
					t.Fatalf("control: the deadline of the live process that never registered left budgets %+v and %d failed launch times; "+
						"want one launch failure and one failed launch time, as main charges a start that fails", after.Budgets,
						len(after.LaunchFailureTimes))
				}
				return
			}
			if after.Budgets != (Budgets{}) || len(after.LaunchFailureTimes) != 0 || reported.Load() != 0 || after.DeathCharged ||
				launchesOf(h) != before {
				t.Fatalf("the registration deadline of the launch that made no process left budgets %+v, %d failed launch times, %d failed "+
					"starts reported and its death charged %t, and made %d launch attempts; want nothing charged, reported or launched: the "+
					"end was counted when it was recorded, and the task roster starts the claim", after.Budgets, len(after.LaunchFailureTimes),
					reported.Load(), after.DeathCharged, launchesOf(h)-before)
			}
		})
	}
}

// A failed read of the task claim at the registration deadline of a launch that a daemon restart or a rebuild of the
// claim's machine dropped (launchDropped) decides nothing: the deadline arms itself again at the probe interval, and
// the claim stays launching over its ended process. The start row must wait on until that next try decides the
// launch. The deadline ended the row's wait (bootLookOwed) before its read, so a row that ran after the failed read
// finished with the claim still launching over its end (the row takes no action for a launching claim). The
// deadline's next try then queued the claim for the task roster with no start asked, and the start was lost (round-7
// review L-D). The exact task claim holds no task, and the boot timer's looks get no answer. The control is the same
// claim whose read succeeds at the deadline: the deadline queues the claim and ends the wait. The test fails while a
// failed read at the deadline ends the row's wait.
func TestAFailedTaskClaimReadAtTheDeadlineOfADroppedLaunchKeepsItsStartRowWaiting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		readFails bool
	}{
		{name: "the read of the task claim fails at the registration deadline", readFails: true},
		{name: "control: the read of the task claim succeeds at the registration deadline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			process := &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
				Tmux: &runtime.TmuxLocator{Window: "@77", Pane: "%77"}}
			c := queuedClaim()
			c.State, c.Session, c.Generation, c.Locator = StateLaunching, "ses_kept", 2, process
			c.ProcessEnded = EndedProcess{At: time.Now().UTC(), Generation: 2, Incarnation: process.Incarnation}
			failRead := &atomic.Bool{}
			reads := &atomic.Int32{}
			h, _ := refusingHarness(t, c, func(h *harness) {
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
					if failRead.Load() {
						reads.Add(1)
						return false, fmt.Errorf("the store does not answer")
					}
					return token == testToken, nil
				}
				h.deps.TaskStartDue = func(Claim, func()) {}
			})
			built := h.claim()
			if built.State != StateLaunching || built.ProcessEndedAt().IsZero() || built.DeathCharged {
				t.Fatalf("the premise: the built machine holds the claim %s, its process ended at %v, its death charged %t; want it launching "+
					"over its ended process with no death charged", built.State, built.ProcessEndedAt(), built.DeathCharged)
			}
			for range 2*intervals + 2 {
				h.rt.ScriptProbeOf(testToken, fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pod does not answer"})
			}
			for range intervals - 1 {
				h.advance(testBoot)
			}
			if looked, err := h.claim(), h.m.TaskStartWaitOf(7); looked.State != StateLaunching || err == nil || h.m.WaitedForTaskStart(7) {
				t.Fatalf("the premise: before the registration deadline the claim is %s, start row 7 waits %v, and the row is marked %t; want "+
					"the claim launching over its ended process and a wait with no mark, since no look got an answer", looked.State, err,
					h.m.WaitedForTaskStart(7))
			}

			failRead.Store(tc.readFails)
			h.advance(testBoot)
			atDeadline, err := h.claim(), h.m.TaskStartWaitOf(7)
			t.Logf("at the registration deadline (the read fails: %t, %d failed reads): the claim %s over %+v, its process ended at %v; "+
				"TaskStartWaitOf(7) = %v; %d probes", tc.readFails, reads.Load(), atDeadline.State, atDeadline.Locator,
				atDeadline.ProcessEndedAt(), err, len(h.calls("Probe")))
			if !tc.readFails {
				if atDeadline.State != StateQueued || atDeadline.ProcessEndedAt().IsZero() || err != nil || h.m.WaitedForTaskStart(7) {
					t.Fatalf("control: after the deadline whose read succeeded, the claim is %s with its process ended at %v, start row 7 "+
						"waits %v, and the row is marked %t; want the claim queued over its ended process for the task roster and the "+
						"wait ended with no mark", atDeadline.State, atDeadline.ProcessEndedAt(), err, h.m.WaitedForTaskStart(7))
				}
				return
			}
			if reads.Load() == 0 || atDeadline.State != StateLaunching || atDeadline.ProcessEndedAt().IsZero() {
				t.Fatalf("the premise: the deadline made %d failed reads of the task claim, and the claim is %s with its process ended at "+
					"%v; want a failed read that leaves the claim launching over its ended process", reads.Load(), atDeadline.State,
					atDeadline.ProcessEndedAt())
			}
			if err == nil || h.m.WaitedForTaskStart(7) {
				t.Fatalf("after the deadline whose read of the task claim failed, start row 7 waits %v for the claim, which is still launching "+
					"over its ended process, and the row is marked %t; want a wait with no mark: the deadline decided nothing, and a row "+
					"that finished now would leave the claim with no start when the deadline's next try queues it", err,
					h.m.WaitedForTaskStart(7))
			}

			failRead.Store(false)
			h.advance(testProbe)
			decided, err := h.claim(), h.m.TaskStartWaitOf(7)
			t.Logf("after the deadline's next try: the claim %s over %+v, its process ended at %v; TaskStartWaitOf(7) = %v", decided.State,
				decided.Locator, decided.ProcessEndedAt(), err)
			if decided.State != StateQueued || decided.ProcessEndedAt().IsZero() || err != nil || h.m.WaitedForTaskStart(7) {
				t.Fatalf("after the deadline's next try, whose read succeeded, the claim is %s with its process ended at %v, start row 7 waits "+
					"%v, and the row is marked %t; want the claim queued over its ended process for the task roster and the wait ended "+
					"with no mark, so the row's next run asks for the start", decided.State, decided.ProcessEndedAt(), err,
					h.m.WaitedForTaskStart(7))
			}
		})
	}
}

// podRoundRetryWait is the wait of a launch for its pod's update round: the machine tries the launch again after
// podRoundRetry (startWaitsForPodRound).
func podRoundRetryWait(*harness) (time.Duration, bool) { return podRoundRetry, true }

// launchFailureHoldWait is the wait of a launch that its failed launches hold until the end of their hour
// (waitOutLaunchFailures): the claim's view names the end of that hold.
func launchFailureHoldWait(h *harness) (time.Duration, bool) {
	w := h.m.View().WakeWaiting
	if w == nil || w.Kind != WakeLaunchHeld {
		return 0, false
	}
	return w.At.Sub(h.clock.Now()), true
}

// launchesOf counts the launch attempts of the harness's runtime: each spawn and each resume, made or refused.
func launchesOf(h *harness) int { return len(h.calls("Spawn")) + len(h.calls("Resume")) }

// queuedWithinTheHour is a queued claim whose failed launches fill the hour (failedWithinTheHour), as a start row's
// retry leaves an exhausted worker: the retry clears the claim's end and its budgets, and keeps the times of its failed
// launches, which only an operator's retry clears.
func queuedWithinTheHour() Claim {
	c := failedWithinTheHour(failureLimit)
	c.State, c.Budgets = StateQueued, Budgets{}
	c.Failure, c.FailureCause, c.FailedAt = "", "", time.Time{}
	return c
}

// A process start of an exact task claim ends the start that the machine asked the task roster for (askTaskStart),
// on each path that starts a process: the roster's pass starts it (StartTaskProcess), the daemon adopts the process
// of the claim's launch (AdoptTaskProcess), or the machine launches the claim, which took a task of its own meanwhile
// (launchTries). The start was made, so the ask goes at once, not at the roster's answer (INFRA-10393). A process that
// dies before that answer queues the worker for the roster again, and an ask kept until then would stand again: it
// would keep the start row that asked open (TaskStartWait), and at the answer the machine would start the worker a
// second time. A start the roster's pass handed back is also dropped at the end of the section (endHandedBackStart),
// so the test asks with a plain ask. The test fails while a start path keeps the ask.
func TestAProcessStartEndsTheStartTheRosterWasAskedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(h *harness)
		dies  bool
	}{
		{name: "the roster's pass starts the process", dies: true, start: func(h *harness) {
			if err := h.m.StartTaskProcess(h.ctx, "", false, EndsWithIssue, nil); err != nil {
				h.t.Fatalf("the roster's start of the claim's task process: %v", err)
			}
		}},
		{name: "the daemon adopts the process of the claim's launch", dies: true, start: func(h *harness) {
			h.m.mu.Lock()
			h.m.claim.State = StateLaunching
			generation := h.m.claim.Generation
			h.m.mu.Unlock()
			loc := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
				Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
			if err := h.m.AdoptTaskProcess(h.ctx, generation, loc); err != nil {
				h.t.Fatalf("the adoption of the claim's process: %v", err)
			}
		}},
		{name: "the machine launches the claim, which took a task of its own", start: func(h *harness) {
			h.must(RequestDeliver{Claim: h.token, Task: "Check the release notes of LEGION-209.", ID: "operator-1"})
			if launchesOf(h) == 0 {
				h.m.mu.Lock()
				err := h.m.launchGated(h.ctx, false, false, false, nil, "a relaunch of the machine's own", false)
				h.m.unlock()
				if err != nil {
					h.t.Fatalf("the machine's launch of the claim that holds its own task: %v", err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, asks := askingHarness(t)
			h.m.mu.Lock()
			err := h.m.launchGated(h.ctx, false, false, true, nil, "a start row's retry", false)
			asked := h.m.taskStartAsked
			h.m.mu.Unlock()
			if err != nil || asks.Load() != 1 || asked == nil || asked.handedBack || launchesOf(h) != 0 {
				t.Fatalf("the premise: the requested start returned %v, asked the roster %d times, keeps %+v and made %d launches; want one plain ask kept and no launch",
					err, asks.Load(), asked, launchesOf(h))
			}

			tc.start(h)
			h.m.mu.Lock()
			kept := h.m.taskStartAsked
			h.m.mu.Unlock()
			started, launched := h.claim(), launchesOf(h)
			if started.Locator == nil {
				t.Fatalf("the premise: after the start the claim is %s with no process (%d launches); want a process", started.State, launched)
			}
			if kept != nil {
				t.Fatalf("after a process of the claim started (%s), the machine keeps the ask %+v of the start it asked the roster for; want the ask gone: the start was made",
					started.State, kept)
			}
			if !tc.dies {
				return
			}

			h.dies()
			if c := h.claim(); c.State != StateQueued {
				t.Fatalf("the premise: after its process died the claim is %s; want it queued for the roster", c.State)
			}
			if err := h.m.TaskStartWait(); err != nil {
				t.Fatalf("after the started process died, the claim still waits for the start it asked for (%v); want no wait: the start was made", err)
			}
			still, err := h.m.AnswerTaskStart(h.ctx, false)
			if still || err != nil || launchesOf(h) != launched {
				t.Fatalf("the roster's answer after the death = (%t, %v) and made %d launches; want (false, nil) and no launch: the start the roster was asked for was made",
					still, err, launchesOf(h)-launched)
			}
		})
	}
}
