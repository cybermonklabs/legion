package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAPausesEndOfAWorkerOwesItsLaunchOnlyForAHeldLaunchAChargedDeathOrAnUnconfirmedTask(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	for _, tc := range []struct {
		name  string
		reach func(h *harness)
		owed  bool
	}{
		{name: "a launch under way", owed: true, reach: func(h *harness) {
			h.must(RequestSpawn{Claim: h.token})
			h.wantStarts(h.token, 1)
			h.wantState(StateLaunching)
		}},
		{name: "an unconfirmed task", owed: true, reach: func(h *harness) {
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "row-1"})
			if p := h.pending(); !p.ConfirmedAt.IsZero() {
				h.t.Fatalf("the delivered task is %+v, want it unconfirmed: the case's own premise", p)
			}
		}},
		{name: "a charged death", owed: true, reach: func(h *harness) {
			h.reach(StateReady)
			queueAhead(h, 1)
			h.observe(runtime.Gone)
			h.wantWaitingWake(WakeLaunch)
			h.restart()
			if c := h.claim(); c.Locator == nil || !c.DeathCharged || c.Pending != nil {
				h.t.Fatalf("the restored claim records %+v, want a charged death with a locator and no task: the case's own premise", c)
			}
		}},
		{name: "a dead turn over a confirmed task", owed: true, reach: func(h *harness) {
			h.workingOnATask("implement the plan")
			deadTurn(h)
			if c := h.claim(); c.Pending == nil || c.Pending.ConfirmedAt.IsZero() || c.DeathCharged {
				h.t.Fatalf("the dead turn's claim records %+v, want a confirmed task and no charged death: the case's own premise", c)
			}
		}},
		{name: "control: ready with no task", reach: func(h *harness) {
			h.reach(StateReady)
		}},
		{name: "control: registered with no task", reach: func(h *harness) {
			h.reach(StateRegistered)
			noDebtPremise(h)
		}},
		{name: "control: a dead turn with no task", reach: func(h *harness) {
			h.reach(StateReady)
			h.must(StreamTurnStart{Claim: h.token})
			h.wantState(StateWorking)
			deadTurn(h)
			noDebtPremise(h)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owed := &owedLaunches{}
			h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate), owed.deps)
			tc.reach(h)
			flag.set(pause)

			if err := h.handle(pauseEnd(h.token, pause)); err != nil {
				t.Fatal(err)
			}
			h.advance(0)

			h.wantState(StateQueued)
			owed.want(t, pause, tc.owed)
		})
	}
}

type cutAtTheStart struct {
	*fake.Runtime
	entered chan struct{}
	cut     func()
}

func (r *cutAtTheStart) Spawn(ctx context.Context, _ runtime.SpawnSpec) (runtime.Locator, error) {
	r.entered <- struct{}{}
	<-ctx.Done()
	r.cut()
	return runtime.Locator{}, ctx.Err()
}

const (
	owedAfterTheResumeLine = "supervise: the pause ended while its end cut the claim's start short, so the pause owes that start its launch"
	writesTheEndAgainLine  = "supervise: the write of the end of the start it cut short failed; the claim's next decision, at the probe interval at the latest, writes the end again"
)

func TestAPausesEndOfAStartItCutShortEndsTheStartWhenTheResumeLandsMeanwhile(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	ended := fmt.Errorf("pause %d: %w", pause, ErrPauseEnded)
	for _, tc := range []struct {
		name        string
		answer      error
		lags        bool
		writeFaults int32
		controller  bool
	}{
		{name: "the resume cleared the pause's flag", answer: ended},
		{name: "the pause's flag lags the resume", answer: ended, lags: true},
		{name: "the end's write of the launch the pause owes fails once", answer: ended, writeFaults: 1},
		{name: "the end's write of the launch the pause owes fails, and so does its repair at the probe", answer: ended, writeFaults: 2},
		{name: "control: the controller under an operator's pause is owed no launch", answer: ended, controller: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owed := &owedLaunches{}
			var writeFaults atomic.Int32
			writeFaults.Store(tc.writeFaults)
			var (
				mu     sync.Mutex
				stands error
				flag   *pauseFlag
			)
			start := &cutAtTheStart{entered: make(chan struct{}, 1), cut: func() {
				mu.Lock()
				stands = tc.answer
				mu.Unlock()
				if !tc.lags {
					flag.set(0)
				}
			}}
			c := queuedClaim()
			if tc.controller {
				c = Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
			}
			h, f := pauseHarness(t, c, owed.deps, func(d *Deps) {
				d.PauseStands = func(ctx context.Context, p int64) error {
					mu.Lock()
					err := stands
					mu.Unlock()
					if err != nil {
						return err
					}
					return owed.stands(ctx, p)
				}
				d.PauseLaunchOwed = func(ctx context.Context, c Claim, p int64, write func(context.Context) error) error {
					if writeFaults.Add(-1) >= 0 {
						return brokenConnection()
					}
					return owed.record(ctx, c, p, write)
				}
				start.Runtime = d.Runtime.(*fake.Runtime)
				d.Runtime = start
			})
			flag = f
			launched := make(chan error, 1)
			go func() { launched <- h.m.Handle(h.ctx, RequestSpawn{Claim: h.token}) }()
			testwait.Receive(t, "the launch reaching the runtime", start.entered)
			if tc.controller {
				flag.setByOperator(pause)
			} else {
				flag.set(pause)
			}
			answered := make(chan error, 1)
			go func() { answered <- h.m.Handle(h.ctx, pauseEnd(h.token, pause)) }()
			launchErr := testwait.Receive(t, "the cut-short launch's answer", launched)
			endErr := testwait.Receive(t, "the end's answer", answered)
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			if tc.writeFaults > 0 {
				if c, stored := h.claim(), h.store.load(h.token); endErr == nil || c.State != StateQueued || c.Locator != nil || stored.State != StateLaunching {
					t.Fatalf("the premise: the end over the failed write (launch answered %v) answered %v and left the claim %s with process %+v, stored %s; want the write failed with the claim queued and the store still launching",
						launchErr, endErr, c.State, c.Locator, stored.State)
				}
				owed.want(t, pause, false)
				if got := len(h.records.of(writesTheEndAgainLine)); got != 1 {
					t.Fatalf("lines %q = %d, want one\nlog:\n%s", writesTheEndAgainLine, got, h.logs.String())
				}
				for probe := range tc.writeFaults {
					h.advance(h.deps.Timeouts.Probe)
					testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
					if tries, want := tc.writeFaults-writeFaults.Load(), probe+2; tries != want {
						t.Fatalf("after %d probe interval(s) the write of the launch the pause owes was tried %d time(s), want %d: one try at each probe until the database takes it\nlog:\n%s",
							probe+1, tries, want, h.logs.String())
					}
				}
				for range 3 {
					h.advance(h.deps.Timeouts.Probe)
					testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				}
				if tries := tc.writeFaults - writeFaults.Load(); tries != tc.writeFaults+1 || h.armed(TimerPause) {
					t.Fatalf("three probe intervals after the write landed it was tried %d time(s) in all and a pause timer is armed %t; want %d tries and no timer left", tries, h.armed(TimerPause), tc.writeFaults+1)
				}
				if lines := h.logs.lines("supervise: dropped a stale event"); len(lines) != 0 {
					t.Fatalf("the probes of the write the database did not take dropped events as stale: %v", lines)
				}
			} else if c := h.claim(); endErr != nil || c.State != StateQueued || c.Locator != nil {
				t.Fatalf("the end of the start it cut short (launch answered %v), with the resume landed meanwhile, answered %v and left the claim %s with process %+v; want it ended and queued",
					launchErr, endErr, c.State, c.Locator)
			}
			if stored := h.store.load(h.token); stored.State != StateQueued {
				t.Fatalf("the store holds the claim %s, want it queued\nlog:\n%s", stored.State, h.logs.String())
			}
			owed.want(t, pause, !tc.controller)
			want := 1
			if tc.controller {
				want = 0
			}
			if got := len(h.records.of(owedAfterTheResumeLine)); got != want {
				t.Fatalf("lines %q = %d, want %d\nlog:\n%s", owedAfterTheResumeLine, got, want, h.logs.String())
			}
		})
	}
}

func TestAPauseTimerWhoseDecisionFailsBeforeItsFenceStillTriesTheOwedWriteAtTheNextProbe(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	owed := &owedLaunches{}
	var writeFaults, writes, lookFaults, looks atomic.Int32
	writeFaults.Store(2)
	var flag *pauseFlag
	start := &cutAtTheStart{entered: make(chan struct{}, 1), cut: func() { flag.set(0) }}
	h, f := pauseHarness(t, queuedClaim(), owed.deps, func(d *Deps) {
		d.PauseLaunchOwed = func(ctx context.Context, c Claim, p int64, write func(context.Context) error) error {
			writes.Add(1)
			if writeFaults.Add(-1) >= 0 {
				return brokenConnection()
			}
			return owed.record(ctx, c, p, write)
		}
		d.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) {
			looks.Add(1)
			if lookFaults.Add(-1) >= 0 {
				return false, errors.New("planted: the database does not answer the read of the check look")
			}
			return true, nil
		}
		start.Runtime = d.Runtime.(*fake.Runtime)
		d.Runtime = start
	})
	flag = f
	launched := make(chan error, 1)
	go func() { launched <- h.m.Handle(h.ctx, RequestSpawn{Claim: h.token}) }()
	testwait.Receive(t, "the launch reaching the runtime", start.entered)
	flag.set(pause)
	answered := make(chan error, 1)
	go func() { answered <- h.m.Handle(h.ctx, pauseEnd(h.token, pause)) }()
	testwait.Receive(t, "the cut-short launch's answer", launched)
	endErr := testwait.Receive(t, "the end's answer", answered)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if stored := h.store.load(h.token); endErr == nil || writes.Load() != 1 || stored.State != StateLaunching || h.claim().State != StateQueued {
		t.Fatalf("the premise: the end answered %v after %d write(s) and left the claim stored %s, %s in memory; want the first write failed with the store launching and the claim queued",
			endErr, writes.Load(), stored.State, h.claim().State)
	}
	h.m.mu.Lock()
	h.m.claim.Pending = &Delivery{ID: "outbox:1", Task: "Production check of LEGION-209 (look 1).",
		CheckLook: CheckLook{Look: 1}, LookID: "LOOKID00000000000000000001"}
	h.m.mu.Unlock()
	lookFaults.Store(1)
	failedDecisions := len(h.records.of(timerLine))

	h.advance(h.deps.Timeouts.Probe)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if writes.Load() != 2 || looks.Load() != 1 || len(h.records.of(timerLine)) == failedDecisions {
		t.Fatalf("the premise: the first probe tried the write %d time(s) in all and read the check look %d time(s), with %d failed timer decision(s); want 2, 1 and one: the probe's decision fails its read before its fence",
			writes.Load(), looks.Load(), len(h.records.of(timerLine))-failedDecisions)
	}
	for range 3 {
		h.advance(h.deps.Timeouts.Probe)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	}
	if got, stored := writes.Load(), h.store.load(h.token); got != 3 || stored.State != StateQueued {
		t.Fatalf("three probes after the database came back tried the write %d time(s) in all and left the claim stored %s; want 3 and queued: the probe after the failed read tries the write once, and it lands\nlog:\n%s",
			got, stored.State, h.logs.String())
	}
	owed.want(t, pause, true)
	if lines := h.logs.lines("supervise: dropped a stale event"); len(lines) != 0 {
		t.Fatalf("the probes dropped events as stale: %v", lines)
	}
}

func TestACutShortEndWhoseFirstTryFailsAtThePauseReadIsTriedAgainAfterAProbeThatFailsBeforeItsFence(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	owed := &owedLaunches{}
	var standsFaults, stands atomic.Int32
	standsFaults.Store(1)
	start := &cutAtTheStart{entered: make(chan struct{}, 1), cut: func() {}}
	h, flag := pauseHarness(t, queuedClaim(), owed.deps, func(d *Deps) {
		d.PauseStands = func(ctx context.Context, p int64) error {
			stands.Add(1)
			if standsFaults.Add(-1) >= 0 {
				return brokenConnection()
			}
			return owed.stands(ctx, p)
		}
		start.Runtime = d.Runtime.(*fake.Runtime)
		d.Runtime = start
	})
	launched := make(chan error, 1)
	go func() { launched <- h.m.Handle(h.ctx, RequestSpawn{Claim: h.token}) }()
	testwait.Receive(t, "the launch reaching the runtime", start.entered)
	flag.set(pause)
	answered := make(chan error, 1)
	go func() { answered <- h.m.Handle(h.ctx, pauseEnd(h.token, pause)) }()
	testwait.Receive(t, "the cut-short launch's answer", launched)
	endErr := testwait.Receive(t, "the end's answer", answered)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.m.mu.Lock()
	pending := h.m.cutShortEnd != nil
	h.m.mu.Unlock()
	if c, stored := h.claim(), h.store.load(h.token); endErr == nil || stands.Load() != 1 || c.State != StateLaunching || stored.State != StateLaunching ||
		!pending || !h.armed(TimerPause) {
		t.Fatalf("the premise: the end answered %v after %d read(s) of the pause and left the claim %s, stored %s, with its end's retry held %t and a pause timer armed %t; want the read failed, the claim launching in memory and in the store, and the retry held and armed",
			endErr, stands.Load(), c.State, stored.State, pending, h.armed(TimerPause))
	}
	flag.set(0)

	done := Delivery{ID: "outbox:1", Task: "Implement LEGION-209.", ConfirmedAt: time.Now(), Ran: true}
	h.store.mu.Lock()
	h.store.deliveries[h.token] = done
	h.store.failures["RetireDelivery"] = brokenConnection()
	h.store.mu.Unlock()
	h.m.mu.Lock()
	h.m.claim.Pending = &done
	h.m.mu.Unlock()
	failedDecisions := len(h.records.of(timerLine))

	h.advance(h.deps.Timeouts.Probe)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := len(h.records.of(timerLine)) - failedDecisions; got != 1 || len(h.records.of(owedAfterTheResumeLine)) != 0 {
		t.Fatalf("the premise: the first probe made %d failed timer decision(s) and owed %d launch(es); want one failed decision and none owed: the probe's decision fails its write of the finished task before its fence\nlog:\n%s",
			got, len(h.records.of(owedAfterTheResumeLine)), h.logs.String())
	}
	h.store.mu.Lock()
	delete(h.store.failures, "RetireDelivery")
	h.store.mu.Unlock()

	for range 3 {
		h.advance(h.deps.Timeouts.Probe)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	}
	owed.mu.Lock()
	recorded := slices.Clone(owed.pauses)
	owed.mu.Unlock()
	if c, stored := h.claim(), h.store.load(h.token); c.State != StateQueued || stored.State != StateQueued || len(recorded) != 1 || recorded[0] != pause {
		t.Fatalf("three probes after the database came back left the claim %s, stored %s, with the launches owed %v; want it queued in memory and in the store and pause %d owing its launch once: the probe after the failed decision ends the start again\nlog:\n%s",
			c.State, stored.State, recorded, pause, h.logs.String())
	}
	if got := len(h.records.of(owedAfterTheResumeLine)); got != 1 {
		t.Fatalf("lines %q = %d, want one\nlog:\n%s", owedAfterTheResumeLine, got, h.logs.String())
	}
	if h.armed(TimerPause) {
		t.Fatalf("a pause timer is still armed after the end landed; want none left\nlog:\n%s", h.logs.String())
	}
}

func TestALatePausesEndLeavesAProjectReleasesCutOfTheStartToTheReleasesEnd(t *testing.T) {
	t.Parallel()
	const (
		pause = int64(7)
		why   = "the project release stops it to delete its pod"
	)
	for _, tc := range []struct {
		name    string
		release bool
	}{
		{name: "a project release cut the start after the resume", release: true},
		{name: "control: the pause's stop cut the start itself", release: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owed := &owedLaunches{}
			h, _ := pauseHarness(t, queuedClaim(), owed.deps)
			done, _ := heldTaskStart(t, h, cutBeforeAnyProcess)
			attempt := ""
			if tc.release {
				var cut bool
				if attempt, cut = h.m.CutStartShort(1, why); !cut || attempt == "" {
					t.Fatalf("the premise: the release's cut at generation 1 reached the start in flight %t with attempt %q, want a cut of a named start", cut, attempt)
				}
			} else if !h.m.stopStart("an end of the claim's session is waiting for its start", nil) {
				t.Fatal("the premise: the pause's stop did not reach the start in flight")
			}
			testwait.Receive(t, "the cut start", done)

			endErr := h.m.Handle(h.ctx, pauseEnd(h.token, pause))
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			if !tc.release {
				if c := h.claim(); endErr != nil || c.State != StateQueued {
					t.Fatalf("the end of the start the pause's stop cut short, with the resume landed meanwhile, answered %v and left the claim %s; want it ended and queued\nlog:\n%s",
						endErr, c.State, h.logs.String())
				}
				owed.want(t, pause, true)
				return
			}
			if c := h.claim(); !errors.Is(endErr, ErrPauseEnded) || c.State != StateLaunching || c.ProjectReleaseStopped {
				t.Fatalf("the pause's end, decided after the resume and after a project release cut the claim's start, answered %v and left the claim %s with projectReleaseStopped %t; want ErrPauseEnded with the claim still launching: the cut is the release's, and the release's end ends that start\nlog:\n%s",
					endErr, c.State, c.ProjectReleaseStopped, h.logs.String())
			}
			owed.want(t, pause, false)
			if got := len(h.records.of(owedAfterTheResumeLine)); got != 0 {
				t.Fatalf("lines %q = %d, want none: the pause owes no launch for a start the release cut\nlog:\n%s", owedAfterTheResumeLine, got, h.logs.String())
			}

			releaseErr := h.m.Handle(h.ctx, RequestEnd{Claim: h.token, Reason: why, CutsTurn: true, ProjectRelease: true, StartAttempt: attempt})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if c, stored := h.claim(), h.store.load(h.token); releaseErr != nil || c.State != StateQueued || !c.ProjectReleaseStopped ||
				stored.State != StateQueued || !stored.ProjectReleaseStopped {
				t.Fatalf("the release's end of the start it cut answered %v and left the claim %s with projectReleaseStopped %t, stored %s with %t; want it queued and stopped by the release in memory and in the store\nlog:\n%s",
					releaseErr, c.State, c.ProjectReleaseStopped, stored.State, stored.ProjectReleaseStopped, h.logs.String())
			}
		})
	}
}

func deadTurn(h *harness) {
	h.t.Helper()
	h.m.mu.Lock()
	h.m.processGone = true
	dead := h.m.deadTurn()
	h.m.mu.Unlock()
	if !dead {
		h.t.Fatalf("the claim is %s after its process went, want a dead turn: the case's own premise", h.state())
	}
}

func noDebtPremise(h *harness) {
	h.t.Helper()
	h.m.mu.Lock()
	met := h.m.launchMet()
	h.m.mu.Unlock()
	if c := h.claim(); c.Pending != nil || c.DeathCharged || met {
		h.t.Fatalf("the %s claim records task %+v, charged death %t and a held launch %t, want none: the case's own premise",
			c.State, c.Pending, c.DeathCharged, met)
	}
}
