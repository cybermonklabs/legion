package supervise

// The project's pause as a machine meets it (dispatch://INFRA-3759, the plan's decisions 5 to 8,
// 14 and 22): the flag the daemon reads from its pause service and the resume's event, each as a
// double on the package's own harness.

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// pauseFlag is the daemon's pause flag as a test drives it (Deps.Paused, Deps.PausedController):
// the open pause's id, 0 while the project runs, and whether an operator made it, which is the
// pause that holds the controller too. clearAfterNextRead has it read the pause once more and none
// after, as a resume that clears the flag between two reads of one decision leaves it.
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

// ControllerPaused is the open pause while an operator made it (Deps.PausedController).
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

// setByOperator opens pause id as an operator's, which holds the controller too.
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

// pauseHarness is a machine over the queued claim c whose daemon has a pause service: the project
// runs until the test sets the flag. tune changes the Deps before the machine is built.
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

// pauseEnd is the pause's own end of the claim's session (the daemon's pause executor).
func pauseEnd(token claim.Token, pause int64) RequestEnd {
	return RequestEnd{Claim: token, Pause: pause, Reason: "the project is paused"}
}

// wantSessionEnded is the claim's session ended: queued with no process, in memory and in the
// store, with the session it recorded kept.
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

// sessionEndedLine is the line an end of a claim's session writes once it lands (ended).
const sessionEndedLine = "supervise: the claim's session ended; the claim is queued with its session kept"

// wantNoEnd is no end of the claim's session written so far.
func (h *harness) wantNoEnd() {
	h.t.Helper()
	if lines := h.logs.lines(sessionEndedLine, "claim="+string(h.token)); len(lines) != 0 {
		h.t.Fatalf("ended lines = %v, want none", lines)
	}
}

// armed is whether timer kind is armed on the machine now.
func (h *harness) armed(kind TimerKind) bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	_, ok := h.m.timers[kind]
	return ok
}

// countedPacer is a pacer over limiter on clock, as the daemon builds its own (internal/daemon's
// run), and the count of the places joined in it so far. A join reads the pacer's clock once
// (wakepace.Pacer's join), so the joins are the reads the join makes (pacerMethod); the pacer also
// reads its clock at each turn it gives and at a bound a caller sets on a place
// (wakepace.Place.LetOutBy), which join no place. read, when not nil, is called at each read,
// before it. A waiting place has drawn no token, so a count of tokens taken, which these tests
// once read off a wrapped Reserve, is now a count of the places the machines joined: each paced
// launch that enters the pacing joins one.
func countedPacer(clock Clock, limiter *wakepace.Limiter, read func()) (*wakepace.Pacer, func() int) {
	var joins atomic.Int64
	pacer := wakepace.NewPacer(limiter, func() time.Time {
		if read != nil {
			read()
		}
		if pacerMethod() == "(*Pacer).join" {
			joins.Add(1)
		}
		return clock.Now()
	}, func(at time.Time, f func()) { clock.At(at, f) })
	return pacer, func() int { return int(joins.Load()) }
}

// pacerMethod names the method of internal/wakepace that called the clock or timer function a
// test hands its pacer (wakepace.NewPacer's now and at), read off the stack: "(*Pacer).join" for
// a join's read of the clock and its arm of the turn its place waits for, "(*Place).LetOutBy" for
// a bound's, and "" where no frame of the package is on the stack.
func pacerMethod() string {
	const pkg = "/internal/wakepace."
	pcs := make([]uintptr, 16)
	frames := goruntime.CallersFrames(pcs[:goruntime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if i := strings.LastIndex(frame.Function, pkg); i >= 0 {
			return frame.Function[i+len(pkg):]
		}
		if !more {
			return ""
		}
	}
}

// countedJoins sets the harness's pacing to a pacer of its own over a limiter at the pace
// pacedDeps sets (countedPacer), before any machine is built over it, and answers how many places
// the machines have joined in it.
func countedJoins(h *harness) func() int {
	limiter := wakepace.New(h.deps.WakePace.Rate, 1, func(time.Duration) time.Duration { return wakePart })
	pacer, joined := countedPacer(h.deps.Clock, limiter, nil)
	h.deps.WakePace.Pacer = pacer
	return joined
}

// A pause's end of a claim whose relaunch waits in the pacing over the process that died lands
// where it arrives: the process the claim still records is stopped, the claim is queued, and the
// wake's turn, when it comes, launches nothing (decision 4 of dispatch://INFRA-3759: a parked wake
// with no process is stopped at once; check k1, role E).
func TestAPauseEndsAClaimWhoseRelaunchWaitsOverItsDeadProcessAtOnce(t *testing.T) {
	t.Parallel()
	h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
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

// The gate (decision 7): a launch of a claim that is not the controller's, met while the project
// is paused, starts nothing, takes no token from the pacing and arms no retry. The claim is left
// in a state its row names — launching for one with no process, its own state for one whose
// process runs — and its next decision ends its session for the pause: queued, its session kept.
func TestALaunchTheGateMeetsWhilePausedRunsNothingAndEndsTheClaimsSession(t *testing.T) {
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
			t.Fatal("no stop of the claim is posted for its next decision")
		}
		if waiting := h.m.View().WakeWaiting; waiting != nil {
			t.Fatalf("the claim publishes wake %+v, want none: the gate's launch waits in no pacing", waiting)
		}
	}
	ended := func(t *testing.T, h *harness, taken func() int, starts int, kept string) {
		t.Helper()
		h.advance(0)
		h.wantSessionEnded(kept)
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

		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})

		gated(t, h, taken, 0, StateLaunching)
		if stored := h.store.load(h.token); stored.State != StateLaunching {
			t.Fatalf("the stored claim is %s, want launching, which a restart relaunches into the gate", stored.State)
		}
		ended(t, h, taken, 0, c.Session)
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
		ended(t, h, func() int { return taken() - before }, 1, session)
	})

	t.Run("a stalled turn's replacement", func(t *testing.T) {
		h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
		taken := countedJoins(h)
		h.start(queuedClaim())
		last, swept := stalledSweep(h)
		before := taken()
		flag.set(7)

		h.must(h.backstopOf(last, swept))

		gated(t, h, func() int { return taken() - before }, 1, StateWorking)
		// The stalled turn is cut off at the end, its task taken back.
		ended(t, h, func() int { return taken() - before }, 1, session)
		if p := h.pending(); !p.ConfirmedAt.IsZero() {
			t.Fatalf("the ended claim holds %+v, want its task taken back for its next launch", p)
		}
	})
}

// A pause's end of a restored claim whose record says its process died: a ready claim's session is
// ended at once, as is a working claim's whose process a recovery read found gone (deadTurn,
// endOverADeadProcess), and a working claim no read has found gone is in a turn, which the end does
// not cut off (ErrInTurn). No end joins the pacing or starts anything: the desired state starts
// the role again once the project resumes.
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

// A launch that passed the wake gate's pause check before the pause began meets the pause after
// its first write, before it asks the runtime for a process (launchTries): it starts nothing, the
// pause's gate holds it and ends the claim's session for the pause. The pause's catch-up
// reads the claim's published view (internal/daemon's Paused), which shows the claim as it stood
// before the launch until that first write, so without this check the launch started its process
// during the pause. A relaunch held so stops the process it let go first, so that process does not
// run unrecorded through the pause, and a stop the runtime refuses leaves the launch held all the
// same, the refusal recorded (pauseHeldTry, stopLetGo). A pause that ends before the gate's stop
// lets the launch out without the pacing: it took its turn and wrote its wake line at the wake
// gate already (wake.paid, wake.ran).
func TestALaunchPastThePauseCheckWhenThePauseBeginsStartsNothing(t *testing.T) {
	t.Parallel()
	// passed is a harness whose pacing lets every launch out at once — a pacer over a limiter that
	// paces nothing, which lets every place out at its join — and begins the pause as it lets out
	// the first launch after arm, past that launch's pause check (reserveWake); taken is the count
	// of the places joined in the pacing (countedPacer).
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
	// staleRelaunch is the runtime finding the idle claim's live process at an address a process
	// launched now is not handed, past the pause's start: the relaunch lets that process go, and
	// the pause meets its try after its write. It answers the process let go.
	staleRelaunch := func(t *testing.T, h *harness, arm func()) runtime.Locator {
		t.Helper()
		h.reach(StateIdle)
		replaced := h.locator()
		arm()
		h.must(RuntimeObservation{Observation: runtime.Observation{Locator: replaced, Kind: runtime.StaleAddress, At: h.clock.Now()}})
		h.wantStarts(h.token, 1)
		if !h.armed(TimerPause) {
			t.Fatal("the relaunch the pause met posted no stop of the claim")
		}
		return replaced
	}

	t.Run("the pause's gate holds the launch and ends the claim's session", func(t *testing.T) {
		h, _, taken, arm := passed(t)
		arm()

		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})

		h.wantStarts(h.token, 0)
		h.wantState(StateLaunching)
		if !h.armed(TimerPause) {
			t.Fatal("no stop of the claim is posted for its next decision")
		}
		h.advance(0)
		h.wantSessionEnded("")
		h.wantStarts(h.token, 0)
		if n := taken(); n != 1 {
			t.Fatalf("the pacing joined %d places, want the one the launch took at the wake gate", n)
		}
	})

	t.Run("a pause that ends before the gate's stop lets the launch out once, unpaced", func(t *testing.T) {
		h, flag, taken, arm := passed(t)
		arm()

		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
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

	t.Run("a relaunch the pause meets stops the process it let go", func(t *testing.T) {
		h, _, _, arm := passed(t)

		replaced := staleRelaunch(t, h, arm)

		if calls := h.calls("Stop"); len(calls) != 1 || calls[0].Locator != replaced {
			t.Fatalf("stops = %+v, want the one stop of the process the relaunch let go, %+v", calls, replaced)
		}
		if lines := h.logs.lines(refusedStopLine, "claim="+string(h.token)); len(lines) != 0 {
			t.Fatalf("refused-stop lines = %v, want none", lines)
		}
		h.advance(0)
		h.wantSessionEnded(session)
		h.wantStarts(h.token, 1)
	})

	t.Run("a relaunch the pause meets over a stop the runtime refuses is held all the same", func(t *testing.T) {
		h, _, _, arm := passed(t)
		h.rt.FailStop(errors.New("the runtime refused the stop"))

		replaced := staleRelaunch(t, h, arm)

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

// The controller's own pause never holds the controller: its launch runs while the project is
// paused, and the gate posts no stop of it, so the controller can resume the project. An
// operator's pause holds it as it holds every other role (design row 32: a person stops the
// controller by pausing its project): the gate holds its launch, runs nothing, and posts its stop.
func TestAnOperatorsPauseHoldsTheControllersLaunchAndItsOwnPauseDoesNot(t *testing.T) {
	t.Parallel()
	controller := Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
	t.Run("the controller's own pause", func(t *testing.T) {
		h, flag := pauseHarness(t, controller, pacedDeps(wakeRate))
		flag.set(7)
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
		h.wantState(StateLaunching)
		h.wantStarts(h.token, 1)
		if h.armed(TimerPause) {
			t.Fatal("the controller's launch under its own pause posted a stop for the pause")
		}
	})
	t.Run("an operator's pause", func(t *testing.T) {
		h, flag := pauseHarness(t, controller, pacedDeps(wakeRate))
		flag.setByOperator(7)
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
		h.wantStarts(h.token, 0)
		if !h.armed(TimerPause) {
			t.Fatal("the controller's launch under an operator's pause posted no stop for the pause")
		}
	})
	// The controller's launches take no place in the wake pacing (gatePaces), and the one an
	// operator's pause held is no exception: the resume lets it out unpaced, so it runs at once and
	// leaves the burst to the role's launch behind it. A let-out that joined the pacing would take
	// that burst, and the role's launch would wait a whole interval of the rate for the controller.
	t.Run("the resume of an operator's pause lets the controller's launch out unpaced", func(t *testing.T) {
		h, flag := pauseHarness(t, controller, pacedDeps(wakeRate))
		flag.setByOperator(7)
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
		h.wantStarts(h.token, 0)

		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})
		h.wantStarts(h.token, 1)
		h.wantWakeLine(h.token, "paced=false")

		role := h.machineFor(endedClaim(secondToken))
		h.mustPostTo(role, RequestSpawn{Claim: secondToken, From: AutomaticLaunch()})
		h.wantStarts(secondToken, 1)
	})
}

// No task leaves for a role but the controller while the project is paused (decision 8): the
// task waits pending and unsent. The resume's event sends it (decision 22), once the flag is
// cleared.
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

// A claim of another project's issue — one the operator's spawn makes under this project's token —
// is a session this daemon runs, so the pause holds it as it holds every claim but the
// controller's: while the project is paused the gate starts none of its launches and ends its
// session in its next decision, and its task waits for the resume.
func TestThePauseHoldsAClaimOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	other := func() Claim {
		c := queuedClaim()
		c.Token, c.Tree, c.Issue = "legion-legion-other-5-implementer", "OTHER-5", "OTHER-5"
		return c
	}

	t.Run("its launch is held and the gate ends its session", func(t *testing.T) {
		h, flag := pauseHarness(t, other())
		flag.set(7)

		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})

		h.wantState(StateLaunching)
		h.wantStarts(h.token, 0)
		if !h.armed(TimerPause) {
			t.Fatal("the gate posted no stop of the claim of another project's issue")
		}
		h.advance(0)
		h.wantSessionEnded("")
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

// A pause's end of a claim's session names its pause (RequestEnd.Pause): one whose pause is still
// the open one ends the session, and one that reaches its claim once its pause is no longer the
// open one ends nothing, whatever state it meets — the resume ended the pause between the pause
// executor's read of it and the machine's decision, or a later pause followed. It answers
// ErrPauseEnded and leaves the claim as it stood, no process stopped, so a stop asked before the
// resume ends no session after it.
func TestAPausesEndWhosePauseHasEndedEndsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(*harness)
		state ClaimState
		// open is the pause the project stands under when the end arrives, 0 for none.
		open int64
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

// cutShortSpawn holds Spawn until its context ends, and calls ended then, before the launch
// returns: a moment between an end's cut of the start (Handle, stopStart) and its decision, which
// runs once the cut launch lets the machine go.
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

// A pause's end that cut its claim's start short while its pause stood is decided as asked though
// the resume ends the pause before the decision: the cut start left the claim launching with
// nothing running, which only this end's own row ends (endSession, startCutShort). Answered
// ErrPauseEnded instead, the claim would stand launching over no process until the next boot. It
// is queued, which the desired state's next start launches.
func TestAPausesEndThatCutAStartShortIsDecidedThoughItsPauseEnded(t *testing.T) {
	t.Parallel()
	spawn := &cutShortSpawn{entered: make(chan struct{}, 1)}
	h, flag := pauseHarness(t, queuedClaim(), func(d *Deps) {
		spawn.Runtime = d.Runtime.(*fake.Runtime)
		d.Runtime = spawn
	})
	spawn.ended = func() { flag.set(0) }
	launched := make(chan error, 1)
	go func() { launched <- h.m.Handle(h.ctx, RequestSpawn{Claim: h.token, From: AutomaticLaunch()}) }()
	select {
	case <-spawn.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the launch never reached the runtime")
	}
	flag.set(7)

	if err := h.handle(pauseEnd(h.token, 7)); err != nil {
		t.Fatalf("the end that cut the start short, decided once its pause had ended, = %v; want the claim queued", err)
	}
	if err := <-launched; !errors.Is(err, context.Canceled) {
		t.Fatalf("the cut launch returned %v, want its context's cancellation", err)
	}
	h.wantSessionEnded("")
}

// A resume that happens while a pause's end's runtime call runs — the flag cleared and the
// resume's event posted — waits for that end, which still ends the claim's session: queued, its
// session kept and the task it holds kept for its next launch. The resume's event finds nothing
// of the pause left on the ended claim.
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
			if err := <-stopped; err != nil {
				t.Fatalf("the end = %v", err)
			}
			if err := <-resumed; err != nil {
				t.Fatalf("the resume's event = %v", err)
			}
			h.m.Wait()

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

// A launch the gate held is let out into the pacing once its pause is over (decision 7): by the
// resume's event, or by the gate's own end finding no pause open, it joins a place in the pacing
// and launches when the pacer lets that place out; a launch that paid before the gate held it
// (wake.paid) launches at once, with no place of its own. One held for a pause that a later pause
// has followed is ended for the later one, and the earlier pause's resume touches nothing of it.
func TestALaunchThePauseGateHeldIsLetOutIntoThePacingOnceItsPauseEnds(t *testing.T) {
	t.Parallel()
	gate := func(t *testing.T) (*harness, *pauseFlag, func() int) {
		t.Helper()
		h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
		taken := countedJoins(h)
		h.start(queuedClaim())
		flag.set(7)
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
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
			t.Fatal("the gate's end is still posted after the launch was let out")
		}
		h.advance(0)
		h.wantState(StateLaunching)
		h.wantNoEnd()
	})

	t.Run("by the gate's own end finding the pause over", func(t *testing.T) {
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

	t.Run("by the gate's own end the resume overtakes between its reads", func(t *testing.T) {
		h, flag, taken := gate(t)
		flag.clearAfterNextRead()

		h.advance(0)
		h.advance(0)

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

		h.wantSessionEnded("")
		h.wantStarts(h.token, 0)
		if n := taken(); n != 0 {
			t.Fatalf("the launch joined %d places, want none while the project is paused", n)
		}
		if lines := h.logs.lines(sessionEndedLine, "claim="+string(h.token)); len(lines) != 1 {
			t.Fatalf("ended lines = %v, want the one end, for the later pause", lines)
		}
	})

	// parked is a harness whose pacing parks its first launch a minute out — a pacer over a
	// limiter of one wake a minute whose one token the test spends before any launch — and the
	// count of the places joined in it (countedPacer).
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
	// letOutOnce is the wake's turn meeting a pause that is over when the gate's own end, which
	// the same moment of the clock fires, reads it again: the gate holds the wake and lets it out
	// at once, and the wake, which has paid, launches on no second place, writing its one line.
	letOutOnce := func(t *testing.T, h *harness, flag *pauseFlag, taken func() int, pause int64) {
		t.Helper()
		flag.set(pause)
		flag.clearAfterNextRead()

		h.advance(time.Minute)

		const heldLine = "supervise: the project is paused; its gate holds this claim's launch, and the claim's session is ended for the pause"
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

	// A wake the pacing parked took its place at the wake gate; a pause that meets its let-out at
	// its turn holds it, and its let-out runs it with no second place (wake.paid).
	t.Run("a wake the pacing parked, met by the pause at its turn", func(t *testing.T) {
		h, flag, taken := parked(t)
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
		h.wantStarts(h.token, 0)

		letOutOnce(t, h, flag, taken, 7)
	})

	// A launch the gate held at the wake gate took no place there; its let-out joins one for it
	// and parks it, and a second pause that meets it at that turn holds it again, whose let-out
	// joins no second place (letOutHeldLaunch, wake.paid).
	t.Run("a let-out the pacing parked, met by a second pause at its turn", func(t *testing.T) {
		h, flag, taken := parked(t)
		flag.set(7)
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: 7})
		h.wantStarts(h.token, 0)
		if n := taken(); n != 1 {
			t.Fatalf("the let-out joined %d places, want one", n)
		}

		letOutOnce(t, h, flag, taken, 8)
	})
}
