package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type owedLaunches struct {
	mu      sync.Mutex
	pauses  []int64
	stopped []bool
	refuse  error
	asked   int
	onAsk   func(asked int)
}

func (o *owedLaunches) deps(d *Deps) { d.PauseStands, d.PauseLaunchOwed = o.stands, o.record }

func (o *owedLaunches) stands(_ context.Context, _ int64) error {
	o.mu.Lock()
	o.asked++
	asked, refuse, onAsk := o.asked, o.refuse, o.onAsk
	o.mu.Unlock()
	if onAsk != nil {
		onAsk(asked)
	}
	return refuse
}

func (o *owedLaunches) record(ctx context.Context, _ Claim, pause int64, stopped bool, write func(context.Context) error) error {
	o.mu.Lock()
	refuse := o.refuse
	o.mu.Unlock()
	if refuse != nil {
		return refuse
	}
	if err := write(ctx); err != nil {
		return err
	}
	o.mu.Lock()
	o.pauses = append(o.pauses, pause)
	o.stopped = append(o.stopped, stopped)
	o.mu.Unlock()
	return nil
}

func (o *owedLaunches) stoppedProcesses() []bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.stopped)
}

func (o *owedLaunches) askedTimes() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.asked
}

func (o *owedLaunches) refuseWith(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.refuse = err
}

func (o *owedLaunches) want(t *testing.T, pause int64, owed bool) {
	t.Helper()
	o.mu.Lock()
	got := slices.Clone(o.pauses)
	o.mu.Unlock()
	if owed != (len(got) > 0) || slices.ContainsFunc(got, func(p int64) bool { return p != pause }) {
		t.Fatalf("the pauses that recorded a launch owed are %v, want pause %d owing one: %t", got, pause, owed)
	}
}

func TestTheGatesEndOfAWorkersHeldLaunchRecordsTheLaunchItsPauseOwes(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	t.Run("a worker whose launch the pause's gate held", func(t *testing.T) {
		t.Parallel()
		owed := &owedLaunches{}
		h, flag := pauseHarness(t, queuedClaim(), owed.deps)
		flag.set(pause)
		h.must(RequestSpawn{Claim: h.token})

		h.advance(0)

		h.wantState(StateQueued)
		h.wantStarts(h.token, 0)
		owed.want(t, pause, true)
	})
	t.Run("control: the controller under an operator's pause", func(t *testing.T) {
		t.Parallel()
		owed := &owedLaunches{}
		controller := Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
		h, flag := pauseHarness(t, controller, owed.deps)
		flag.setByOperator(pause)
		h.must(RequestSpawn{Claim: h.token})

		h.advance(0)

		h.wantState(StateQueued)
		h.wantStarts(h.token, 0)
		owed.want(t, pause, false)
	})
	for _, follow := range []struct {
		name string
		by   func(h *harness)
	}{
		{name: "the resume's event reaches the machine", by: func(h *harness) { h.must(ResumePause{Claim: h.token, Pause: pause}) }},
		{name: "its next probe after a refresh cleared the flag", by: func(h *harness) { h.advance(h.deps.Timeouts.Probe) }},
	} {
		t.Run("a pause the store ended while the flag still holds it keeps the launch held until "+follow.name, func(t *testing.T) {
			t.Parallel()
			const spin = 100
			owed := &owedLaunches{refuse: fmt.Errorf("pause %d: %w", pause, ErrPauseEnded)}
			h, flag := pauseHarness(t, queuedClaim(), owed.deps)
			owed.onAsk = func(asked int) {
				if asked == spin {
					flag.set(0)
				}
			}
			flag.set(pause)
			h.must(RequestSpawn{Claim: h.token})
			before := h.generation()

			h.advance(0)

			if asked, after, starts := owed.askedTimes(), h.generation(), h.starts(h.token); asked != 1 || after != before || starts != 0 {
				t.Fatalf("while the flag lagged the store's resume the gate asked the store %d times, raised the claim's generation %d -> %d and started it %d times; want one ask, no raise and no start",
					asked, before, after, starts)
			}
			flag.set(0)
			follow.by(h)
			h.wantStarts(h.token, 1)
			owed.want(t, pause, false)
		})
	}
}

// TestAPausesEndThatIsNotMadeOwesThatPauseNoLaunchAtALaterEnd checks that a later ordinary end records no
// launch for a pause that ended before the gate's end, whose process stop failed, or whose dead turn's
// task could not be taken back.
func TestAPausesEndThatIsNotMadeOwesThatPauseNoLaunchAtALaterEnd(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	const later = "a later end that is not the pause's"
	t.Run("the pause ends between the gate's read of it and the gate's end", func(t *testing.T) {
		t.Parallel()
		owed := &owedLaunches{}
		h, flag := pauseHarness(t, queuedClaim(), owed.deps)
		owed.onAsk = func(asked int) {
			if asked == 1 {
				flag.set(0)
			}
		}
		flag.set(pause)
		h.must(RequestSpawn{Claim: h.token})
		h.advance(0)
		h.wantStarts(h.token, 1)
		owed.want(t, pause, false)

		h.must(RequestEnd{Claim: h.token, Reason: later})

		h.wantState(StateQueued)
		owed.want(t, pause, false)
	})
	t.Run("the end's stop fails and the pause ends before it asks again", func(t *testing.T) {
		t.Parallel()
		owed := &owedLaunches{}
		h, flag := pauseHarness(t, queuedClaim(), owed.deps)
		h.launch()
		flag.set(pause)
		h.rt.FailStop(errors.New("planted: the runtime refused the stop"))
		if err := h.handle(pauseEnd(h.token, pause)); err == nil {
			t.Fatal("premise: the pause's end over a stop the runtime refused answered nil")
		}
		h.wantState(StateLaunching)
		h.rt.FailStop(nil)
		flag.set(0)

		h.must(RequestEnd{Claim: h.token, Reason: later})

		h.wantState(StateQueued)
		owed.want(t, pause, false)
	})
	t.Run("the dead turn's task cannot be taken back before the pause ends", func(t *testing.T) {
		t.Parallel()
		owed := &owedLaunches{}
		h, flag := pauseHarness(t, queuedClaim(), owed.deps)
		h.reach(StateWorking)
		h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
			t.Fatalf("premise: the read of the working claim's process returned %v, want it gone", got)
		}
		flag.set(pause)
		failed := brokenConnection()
		h.store.fail("PutDelivery", failed)
		if err := h.handle(pauseEnd(h.token, pause)); !errors.Is(err, failed) {
			t.Fatalf("the pause's end returned %v, want the take-back write's error %v", err, failed)
		}
		h.wantState(StateWorking)
		owed.want(t, pause, false)
		flag.set(0)
		h.store.fail("PutDelivery", nil)

		h.must(RequestEnd{Claim: h.token, Reason: later})

		h.wantState(StateQueued)
		owed.want(t, pause, false)
	})
}

// TestThePauseGateKeepsAnEarlierStopsOwedWrite checks that letting the next launch out preserves
// the earlier stop's owed write whether the gate's last read saw the pause open or ended.
func TestThePauseGateKeepsAnEarlierStopsOwedWrite(t *testing.T) {
	t.Parallel()
	t.Run("the store still saw the pause", func(t *testing.T) {
		checkPauseGateKeepsAnEarlierStopsOwedWrite(t, nil, false)
	})
	t.Run("the store saw the pause end", func(t *testing.T) {
		checkPauseGateKeepsAnEarlierStopsOwedWrite(t, ErrPauseEnded, false)
	})
	t.Run("the next stop fails before its retry", func(t *testing.T) {
		checkPauseGateKeepsAnEarlierStopsOwedWrite(t, ErrPauseEnded, true)
	})
}

func checkPauseGateKeepsAnEarlierStopsOwedWrite(t *testing.T, readErr error, failStop bool) {
	t.Helper()
	const pause = int64(7)
	owed := &owedLaunches{}
	failed := brokenConnection()
	var writeBlocked atomic.Bool
	h, flag := pauseHarness(t, queuedClaim(), func(d *Deps) {
		owed.deps(d)
		d.PauseLaunchOwed = func(ctx context.Context, c Claim, p int64, stopped bool, write func(context.Context) error) error {
			if writeBlocked.Load() {
				return failed
			}
			return owed.record(ctx, c, p, stopped, write)
		}
	})
	owed.onAsk = func(asked int) {
		if asked == 2 {
			flag.set(0)
		}
	}
	h.launch()
	flag.set(pause)
	writeBlocked.Store(true)
	if err := h.handle(pauseEnd(h.token, pause)); !errors.Is(err, failed) {
		t.Fatalf("the pause's end returned %v, want the stopped claim's write error %v", err, failed)
	}
	h.wantState(StateQueued)
	h.wantCalls("Stop", 1)
	owed.want(t, pause, false)

	owed.refuseWith(readErr)
	h.must(RequestSpawn{Claim: h.token})
	h.wantStarts(h.token, 1)
	h.advance(0)
	if got := owed.askedTimes(); got != 2 {
		t.Fatalf("the gate and the earlier end read the pause %d times, want one read each", got)
	}
	h.wantStarts(h.token, 2)
	owed.refuseWith(nil)
	writeBlocked.Store(false)
	end := RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"}
	if failStop {
		refused := errors.New("planted: the runtime refused the next stop")
		h.rt.FailStop(refused)
		if err := h.handle(end); !errors.Is(err, refused) {
			t.Fatalf("the later end returned %v, want the runtime's error %v", err, refused)
		}
		owed.want(t, pause, false)
		h.rt.FailStop(nil)
	}
	h.must(end)

	owed.want(t, pause, true)
	if got := owed.stoppedProcesses(); !slices.Equal(got, []bool{true}) {
		t.Fatalf("the writes for the pause report stopped processes %v, want one for the earlier stop", got)
	}
}

// The pause's end records whether it stopped a running process, and the daemon logs the pause's stop line only for
// an end that did. An end whose stop failed stopped nothing, so when the process then dies by itself, the end the
// pause asks again reports no stopped process.
func TestAPausesEndAskedAgainAfterItsStopFailedReportsNoStoppedProcessForAProcessThatDiedByItself(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	owed := &owedLaunches{}
	h, flag := pauseHarness(t, queuedClaim(), owed.deps)
	h.launch()
	flag.set(pause)
	h.rt.FailStop(errors.New("planted: the runtime refused the stop"))
	if err := h.handle(pauseEnd(h.token, pause)); err == nil {
		t.Fatal("premise: the pause's end over a stop the runtime refused answered nil")
	}
	h.rt.FailStop(nil)
	h.observe(runtime.Gone)

	h.must(pauseEnd(h.token, pause))

	c := h.claim()
	if c.State != StateQueued || c.Locator != nil {
		t.Fatalf("the pause's end asked again left the claim %s with process %v, want it queued with no process", c.State, c.Locator)
	}
	owed.want(t, pause, true)
	if stopped := owed.stoppedProcesses(); slices.Contains(stopped, true) {
		t.Fatalf("the ends that recorded the launch the pause owes report stopped processes %v, want none: the pause's only stop failed, and the process died by itself", stopped)
	}
}

type spawnUntilCut struct {
	*fake.Runtime
	entered chan struct{}
}

func (s *spawnUntilCut) Spawn(ctx context.Context, _ runtime.SpawnSpec) (runtime.Locator, error) {
	s.entered <- struct{}{}
	<-ctx.Done()
	return runtime.Locator{}, ctx.Err()
}

func TestAPausesEndThatCutAStartShortAndFailedEndsTheStartAgainAtTheProbe(t *testing.T) {
	const pause = int64(7)
	readFault := errors.New("planted: the store cannot be reached")
	const (
		endsAgain   = "supervise: the end of the start it cut short failed; the claim's next decision, at the probe interval at the latest, ends it again"
		writesAgain = "supervise: the write of the end of the start it cut short failed; the claim's next decision, at the probe interval at the latest, writes the end again"
	)
	for _, tc := range []struct {
		name      string
		readFails bool
		resumed   bool
		owed      bool
		line      string
	}{
		{name: "the pause's read fails and the pause stays open", readFails: true, owed: true, line: endsAgain},
		{name: "the pause's read fails and the resume lands before the probe", readFails: true, resumed: true, owed: true, line: endsAgain},
		{name: "the end's claim write fails and the pause stays open", owed: true, line: writesAgain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			flag := &pauseFlag{}
			owed := &owedLaunches{}
			var mu sync.Mutex
			failing := true
			faulted := func() bool {
				mu.Lock()
				defer mu.Unlock()
				return failing
			}
			gated := &spawnUntilCut{Runtime: h.rt, entered: make(chan struct{}, 1)}
			h.deps.Runtime = gated
			h.deps.Paused, h.deps.PausedController = flag.Paused, flag.ControllerPaused
			h.deps.PauseStands = func(ctx context.Context, p int64) error {
				if tc.readFails && faulted() {
					return readFault
				}
				return owed.stands(ctx, p)
			}
			h.deps.PauseLaunchOwed = func(ctx context.Context, c Claim, p int64, stopped bool, write func(context.Context) error) error {
				if !tc.readFails && faulted() {
					return brokenConnection()
				}
				return owed.record(ctx, c, p, stopped, write)
			}
			if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())
			launched := make(chan error, 1)
			go func() { launched <- h.m.Handle(h.ctx, RequestSpawn{Claim: testToken}) }()
			testwait.Receive(t, "the launch reaching the runtime", gated.entered)
			flag.set(pause)
			ended := make(chan error, 1)
			go func() { ended <- h.m.Handle(h.ctx, pauseEnd(testToken, pause)) }()
			testwait.Receive(t, "the cut-short launch's answer", launched)
			endErr := testwait.Receive(t, "the end's answer", ended)
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if endErr == nil {
				t.Fatalf("premise: the end over the planted fault answered nil")
			}
			for _, line := range []string{endsAgain, writesAgain} {
				want := 0
				if line == tc.line {
					want = 1
				}
				if got := len(h.records.of(line)); got != want {
					t.Fatalf("after the failed end (%v) the lines %q = %d, want %d: the line names what the claim's next decision does\nlog:\n%s",
						endErr, line, got, want, h.logs.String())
				}
			}
			first := h.store.load(testToken)
			mu.Lock()
			failing = false
			mu.Unlock()
			if tc.resumed {
				flag.set(0)
			}

			h.advance(h.deps.Timeouts.Probe)
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

			c, stored := h.claim(), h.store.load(testToken)
			if c.State != StateQueued || stored.State != StateQueued || c.Locator != nil || h.starts(testToken) != 0 {
				t.Fatalf("the end answered %v and left the claim stored %s; one probe interval after the fault cleared the claim is %s, stored %s, process %v, starts %d; want the start ended again, queued with no process",
					endErr, first.State, c.State, stored.State, c.Locator, h.starts(testToken))
			}
			owed.want(t, pause, tc.owed)
		})
	}
}

type spawnCutThenLands struct {
	*fake.Runtime
	entered chan struct{}
	calls   atomic.Int32
}

func (s *spawnCutThenLands) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if s.calls.Add(1) > 1 {
		return s.Runtime.Spawn(ctx, spec)
	}
	s.entered <- struct{}{}
	<-ctx.Done()
	return runtime.Locator{}, ctx.Err()
}

func TestALaunchWrittenAfterAFailedWriteOfAPausesOwedLaunchLeavesNoLaunchOwedToALaterEnd(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	h := newBareHarness(t)
	flag := &pauseFlag{}
	owed := &owedLaunches{}
	var standsFaults, oweFaults atomic.Int32
	standsFaults.Store(1)
	oweFaults.Store(2)
	gated := &spawnCutThenLands{Runtime: h.rt, entered: make(chan struct{}, 1)}
	h.deps.Runtime = gated
	h.deps.Paused, h.deps.PausedController = flag.Paused, flag.ControllerPaused
	h.deps.PauseStands = func(ctx context.Context, p int64) error {
		if standsFaults.Add(-1) >= 0 {
			return errors.New("planted: the store cannot be reached")
		}
		return owed.stands(ctx, p)
	}
	h.deps.PauseLaunchOwed = func(ctx context.Context, c Claim, p int64, stopped bool, write func(context.Context) error) error {
		if oweFaults.Add(-1) >= 0 {
			return brokenConnection()
		}
		return owed.record(ctx, c, p, stopped, write)
	}
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	launched := make(chan error, 1)
	go func() { launched <- h.m.Handle(h.ctx, RequestSpawn{Claim: testToken}) }()
	testwait.Receive(t, "the launch reaching the runtime", gated.entered)
	flag.set(pause)
	ended := make(chan error, 1)
	go func() { ended <- h.m.Handle(h.ctx, pauseEnd(testToken, pause)) }()
	testwait.Receive(t, "the cut-short launch's answer", launched)
	if err := testwait.Receive(t, "the end's answer", ended); err == nil {
		t.Fatal("the premise: the end over the planted read fault answered nil")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	flag.set(0)
	h.advance(h.deps.Timeouts.Probe)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if left := oweFaults.Load(); left != 1 {
		t.Fatalf("the premise: after the resume the claim's own retry of the end asked the write of the launch its pause owes %d time(s), want once, on the first planted fault", 2-left)
	}
	_ = h.m.Handle(h.ctx, RequestSpawn{Claim: testToken})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if c := h.claim(); c.Locator == nil || oweFaults.Load() > 0 {
		t.Fatalf("the premise: after the spawn the claim is %s with process %+v and %d planted write faults left; want it launched by the spawn, the repair of the owed write having met the second fault",
			c.State, c.Locator, oweFaults.Load())
	}

	if err := h.m.Handle(h.ctx, RequestEnd{Claim: testToken, Reason: "the work is done"}); err != nil {
		t.Fatalf("the end of the launched claim: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	owed.want(t, pause, false)
	const landed = "supervise: a claim write landed, so the claim write the database did not take is owed no longer"
	repaired := h.records.of(landed)
	if len(repaired) != 1 {
		t.Fatalf("lines %q = %d, want one, at the spawn's admission of the queued claim\nlog:\n%s", landed, len(repaired), h.logs.String())
	}
	method, _ := repaired[0].attr("store")
	if state, ok := repaired[0].attr("state"); method.String() != "AdmitClaim" || !ok || state.String() != string(StateQueued) {
		t.Fatalf("the line %q names store %v and state %v (present %t), want the spawn's AdmitClaim write of the queued claim: that write took the place of the owed end's write, which was never made",
			landed, method, state, ok)
	}
}

func TestAPausesEndThatLandsAfterItsFailedEndLeavesNoRetryOfTheFailedEnd(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	h := newBareHarness(t)
	flag := &pauseFlag{}
	owed := &owedLaunches{}
	var standsFaults atomic.Int32
	standsFaults.Store(1)
	gated := &spawnUntilCut{Runtime: h.rt, entered: make(chan struct{}, 1)}
	h.deps.Runtime = gated
	h.deps.Paused, h.deps.PausedController = flag.Paused, flag.ControllerPaused
	h.deps.PauseStands = func(ctx context.Context, p int64) error {
		if standsFaults.Add(-1) >= 0 {
			return errors.New("planted: the store cannot be reached")
		}
		return owed.stands(ctx, p)
	}
	h.deps.PauseLaunchOwed = owed.record
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	launched := make(chan error, 1)
	go func() { launched <- h.m.Handle(h.ctx, RequestSpawn{Claim: testToken}) }()
	testwait.Receive(t, "the launch reaching the runtime", gated.entered)
	flag.set(pause)
	ended := make(chan error, 1)
	go func() { ended <- h.m.Handle(h.ctx, pauseEnd(testToken, pause)) }()
	testwait.Receive(t, "the cut-short launch's answer", launched)
	if err := testwait.Receive(t, "the end's answer", ended); err == nil {
		t.Fatal("the premise: the end over the planted read fault answered nil")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if err := h.m.Handle(h.ctx, pauseEnd(testToken, pause)); err != nil {
		t.Fatalf("the stop row's second end, while the pause stands: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if c, stored := h.claim(), h.store.load(testToken); c.State != StateQueued || stored.State != StateQueued || c.Locator != nil {
		t.Fatalf("the premise: the stop row's second end left the claim %s, stored %s, with process %+v; want it ended and queued",
			c.State, stored.State, c.Locator)
	}
	owed.want(t, pause, true)
	h.m.mu.Lock()
	stale := h.m.cutShortEnd
	h.m.mu.Unlock()
	if stale != nil {
		t.Fatalf("after the stop row's second end landed the claim still holds a retry of the end that failed, for pause %d; want none, or a later start a stop cuts short is ended again under that pause",
			stale.Pause)
	}
}
