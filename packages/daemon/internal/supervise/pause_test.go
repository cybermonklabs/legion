package supervise

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type pauseFlag struct {
	mu       sync.Mutex
	id       int64
	operator bool
	clear    bool
}

func (f *pauseFlag) Paused() (int64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.id
	if f.clear {
		f.id, f.clear = 0, false
	}
	return id, id != 0
}

func (f *pauseFlag) ControllerPaused() (int64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.operator {
		return 0, false
	}
	return f.id, f.id != 0
}

func (f *pauseFlag) set(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.id, f.operator = id, false
}

func (f *pauseFlag) setByOperator(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.id, f.operator = id, true
}

func (f *pauseFlag) clearAfterNextRead() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clear = true
}

func pauseHarness(t *testing.T, c Claim, tune ...func(*Deps)) (*harness, *pauseFlag) {
	t.Helper()
	h := newBareHarness(t)
	h.token = c.Token
	flag := &pauseFlag{}
	h.deps.Paused, h.deps.PausedController = flag.Paused, flag.ControllerPaused
	for _, set := range tune {
		set(&h.deps)
	}
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, flag
}

func pauseEnd(token claim.Token, pause int64) RequestEnd {
	return RequestEnd{Claim: token, Pause: pause, Reason: "the project is paused"}
}

func (h *harness) wantSessionEnded(kept string) {
	h.t.Helper()
	got, stored := h.claim(), h.store.load(h.token)
	if got.State != StateQueued || got.Locator != nil || got.Session != kept {
		h.t.Fatalf("the claim is %s with process %+v and session %q, want queued with no process and session %q",
			got.State, got.Locator, got.Session, kept)
	}
	if stored.State != StateQueued || stored.Locator != nil || stored.Session != kept {
		h.t.Fatalf("the store holds %s with process %+v and session %q, want queued with no process and session %q",
			stored.State, stored.Locator, stored.Session, kept)
	}
}

const sessionEndedLine = "supervise: the claim's session ended; the claim is queued with its session kept"

func (h *harness) wantNoEnd() {
	h.t.Helper()
	if lines := h.logs.lines(sessionEndedLine, "claim="+string(h.token)); len(lines) != 0 {
		h.t.Fatalf("ended lines = %v, want none", lines)
	}
}

func (h *harness) armed(kind TimerKind) bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	_, ok := h.m.timers[kind]
	return ok
}

func countedPacer(clock Clock, limiter *wakepace.Limiter, read func()) (*wakepace.Pacer, func() int) {
	var mu sync.Mutex
	reads, turns := 0, 0
	pacer := wakepace.NewPacer(limiter, func() time.Time {
		if read != nil {
			read()
		}
		mu.Lock()
		reads++
		mu.Unlock()
		return clock.Now()
	}, func(at time.Time, f func()) {
		clock.At(at, func() {
			mu.Lock()
			turns++
			mu.Unlock()
			f()
		})
	})
	return pacer, func() int {
		mu.Lock()
		defer mu.Unlock()
		return reads - turns
	}
}

func countedJoins(h *harness) func() int {
	limiter := wakepace.New(h.deps.WakePace.Rate, 1, func(time.Duration) time.Duration { return wakePart })
	pacer, joined := countedPacer(h.deps.Clock, limiter, nil)
	h.deps.WakePace.Pacer = pacer
	return joined
}

func TestAPauseEndsAClaimWhoseRelaunchWaitsOverItsDeadProcessAtOnce(t *testing.T) {
	t.Parallel()
	h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
	h.must(RequestSpawn{Claim: h.token})
	h.wantStarts(h.token, 1)
	h.observe(runtime.Gone)
	waiting := h.wantWaitingWake(WakeLaunch)
	h.wantStarts(h.token, 1)
	suspended := len(h.calls("Stop"))
	flag.set(7)

	h.must(pauseEnd(h.token, 7))

	h.wantSessionEnded("")
	h.wantCalls("Stop", suspended+1)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the stopped claim still names the wake %+v, want it gone with the stop", held)
	}
	h.advance(waiting.At.Sub(h.clock.Now()) + time.Second)
	h.wantStarts(h.token, 1)
}

func TestALaunchTheGateMeetsWhilePausedStaysHeldWithoutStarting(t *testing.T) {
	t.Parallel()
	gated := func(t *testing.T, h *harness, taken func() int, starts int, held ClaimState) {
		t.Helper()
		h.wantState(held)
		h.wantStarts(h.token, starts)
		if n := taken(); n != 0 {
			t.Fatalf("the gate took %d tokens from the pacing, want none", n)
		}
		for _, kind := range []TimerKind{TimerWake, TimerRelaunch} {
			if h.armed(kind) {
				t.Fatalf("timer %s is armed, want no retry of the held launch", kind)
			}
		}
		if !h.armed(TimerPause) {
			t.Fatal("no check of the Pause hold is posted for its next decision")
		}
		if waiting := h.m.View().WakeWaiting; waiting != nil {
			t.Fatalf("the claim publishes wake %+v, want none: the gate's launch waits in no pacing", waiting)
		}
	}
	stillHeld := func(t *testing.T, h *harness, taken func() int, starts int, before Claim) {
		t.Helper()
		h.advance(0)
		if after := h.claim(); !reflect.DeepEqual(after.Locator, before.Locator) ||
			after.Generation != before.Generation || after.Session != before.Session || after.State != before.State {
			t.Fatalf("waiting under Pause changed the claim: before %+v, after %+v", before, after)
		}
		h.wantNoEnd()
		h.wantStarts(h.token, starts)
		if n := taken(); n != 0 {
			t.Fatalf("the end took %d tokens from the pacing, want none", n)
		}
	}

	t.Run("a start of a queued claim that records no process", func(t *testing.T) {
		c := endedClaim(testToken)
		h, flag := pauseHarness(t, c, pacedDeps(wakeRate))
		taken := countedJoins(h)
		h.start(c)
		flag.set(7)

		h.must(RequestSpawn{Claim: h.token})

		gated(t, h, taken, 0, StateLaunching)
		if stored := h.store.load(h.token); stored.State != StateLaunching {
			t.Fatalf("the stored claim is %s, want launching, which a restart relaunches into the gate", stored.State)
		}
		stillHeld(t, h, taken, 0, h.claim())
	})

	t.Run("a relaunch over the process of an idle claim that died", func(t *testing.T) {
		h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
		taken := countedJoins(h)
		h.start(queuedClaim())
		h.reach(StateIdle)
		before := taken()
		flag.set(7)

		h.observe(runtime.Gone)

		gated(t, h, func() int { return taken() - before }, 1, StateIdle)
		stillHeld(t, h, func() int { return taken() - before }, 1, h.claim())
	})
}

func TestATaskFinishedWhileThePauseHoldsARepointIsNotGivenAgain(t *testing.T) {
	t.Parallel()
	h, flag := pauseHarness(t, queuedClaim())
	h.reach(StateWorking)
	sent := h.wantPrompts(1)[0]
	original := h.locator()
	generation := h.generation()

	const pause = 7
	flag.set(pause)
	h.observe(runtime.StaleAddress)
	h.advance(0)
	h.wantStarts(h.token, 1)
	h.wantCalls("Stop", 0)
	if got := h.locator(); got.Incarnation != original.Incarnation {
		t.Fatalf("the process during the pause is %s, want the original %s", got.Incarnation, original.Incarnation)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		Generation: generation, AgentInvoked: true, Status: "completed"})
	h.wantState(StateIdle)
	if p, ok := h.store.delivery(h.token); ok {
		t.Errorf("the old process finished the task during the pause, but delivery %s is still owed", p.ID)
	}

	flag.set(0)
	h.must(ResumePause{Claim: h.token, Pause: pause})
	h.wantStarts(h.token, 2)
	h.relaunched()
	for _, prompt := range h.prompts()[1:] {
		if prompt.DeliveryID == sent.DeliveryID || strings.Contains(prompt.Message, sent.Message) {
			t.Errorf("the settled task %s was sent again after the resume", sent.DeliveryID)
		}
	}
}

func TestAPausesEndOfAClaimWhoseRecordSaysItsProcessDied(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		working bool
		read    bool
	}{
		{name: "ready"},
		{name: "working", working: true},
		{name: "working whose process a recovery read found gone", working: true, read: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
			h.reach(StateReady)
			if row.working {
				h.must(StreamTurnStart{Claim: h.token})
			}
			queueAhead(h, 1)
			h.observe(runtime.Gone)
			h.wantWaitingWake(WakeLaunch)
			flag.set(7)
			pacedDeps(wakeRate)(&h.deps)
			taken := countedJoins(h)
			h.restart()
			if c := h.claim(); c.Locator == nil || !c.DeathCharged || c.Pending != nil {
				t.Fatalf("the restored claim records %+v, want a charged death with a locator and no task", c)
			}
			if row.read {
				h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
					t.Fatalf("the recovery read found %s, want gone", got)
				}
			}
			err := h.handle(pauseEnd(h.token, 7))
			h.advance(0)

			if row.working && !row.read {
				if !errors.Is(err, ErrInTurn) {
					t.Fatalf("the pause's end of a claim in a turn = %v, want ErrInTurn", err)
				}
				h.wantState(StateWorking)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				h.wantSessionEnded(session)
			}
			h.wantStarts(h.token, 1)
			if n := taken(); n != 0 {
				t.Fatalf("the pause's end joined %d places in the pacing, want none", n)
			}
		})
	}
}

func TestALaunchPastThePauseCheckWhenThePauseBeginsStartsNothing(t *testing.T) {
	t.Parallel()
	passed := func(t *testing.T) (h *harness, flag *pauseFlag, taken func() int, arm func()) {
		t.Helper()
		var armed atomic.Bool
		h, flag = pauseHarness(t, queuedClaim())
		var pacer *wakepace.Pacer
		pacer, taken = countedPacer(h.deps.Clock, wakepace.New(0, 1, nil), func() {
			if armed.CompareAndSwap(true, false) {
				flag.set(7)
			}
		})
		h.deps.WakePace = WakePace{Pacer: pacer, Rate: wakeRate, Burst: 1, Interval: time.Minute / wakeRate}
		h.start(queuedClaim())
		return h, flag, taken, func() { armed.Store(true) }
	}
	const refusedStopLine = "supervise: the runtime did not confirm the stop of the process this launch let go; the launch waits for the project's pause to end all the same"
	staleRelaunch := func(t *testing.T, h *harness, arm func()) runtime.Locator {
		t.Helper()
		h.reach(StateIdle)
		replaced := h.locator()
		arm()
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: replaced, Kind: runtime.StaleAddress, At: h.clock.Now()}})
		h.wantStarts(h.token, 1)
		if !h.armed(TimerPause) {
			t.Fatal("the relaunch the pause met posted no check of the hold")
		}
		return replaced
	}

	t.Run("the pause's gate holds the launch without ending the claim's session", func(t *testing.T) {
		h, _, taken, arm := passed(t)
		arm()

		h.must(RequestSpawn{Claim: h.token})

		h.wantStarts(h.token, 0)
		h.wantState(StateLaunching)
		if !h.armed(TimerPause) {
			t.Fatal("no check of the Pause hold is posted for its next decision")
		}
		h.advance(0)
		h.wantState(StateLaunching)
		h.wantNoEnd()
		h.wantStarts(h.token, 0)
		if n := taken(); n != 1 {
			t.Fatalf("the pacing joined %d places, want the one the launch took at the wake gate", n)
		}
	})

	t.Run("a pause that ends before the hold is checked lets the launch out once, unpaced", func(t *testing.T) {
		h, flag, taken, arm := passed(t)
		arm()

		h.must(RequestSpawn{Claim: h.token})
		h.wantStarts(h.token, 0)
		flag.set(0)
		h.advance(0)

		h.wantStarts(h.token, 1)
		h.wantState(StateLaunching)
		if n := taken(); n != 1 {
			t.Fatalf("the pacing joined %d places, want the one the launch took at the wake gate", n)
		}
		if lines := h.logs.lines(WakeRanMessage, "claim="+string(h.token)); len(lines) != 1 {
			t.Fatalf("wake lines = %v, want the one the launch wrote at the wake gate", lines)
		}
	})

	t.Run("the pause before a replacement leaves the original process owned", func(t *testing.T) {
		h, flag, taken, arm := passed(t)
		h.reach(StateIdle)
		original := h.m.View().Claim
		replaced := staleRelaunch(t, h, arm)
		current := h.m.View().Claim
		if current.Locator == nil || *current.Locator != replaced || current.State != original.State ||
			current.Generation != original.Generation || current.Session != original.Session {
			t.Fatalf("Pause changed the original claim during a held replacement: was %+v, now %+v", original, current)
		}
		if got := len(h.calls("Stop")); got != 0 {
			t.Fatalf("a replacement held by Pause stopped %d processes, want zero", got)
		}
		places := taken()
		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})
		h.advance(0)
		h.wantStarts(h.token, 2)
		if stops := h.calls("Stop"); len(stops) != 1 || stops[0].Locator != replaced {
			t.Fatalf("after Resume, stops = %+v, want exactly the original process at %+v", stops, replaced)
		}
		if got := h.m.View().Claim; got.Generation != original.Generation+1 || got.Locator == nil || *got.Locator == replaced {
			t.Fatalf("after Resume, claim = %+v, want one successor of %+v", got, original)
		}
		if got := taken(); got != places {
			t.Fatalf("the held replacement took %d more pacing places after Resume, want none", got-places)
		}
	})

	pauseAfterDetaching := func(t *testing.T, refuse error) (*harness, runtime.Locator) {
		t.Helper()
		h, flag := pauseHarness(t, queuedClaim())
		h.reach(StateIdle)
		original := h.locator()
		hook := &pauseOnLaunchWriteStore{memStore: h.store, token: h.token, pause: flag, pauseID: 7, armed: true}
		h.m.deps.Store = hook
		h.rt.FailStop(refuse)
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: original, Kind: runtime.StaleAddress, At: h.clock.Now()}})
		if hook.armed {
			t.Fatal("the replacement did not reach its launch write")
		}
		if pause, held := h.gatedFor(); !held || pause != 7 {
			t.Fatalf("replacement held by pause %d (%t), want pause 7", pause, held)
		}
		return h, original
	}

	t.Run("a relaunch the pause meets stops the process it let go", func(t *testing.T) {
		h, replaced := pauseAfterDetaching(t, nil)

		if calls := h.calls("Stop"); len(calls) != 1 || calls[0].Locator != replaced {
			t.Fatalf("stops = %+v, want the one stop of the process the relaunch let go, %+v", calls, replaced)
		}
		if lines := h.logs.lines(refusedStopLine, "claim="+string(h.token)); len(lines) != 0 {
			t.Fatalf("refused-stop lines = %v, want none", lines)
		}
		h.advance(0)
		h.wantState(StateLaunching)
		h.wantNoEnd()
		h.wantStarts(h.token, 1)
	})

	t.Run("a relaunch the pause meets over a stop the runtime refuses is held all the same", func(t *testing.T) {
		h, replaced := pauseAfterDetaching(t, errors.New("the runtime refused the stop"))

		if calls := h.calls("Stop"); len(calls) != 1 || calls[0].Locator != replaced {
			t.Fatalf("stops = %+v, want the one refused stop of the process the relaunch let go, %+v", calls, replaced)
		}
		h.m.mu.Lock()
		unconfirmed := h.m.stopUnconfirmed
		h.m.mu.Unlock()
		if !unconfirmed {
			t.Fatal("the stop the runtime refused is not recorded as unconfirmed")
		}
		if lines := h.logs.lines(refusedStopLine, "claim="+string(h.token)); len(lines) != 1 {
			t.Fatalf("refused-stop lines = %v, want one", lines)
		}
		h.wantState(StateLaunching)
	})
}

func TestAnOperatorsPauseHoldsTheControllersLaunchAndItsOwnPauseDoesNot(t *testing.T) {
	t.Parallel()
	controller := Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
	t.Run("the controller's own pause", func(t *testing.T) {
		h, flag := pauseHarness(t, controller, pacedDeps(wakeRate))
		flag.set(7)
		h.must(RequestSpawn{Claim: h.token})
		h.wantState(StateLaunching)
		h.wantStarts(h.token, 1)
		if h.armed(TimerPause) {
			t.Fatal("the controller's launch under its own pause posted a stop for the pause")
		}
	})
	t.Run("an operator's pause", func(t *testing.T) {
		h, flag := pauseHarness(t, controller, pacedDeps(wakeRate))
		flag.setByOperator(7)
		h.must(RequestSpawn{Claim: h.token})
		h.wantStarts(h.token, 0)
		if !h.armed(TimerPause) {
			t.Fatal("the controller's launch under an operator's pause posted no stop for the pause")
		}
	})
	t.Run("the resume of an operator's pause lets the controller's launch out unpaced", func(t *testing.T) {
		h, flag := pauseHarness(t, controller, pacedDeps(wakeRate))
		flag.setByOperator(7)
		h.must(RequestSpawn{Claim: h.token})
		h.wantStarts(h.token, 0)

		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})
		h.wantStarts(h.token, 1)
		h.wantWakeLine(h.token, "paced=false")

		role := h.machineFor(endedClaim(secondToken))
		h.mustPostTo(role, RequestSpawn{Claim: secondToken})
		h.wantStarts(secondToken, 1)
	})
}

func TestNoTaskIsSentWhilePausedButTheControllersAndTheResumeSendsIt(t *testing.T) {
	t.Parallel()
	t.Run("a phase worker's task waits for the resume", func(t *testing.T) {
		h, flag := pauseHarness(t, queuedClaim())
		h.reach(StateReady)
		flag.set(7)

		h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})

		h.wantPrompts(0)
		if p := h.pending(); !p.ConfirmedAt.IsZero() || p.Task != "implement the plan" {
			t.Fatalf("the claim holds %+v, want the task pending and unsent", p)
		}
		h.observe(runtime.Alive)
		h.wantPrompts(0)

		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})

		h.wantPrompts(1)
	})

	t.Run("the controller's task goes", func(t *testing.T) {
		controller := Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
		h, flag := pauseHarness(t, controller)
		h.reach(StateReady)
		flag.set(7)

		h.must(RequestDeliver{Claim: h.token, Task: "look at the project"})

		h.wantPrompts(1)
	})
}

func TestThePauseHoldsAClaimOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	other := func() Claim {
		c := queuedClaim()
		c.Token, c.Tree, c.Issue = "legion-legion-other-5-implementer", "OTHER-5", "OTHER-5"
		return c
	}

	t.Run("its launch is held without ending its session", func(t *testing.T) {
		h, flag := pauseHarness(t, other())
		flag.set(7)

		h.must(RequestSpawn{Claim: h.token})

		h.wantState(StateLaunching)
		h.wantStarts(h.token, 0)
		if !h.armed(TimerPause) {
			t.Fatal("the gate posted no check of the hold for another project's issue")
		}
		h.advance(0)
		h.wantState(StateLaunching)
		h.wantNoEnd()
		h.wantStarts(h.token, 0)
	})

	t.Run("its task waits for the resume", func(t *testing.T) {
		h, flag := pauseHarness(t, other())
		h.reach(StateReady)
		flag.set(7)

		h.must(RequestDeliver{Claim: h.token, Task: "summarize the incident"})

		h.wantPrompts(0)
		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})
		h.wantPrompts(1)
	})
}

func TestAPausesEndWhosePauseHasEndedEndsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(*harness)
		state ClaimState
		open  int64
	}{
		{name: "an idle claim under its own pause, ended", reach: func(h *harness) { h.reach(StateIdle) }, state: StateQueued, open: 7},
		{name: "an idle claim", reach: func(h *harness) { h.reach(StateIdle) }, state: StateIdle},
		{name: "an idle claim under a later pause", reach: func(h *harness) { h.reach(StateIdle) }, state: StateIdle, open: 8},
		{name: "a claim in a turn", reach: func(h *harness) { h.reach(StateWorking) }, state: StateWorking},
		{name: "a launch waiting for its agent", reach: func(h *harness) { h.launch() }, state: StateLaunching},
		{name: "a claim already ended", reach: func(h *harness) { endedSession(h) }, state: StateQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, flag := pauseHarness(t, queuedClaim())
			tc.reach(h)
			suspended := len(h.calls("Stop"))
			flag.set(tc.open)

			err := h.handle(pauseEnd(h.token, 7))

			if tc.open == 7 {
				if err != nil {
					t.Fatalf("the end of the open pause = %v, want the session ended", err)
				}
				h.wantSessionEnded(session)
				h.wantCalls("Stop", suspended+1)
				return
			}
			if tc.state == StateQueued {
				if err != nil {
					t.Fatalf("the end of pause 7 of a claim whose session is already ended = %v, want nothing to do", err)
				}
			} else if !errors.Is(err, ErrPauseEnded) {
				t.Fatalf("the end of pause 7, which has ended, = %v, want ErrPauseEnded", err)
			}
			h.wantState(tc.state)
			h.wantCalls("Stop", suspended)
		})
	}
}

type cutShortSpawn struct {
	*fake.Runtime
	entered chan struct{}
	ended   func()
}

func (g *cutShortSpawn) Spawn(ctx context.Context, _ runtime.SpawnSpec) (runtime.Locator, error) {
	g.entered <- struct{}{}
	<-ctx.Done()
	g.ended()
	return runtime.Locator{}, ctx.Err()
}

func TestAPausesEndThatCutAStartShortIsDecidedThoughItsPauseEnded(t *testing.T) {
	t.Parallel()
	spawn := &cutShortSpawn{entered: make(chan struct{}, 1)}
	h, flag := pauseHarness(t, queuedClaim(), func(d *Deps) {
		spawn.Runtime = d.Runtime.(*fake.Runtime)
		d.Runtime = spawn
	})
	spawn.ended = func() { flag.set(0) }
	launched := make(chan error, 1)
	go func() { launched <- h.m.Handle(h.ctx, RequestSpawn{Claim: h.token}) }()
	select {
	case <-spawn.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the launch never reached the runtime")
	}
	flag.set(7)

	if err := h.handle(pauseEnd(h.token, 7)); err != nil {
		t.Fatalf("the end that cut the start short, decided once its pause had ended, = %v; want the claim queued", err)
	}
	if err := testwait.Receive(t, "the cut launch's answer", launched); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cut launch returned %v, want its context's cancellation", err)
	}
	h.wantSessionEnded("")
}

func TestAResumeWhileAPausesEndRuntimeCallRunsStillEndsTheSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		task bool
	}{
		{name: "a role that holds a task keeps it", task: true},
		{name: "a role that holds none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gated := &gatedRuntime{entered: make(chan struct{}, 1), release: make(chan struct{})}
			h, flag := pauseHarness(t, queuedClaim(), func(d *Deps) {
				gated.Runtime = d.Runtime.(*fake.Runtime)
				d.Runtime = gated
			})
			h.reach(StateIdle)
			flag.set(7)
			if tc.task {
				h.must(RequestDeliver{Claim: h.token, Task: "address the review"})
				h.wantPrompts(1)
			}

			stopped := make(chan error, 1)
			go func() { stopped <- h.m.Handle(h.ctx, pauseEnd(h.token, 7)) }()
			select {
			case <-gated.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the end never reached the runtime")
			}
			flag.set(0)
			resumed := make(chan error, 1)
			go func() { resumed <- h.m.Handle(h.ctx, ResumePause{Claim: h.token, Pause: 7}) }()
			select {
			case err := <-resumed:
				t.Fatalf("the resume's event was decided (%v) while the end's runtime call still ran", err)
			case <-time.After(50 * time.Millisecond):
			}
			close(gated.release)
			if err := testwait.Receive(t, "the end's answer", stopped); err != nil {
				t.Fatalf("the end = %v", err)
			}
			if err := testwait.Receive(t, "the resume's answer", resumed); err != nil {
				t.Fatalf("the resume's event = %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			h.wantSessionEnded(session)
			if tc.task {
				h.wantPrompts(1)
				if p := h.claim().Pending; p == nil || p.Task != "address the review" {
					t.Fatalf("the ended claim holds %+v, want the task kept for its next launch", p)
				}
			}
		})
	}
}

func TestALaunchThePauseGateHeldIsLetOutIntoThePacingOnceItsPauseEnds(t *testing.T) {
	t.Parallel()
	gate := func(t *testing.T) (*harness, *pauseFlag, func() int) {
		t.Helper()
		h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
		taken := countedJoins(h)
		h.start(queuedClaim())
		flag.set(7)
		h.must(RequestSpawn{Claim: h.token})
		h.wantState(StateLaunching)
		h.wantStarts(h.token, 0)
		return h, flag, taken
	}

	t.Run("by the resume's event", func(t *testing.T) {
		h, flag, taken := gate(t)
		flag.set(0)

		h.must(ResumePause{Claim: h.token, Pause: 7})

		h.wantStarts(h.token, 1)
		if n := taken(); n != 1 {
			t.Fatalf("the let-out joined %d places, want one", n)
		}
		if h.armed(TimerPause) {
			t.Fatal("the pause check is still posted after the launch was let out")
		}
		h.advance(0)
		h.wantState(StateLaunching)
		h.wantNoEnd()
	})

	t.Run("by the gate's check finding the pause over", func(t *testing.T) {
		h, flag, taken := gate(t)
		flag.set(0)

		h.advance(0)

		h.wantState(StateLaunching)
		h.wantStarts(h.token, 1)
		if n := taken(); n != 1 {
			t.Fatalf("the let-out joined %d places, want one", n)
		}
		h.wantNoEnd()
	})

	t.Run("by the next check when resume overtakes the first read", func(t *testing.T) {
		h, flag, taken := gate(t)
		flag.clearAfterNextRead()

		h.advance(0)
		h.wantStarts(h.token, 0)
		h.advance(h.deps.Timeouts.Probe)

		h.wantState(StateLaunching)
		h.wantStarts(h.token, 1)
		if n := taken(); n != 1 {
			t.Fatalf("the let-out joined %d places, want one", n)
		}
		h.wantNoEnd()
	})

	t.Run("held for a pause a later pause followed", func(t *testing.T) {
		h, flag, taken := gate(t)
		flag.set(8)

		h.must(ResumePause{Claim: h.token, Pause: 7})
		h.advance(0)

		h.wantState(StateLaunching)
		h.wantNoEnd()
		if pause, held := h.gatedFor(); !held || pause != 8 {
			t.Fatalf("held by pause %d (%t), want pause 8", pause, held)
		}
		h.wantStarts(h.token, 0)
		if n := taken(); n != 0 {
			t.Fatalf("the launch joined %d places, want none while the project is paused", n)
		}
	})

	parked := func(t *testing.T) (*harness, *pauseFlag, func() int) {
		t.Helper()
		h, flag := pauseHarness(t, queuedClaim())
		limiter := wakepace.New(1, 1, nil)
		limiter.Reserve(h.clock.Now())
		pacer, taken := countedPacer(h.deps.Clock, limiter, nil)
		h.deps.WakePace = WakePace{Pacer: pacer, Rate: 1, Burst: 1, Interval: limiter.Interval()}
		h.start(queuedClaim())
		return h, flag, taken
	}
	letOutOnce := func(t *testing.T, h *harness, flag *pauseFlag, taken func() int, pause int64) {
		t.Helper()
		flag.set(pause)
		flag.clearAfterNextRead()

		h.advance(time.Minute)

		const heldLine = "supervise: the project is paused; its gate holds this claim's launch"
		if lines := h.logs.lines(heldLine, "claim="+string(h.token), fmt.Sprintf("pause=%d", pause)); len(lines) != 1 {
			t.Fatalf("held lines = %v, want the pause's gate to have held the wake at its turn", lines)
		}
		h.wantStarts(h.token, 1)
		if n := taken(); n != 1 {
			t.Fatalf("the pacing joined %d places, want the one whose let-out the pause met", n)
		}
		if lines := h.logs.lines(WakeRanMessage, "claim="+string(h.token)); len(lines) != 1 {
			t.Fatalf("wake lines = %v, want one, written at the let-out", lines)
		}
		h.wantNoEnd()
	}

	t.Run("a wake the pacing parked, met by the pause at its turn", func(t *testing.T) {
		h, flag, taken := parked(t)
		h.must(RequestSpawn{Claim: h.token})
		h.wantStarts(h.token, 0)

		letOutOnce(t, h, flag, taken, 7)
	})

	t.Run("a let-out the pacing parked, met by a second pause at its turn", func(t *testing.T) {
		h, flag, taken := parked(t)
		flag.set(7)
		h.must(RequestSpawn{Claim: h.token})
		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})
		h.wantStarts(h.token, 0)
		if n := taken(); n != 1 {
			t.Fatalf("the let-out joined %d places, want one", n)
		}

		letOutOnce(t, h, flag, taken, 8)
	})
}

func TestAStartTheRuntimeRefusesForAPauseHoldingTheSandboxesChargesNoLaunchFailure(t *testing.T) {
	t.Parallel()

	t.Run("the pause stands when the refusal comes back: the launch waits at the pause's gate", func(t *testing.T) {
		t.Parallel()
		h, flag := pauseHarness(t, queuedClaim())
		spawns := 0
		h.rt.OnSpawn = func(context.Context) error {
			spawns++
			flag.set(7)
			return fmt.Errorf("sandbox runtime: launch: %w", runtime.ErrPauseHoldsSandboxes)
		}
		_ = h.handle(RequestSpawn{Claim: h.token})
		if spawns != 1 {
			t.Fatalf("the runtime was asked to spawn %d times, want once", spawns)
		}
		h.wantBudgets(Budgets{})
		if stored := h.store.load(h.token).Budgets; stored.LaunchFailures != 0 {
			t.Fatalf("the store holds budgets %+v, want no launch failure charged", stored)
		}
		if !h.armed(TimerPause) {
			t.Fatal("the refused launch does not wait at the pause's gate")
		}
	})

	t.Run("the pause ended before the refusal came back: the start is tried again later", func(t *testing.T) {
		t.Parallel()
		h, _ := pauseHarness(t, queuedClaim())
		h.rt.OnSpawn = func(context.Context) error {
			return fmt.Errorf("sandbox runtime: launch: %w", runtime.ErrPauseHoldsSandboxes)
		}
		_ = h.handle(RequestSpawn{Claim: h.token})
		h.wantBudgets(Budgets{})
		if stored := h.store.load(h.token).Budgets; stored.LaunchFailures != 0 {
			t.Fatalf("the store holds budgets %+v, want no launch failure charged", stored)
		}
		if !h.armed(TimerRelaunch) {
			t.Fatal("the refused start is not tried again")
		}
	})
}
