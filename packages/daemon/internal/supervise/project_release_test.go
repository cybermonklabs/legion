package supervise

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestAProjectReleasesEndOfAClaimInATurnWaitsForItsBoundThenCutsTheTurn(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{true, false} {
		t.Run(map[bool]string{true: "the project release's end", false: "control: a backlog's end"}[release], func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "Continue testing.", ID: "outbox:9", Phase: phase.Testing, Generation: 1})
			h.must(StreamTurnStart{Claim: h.token})
			h.wantState(StateWorking)

			end := RequestEnd{Claim: h.token, Reason: "the issue's pods move", ProjectRelease: release}
			if err := h.handle(end); !errors.Is(err, ErrInTurn) {
				t.Fatalf("the end before the bound = %v, want ErrInTurn", err)
			}
			h.wantState(StateWorking)
			if h.claim().ProjectReleaseStopped {
				t.Fatal("an end that changed nothing marked the claim")
			}

			end.CutsTurn = true
			h.must(end)
			h.wantState(StateQueued)
			got := h.claim()
			if got.ProjectReleased() != release || h.store.load(h.token).ProjectReleaseStopped != release {
				t.Fatalf("after the cut the claim is marked %t, stored %t; want %t", got.ProjectReleaseStopped, h.store.load(h.token).ProjectReleaseStopped, release)
			}
			p := got.Pending
			switch {
			case release && (p == nil || p.Task != "Continue testing." || !p.Interrupted || !p.ConfirmedAt.IsZero()):
				t.Fatalf("after the release's cut pending %+v, want the phase task kept, interrupted and unconfirmed", p)
			case !release && p != nil:
				t.Fatalf("after the backlog's cut pending %+v, want the phase task retired", p)
			}
		})
	}
}

func TestAProjectReleasesEndTakesTheClaimOutOfItsRound(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{true, false} {
		t.Run(map[bool]string{true: "the project release's end", false: "control: the daemon's end"}[release], func(t *testing.T) {
			t.Parallel()
			h := updateHarness(t, podUpdateContract)
			h.reach(StateIdle)
			h.openUpdate(testRound, testReasons)
			h.wantRound(testRound)
			h.must(RequestEnd{Claim: h.token, Reason: "the issue's pods move", ProjectRelease: release})
			h.wantState(StateQueued)
			want := testRound
			if release {
				want = ""
			}
			if got, stored := h.claim().UpdateRound, h.store.load(h.token).UpdateRound; got != want || stored != want {
				t.Fatalf("after the end the claim's round is %q, stored %q; want %q", got, stored, want)
			}
		})
	}
}

func TestTheProjectReleasesMarkIsItsEndsAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		then   func(h *harness)
		marked bool
	}{
		{name: "the control: nothing after the release's end", then: func(*harness) {}, marked: true},
		{name: "an operator's stop after it", then: func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) }},
		{name: "a close of the issue after it", then: func(h *harness) { h.must(RequestIssueClose{Claim: h.token}) }},
		{name: "the boot's start after it", then: func(h *harness) { h.must(RequestSpawn{Claim: h.token}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			h.must(RequestEnd{Claim: h.token, Reason: "the project release ends it", ProjectRelease: true})
			if c, stored := h.claim(), h.store.load(h.token); !c.ProjectReleased() || !stored.ProjectReleaseStopped {
				t.Fatalf("after the release's end the claim is %s, marked %t, stored marked %t; want queued and marked",
					c.State, c.ProjectReleaseStopped, stored.ProjectReleaseStopped)
			}
			tc.then(h)
			if got, stored := h.claim().ProjectReleaseStopped, h.store.load(h.token).ProjectReleaseStopped; got != tc.marked || stored != tc.marked {
				t.Fatalf("the mark is %t, stored %t; want %t", got, stored, tc.marked)
			}
		})
	}

	t.Run("a claim whose session had already ended is not marked", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateIdle)
		h.must(RequestEnd{Claim: h.token, Reason: "the daemon ends it"})
		h.must(RequestEnd{Claim: h.token, Reason: "the project release ends it", ProjectRelease: true})
		if c := h.claim(); c.ProjectReleased() || h.store.load(h.token).ProjectReleaseStopped {
			t.Fatal("the release marked a claim whose session had already ended")
		}
	})
}

func TestAProjectReleasesEndKeepsThePendingPhaseTaskForTheBootsStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "Continue testing.", ID: "outbox:7", Phase: phase.Testing, Generation: 1})
	h.must(RequestEnd{Claim: testToken, Reason: "the project release ends it", ProjectRelease: true})
	h.wantState(StateQueued)
	if pending := h.claim().Pending; pending == nil || pending.Task != "Continue testing." || pending.Phase != phase.Testing {
		t.Fatalf("after the project release's end pending %+v, want the phase task kept", pending)
	}
	h.restart()
	h.must(RequestSpawn{Claim: testToken})
	h.reach(StateReady)
	if pending := h.claim().Pending; pending == nil || pending.Task != "Continue testing." {
		t.Fatalf("after the boot's start pending %+v, want the original phase task", pending)
	}
	if prompts := h.wantPrompts(2); prompts[1].Message != prompts[0].Message {
		t.Fatalf("the boot's start sent %q, want the task the ended session was given, %q", prompts[1].Message, prompts[0].Message)
	}
}

type releaseLaunchWriteFault struct {
	*memStore
	err error
}

func (s releaseLaunchWriteFault) PutClaim(ctx context.Context, c Claim) (bool, error) {
	if c.State == StateLaunching {
		return false, s.err
	}
	return s.memStore.PutClaim(ctx, c)
}

func TestAReleasedClaimKeepsItsMarkWhenTheLaunchWriteFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	released := h.claim()
	fault := brokenConnection()
	h.deps.Store = releaseLaunchWriteFault{memStore: h.store, err: fault}
	h.restart()

	if err := h.handle(RequestSpawn{Claim: h.token}); !errors.Is(err, fault) {
		t.Fatalf("start the released claim: %v, want the launch write error", err)
	}
	h.wantStarts(h.token, 1)
	if stored := h.store.load(h.token); !stored.ProjectReleased() || stored.Generation != released.Generation || stored.Locator != nil {
		t.Errorf("store after the failed launch write: state=%s generation=%d release stop=%t locator=%+v, want the original queued release",
			stored.State, stored.Generation, stored.ProjectReleaseStopped, stored.Locator)
	}
	if held := h.claim(); !held.ProjectReleaseStopped {
		t.Errorf("the machine lost the release stop while the launch write is owed")
	}

	h.deps.Store = h.store
	h.restart()
	h.must(RequestSpawn{Claim: h.token})
	h.wantStarts(h.token, 2)
	if stored := h.store.load(h.token); stored.State != StateLaunching || stored.Generation != released.Generation+1 ||
		stored.ProjectReleaseStopped || stored.Locator == nil {
		t.Fatalf("store after the restored start: state=%s generation=%d release stop=%t locator=%+v, want the replacement launch",
			stored.State, stored.Generation, stored.ProjectReleaseStopped, stored.Locator)
	}
}

func TestAReleasedClaimKeepsItsMarkThroughARebootWhilePaced(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	generation := h.generation()

	h.must(RequestSpawn{Claim: h.token})
	h.wantWaitingWake(WakeLaunch)
	h.wantStarts(h.token, 1)
	if stored := h.store.load(h.token); !stored.UnfinishedLaunch() || stored.Generation != generation || !stored.ProjectReleaseStopped {
		t.Errorf("store while pacing holds the launch: state=%s generation=%d release stop=%t, want the original generation and its release stop",
			stored.State, stored.Generation, stored.ProjectReleaseStopped)
	}

	h.restart()
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
		t.Fatalf("release the unfinished launch: %t, %v", released, err)
	}
	if stored := h.store.load(h.token); !stored.ProjectReleased() || stored.Generation != generation {
		t.Errorf("store after requeueing: state=%s generation=%d release stop=%t, want the original queued release",
			stored.State, stored.Generation, stored.ProjectReleaseStopped)
	}
	h.restart()
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
		t.Fatalf("the next boot could not take up the requeued release start: %t, %v", released, err)
	}
	h.must(RequestSpawn{Claim: h.token, Unfinished: true})
	h.wantStarts(h.token, 2)
	if stored := h.store.load(h.token); stored.State != StateLaunching || stored.Generation != generation+1 || stored.ProjectReleaseStopped {
		t.Fatalf("store after the unfinished launch starts: state=%s generation=%d release stop=%t, want the replacement launch",
			stored.State, stored.Generation, stored.ProjectReleaseStopped)
	}
}

func TestAReleaseRestartOnlyStartsTheGenerationItsReleaseStopped(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	first := ReleaseStart{Generation: h.generation(), Row: 12}
	h.must(RequestSpawn{Claim: h.token, ReleaseStart: &first})
	h.wantStarts(h.token, 2)
	h.relaunched()
	if pending := h.pending(); !relaunchTask(pending.ID) {
		t.Fatalf("the resumed architect queued %+v, want the relaunch notice", pending)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	generation := h.generation()
	if !h.claim().ProjectReleased() || generation == first.Generation {
		t.Fatalf("the second release did not stop a new generation: %+v", h.claim())
	}

	delayed := ReleaseStart{Generation: first.Generation, Row: 13}
	h.must(RequestSpawn{Claim: h.token, ReleaseStart: &delayed})
	h.wantStarts(h.token, 2)
	if stored := h.store.load(h.token); !stored.ProjectReleased() || stored.Generation != generation ||
		stored.LastStartRow != first.Row {
		t.Fatalf("the first release's delayed restart changed the second release's claim: %+v", stored)
	}

	current := ReleaseStart{Generation: generation, Row: 14}
	h.must(RequestSpawn{Claim: h.token, ReleaseStart: &current})
	h.wantStarts(h.token, 3)
	if stored := h.store.load(h.token); stored.Generation != generation+1 || stored.LastStartRow != current.Row ||
		stored.ProjectReleaseStopped {
		t.Fatalf("the second release's restart did not take its own claim: %+v", stored)
	}
}

func TestAReleaseRestartYieldsToNativeCustodyWhilePaced(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.pace = pacedDeps(wakeRate)
	h.pace(&h.deps)
	var held atomic.Bool
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
		return token == h.token && held.Load(), nil
	}
	var due atomic.Int32
	h.deps.TaskStartDue = func(c Claim, _ func()) {
		if c.Token == h.token && c.State == StateQueued {
			due.Add(1)
		}
	}
	h.restart()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	released := h.claim()
	start := ReleaseStart{Generation: released.Generation, Row: 12}
	h.must(RequestSpawn{Claim: h.token, ReleaseStart: &start})
	h.wantWaitingWake(WakeLaunch)
	h.wantStarts(h.token, 1)

	if err := h.m.ReserveTaskClaim(func(Claim) error {
		if h.m.mu.TryLock() {
			h.m.mu.Unlock()
			t.Error("the native reservation ran outside the claim lock")
		}
		held.Store(true)
		return nil
	}); err != nil {
		t.Fatalf("reserve the native launch while the release restart waits: %v", err)
	}
	h.advance(h.deps.WakePace.Interval + wakePart)
	h.wantStarts(h.token, 1)
	if stored := h.store.load(h.token); !stored.ProjectReleased() || stored.Generation != released.Generation ||
		stored.Session != released.Session || stored.Start != (StartWork{}) || due.Load() != 1 {
		t.Fatalf("the paced restart did not hand the kept architect to the task roster: %+v, task wakes=%d", stored, due.Load())
	}
}

func TestAReleaseRestartThatFindsNativeCustodyQueuesTheClaimForTheRoster(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	var held atomic.Bool
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
		return token == h.token && held.Load(), nil
	}
	var due atomic.Int32
	h.deps.TaskStartDue = func(c Claim, _ func()) {
		if c.Token == h.token && c.State == StateQueued && c.ProjectReleased() {
			due.Add(1)
		}
	}
	h.restart()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	released := h.claim()
	held.Store(true)
	start := ReleaseStart{Generation: released.Generation, Row: 12}
	h.must(RequestSpawn{Claim: h.token, ReleaseStart: &start})
	h.wantStarts(h.token, 1)
	if stored := h.store.load(h.token); !stored.ProjectReleased() || stored.Generation != released.Generation ||
		stored.Session != released.Session || stored.LastStartRow != released.LastStartRow || stored.BootRelaunchOwed ||
		due.Load() != 1 {
		t.Fatalf("the release restart did not hand the kept architect native custody holds to the task roster: %+v, task wakes=%d",
			stored, due.Load())
	}
}

// A paced release restart records its start row only when the try its turn runs passes the custody read: a restart
// that native custody took during the wait started nothing, so its row lifts no stop and moves no start.
func TestAPacedReleaseRestartRecordsItsStartRowOnlyWhenItsTurnStartsTheProcess(t *testing.T) {
	t.Parallel()
	for _, taken := range []bool{false, true} {
		name := "the turn starts the process"
		if taken {
			name = "native custody took the claim during the wait"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, rootClaim())
			h.pace = pacedDeps(wakeRate)
			h.pace(&h.deps)
			var held atomic.Bool
			h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
				return token == h.token && held.Load(), nil
			}
			var due atomic.Int32
			h.deps.TaskStartDue = func(c Claim, _ func()) {
				if c.Token == h.token && c.ProjectReleased() {
					due.Add(1)
				}
			}
			h.restart()
			h.reach(StateIdle)
			h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
			released := h.claim()
			start := ReleaseStart{Generation: released.Generation, Row: released.LastStartRow + 12}
			h.must(RequestSpawn{Claim: h.token, ReleaseStart: &start})
			h.wantWaitingWake(WakeLaunch)
			h.wantStarts(h.token, 1)
			if taken {
				if err := h.m.ReserveTaskClaim(func(Claim) error {
					held.Store(true)
					return nil
				}); err != nil {
					t.Fatalf("reserve the native launch while the release restart waits: %v", err)
				}
			}
			h.advance(h.deps.WakePace.Interval + wakePart)
			stored := h.store.load(h.token)
			if !taken {
				h.wantStarts(h.token, 2)
				if stored.LastStartRow != start.Row || stored.Generation != released.Generation+1 || stored.ProjectReleaseStopped {
					t.Fatalf("the turn that started the released architect did not record its restart's row %d: %+v", start.Row, stored)
				}
				return
			}
			h.wantStarts(h.token, 1)
			if !stored.ProjectReleased() || stored.Generation != released.Generation ||
				stored.LastStartRow != released.LastStartRow || due.Load() != 1 {
				t.Fatalf("the restart native custody refused at its turn moved the start row from %d: %+v, task wakes=%d",
					released.LastStartRow, stored, due.Load())
			}
		})
	}
}

// A release restart's later try decides custody as its first try does: the relaunch at the probe that finds native
// custody holds the claim queues it, released and with nothing started, for the task roster.
func TestAReleaseRestartRetriedAtItsProbeYieldsToNativeCustodyAsItsFirstTryDoes(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	var held, unread atomic.Bool
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
		return token == h.token && held.Load(), nil
	}
	h.deps.PendingTaskImport = func(context.Context, Claim) (bool, error) {
		if unread.Load() {
			return false, errors.New("the store did not answer")
		}
		return false, nil
	}
	var due atomic.Int32
	h.deps.TaskStartDue = func(c Claim, _ func()) {
		if c.Token == h.token && c.ProjectReleased() {
			due.Add(1)
		}
	}
	h.restart()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	released := h.claim()

	unread.Store(true)
	if err := h.handle(RequestSpawn{Claim: h.token}); !errors.Is(err, ErrLaunchWaits) {
		t.Fatalf("start the released architect while its task import cannot be read: %v, want a launch that waits", err)
	}
	unread.Store(false)
	held.Store(true)
	h.advance(h.deps.Timeouts.Probe)
	h.wantStarts(h.token, 1)
	if stored := h.store.load(h.token); !stored.ProjectReleased() || stored.Generation != released.Generation ||
		stored.Session != released.Session || stored.Start != (StartWork{}) || stored.BootRelaunchOwed || due.Load() != 1 {
		t.Fatalf("the retried release restart did not hand the kept architect native custody holds to the task roster: %+v, task wakes=%d",
			stored, due.Load())
	}
}

// A release restart's later try that cannot read custody waits for the probe again, as its first try does, and then
// starts the released architect.
func TestAReleaseRestartRetriedAtItsProbeWaitsAgainWhenCustodyCannotBeRead(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	var taskUnread, importUnread atomic.Bool
	h.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) {
		if taskUnread.Load() {
			return false, errors.New("the store did not answer")
		}
		return false, nil
	}
	h.deps.PendingTaskImport = func(context.Context, Claim) (bool, error) {
		if importUnread.Load() {
			return false, errors.New("the store did not answer")
		}
		return false, nil
	}
	h.restart()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	released := h.claim()

	importUnread.Store(true)
	if err := h.handle(RequestSpawn{Claim: h.token}); !errors.Is(err, ErrLaunchWaits) {
		t.Fatalf("start the released architect while its task import cannot be read: %v, want a launch that waits", err)
	}
	importUnread.Store(false)
	taskUnread.Store(true)
	h.advance(h.deps.Timeouts.Probe)
	h.wantStarts(h.token, 1)
	taskUnread.Store(false)
	h.advance(h.deps.Timeouts.Probe)
	h.wantStarts(h.token, 2)
	if stored := h.store.load(h.token); stored.Generation != released.Generation+1 || stored.Session != released.Session ||
		stored.ProjectReleaseStopped || stored.Locator == nil {
		t.Fatalf("the release restart did not start the released architect once custody could be read again: %+v", stored)
	}
}

func TestAReleaseRestartKeepsItsMarkUntilTheProcessCheck(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	var checked atomic.Bool
	h.deps.CheckProcessStart = func(_ context.Context, c Claim) error {
		if c.State == StateLaunching && c.ProjectReleaseStopped {
			checked.Store(true)
			return ErrReleasedArchitectLeft
		}
		return nil
	}
	h.restart()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	released := h.claim()
	start := ReleaseStart{Generation: released.Generation, Row: 12}
	h.must(RequestSpawn{Claim: h.token, ReleaseStart: &start})
	h.wantStarts(h.token, 1)
	if stored := h.store.load(h.token); !checked.Load() || !stored.ProjectReleased() ||
		stored.Generation != released.Generation+1 || stored.Session != released.Session ||
		len(stored.BootTokenHash) != 0 || stored.Start != (StartWork{}) {
		t.Fatalf("the process check did not retire its tentative release restart: %+v", stored)
	}
	if stored := h.store.load(h.token); stored.LastStartRow != released.LastStartRow {
		t.Fatalf("the refused release restart kept its start row %d, want the row before it, %d", stored.LastStartRow, released.LastStartRow)
	}
}

func TestAnUnfinishedReleaseRestartKeepsTheClaimQueuedForItsTaskImport(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.pace = pacedDeps(wakeRate)
	h.pace(&h.deps)
	var pending, native atomic.Bool
	h.deps.PendingTaskImport = func(_ context.Context, c Claim) (bool, error) {
		return c.Token == h.token && pending.Load(), nil
	}
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
		return token == h.token && native.Load(), nil
	}
	var roster atomic.Int32
	h.deps.TaskStartDue = func(c Claim, _ func()) {
		if c.Token == h.token && c.ProjectReleased() {
			roster.Add(1)
		}
	}
	h.restart()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	released := h.claim()
	h.must(RequestSpawn{Claim: h.token, ReleaseStart: &ReleaseStart{Generation: released.Generation, Row: 12}})
	h.wantWaitingWake(WakeLaunch)
	h.restart()
	if requeued, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !requeued {
		t.Fatalf("the boot did not requeue the interrupted release start: %t, %v", requeued, err)
	}
	if got := h.store.load(h.token); !got.ProjectReleased() || !got.BootRelaunchOwed {
		t.Fatalf("the replay control did not set up a queued released architect with an unfinished launch: %+v", got)
	}

	pending.Store(true)
	wake := RequestSpawn{Claim: h.token, Unfinished: true, UnfinishedGeneration: new(released.Generation)}
	err := h.m.Handle(h.ctx, wake)
	if !errors.Is(err, ErrRetryOwedRelaunch) {
		t.Errorf("the unfinished release wake must remain owed until import: %v", err)
	}
	if got := h.store.load(h.token); !got.ProjectReleased() || !got.BootRelaunchOwed ||
		got.Generation != released.Generation || got.Session != released.Session {
		t.Fatalf("the unfinished release wake must leave the same claimed process queued: %+v", got)
	}

	if err := h.m.ReserveTaskClaim(func(Claim) error {
		native.Store(true)
		pending.Store(false)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.must(wake)
	h.wantStarts(h.token, 1)
	if got := h.store.load(h.token); !got.ProjectReleased() || got.BootRelaunchOwed ||
		got.Generation != released.Generation || got.Session != released.Session || roster.Load() != 1 {
		t.Fatalf("the recovery wake did not yield the same session to the native roster: %+v, roster wakes=%d", got, roster.Load())
	}
}

// A pause's bare restart of the root architect a daemon end queued reaches the machine as a release restart that
// binds no generation (ReleaseStart{Generation: 0}). It starts the architect exactly when a start of the same row that
// carries no ReleaseStart does: at once when native task custody does not hold the claim, and never
// when it does, where it hands the queued claim to the task roster and records no start row.
func TestABareRootRestartAfterADaemonEndStartsTheArchitectUnlessNativeCustodyHoldsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		native  bool
		release bool
		starts  bool
		roster  int32
		row     bool
	}{
		{name: "no native custody, the bare restart", release: true, starts: true, row: true},
		{name: "control: no native custody, a start that is no release restart", starts: true},
		{name: "native custody holds the claim, the bare restart", native: true, release: true, roster: 1},
		{name: "control: native custody holds the claim, a start that is no release restart", native: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, rootClaim())
			var held atomic.Bool
			h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
				return token == h.token && held.Load(), nil
			}
			var roster atomic.Int32
			h.deps.TaskStartDue = func(c Claim, _ func()) {
				if c.Token == h.token && c.State == StateQueued {
					roster.Add(1)
				}
			}
			h.restart()
			h.reach(StateIdle)
			h.must(RequestEnd{Claim: h.token, Reason: "project legion is paused"})
			ended := h.claim()
			if ended.State != StateQueued || ended.ProjectReleaseStopped || !ended.treeRoot() {
				t.Fatalf("fixture: the daemon's end left %+v, want the root architect queued and not stopped by a release", ended)
			}
			held.Store(tc.native)
			spawn := RequestSpawn{Claim: h.token, Start: StartWork{Generation: 1}, CallerRetriesAdmission: true}
			row := ended.LastStartRow + 12
			if tc.release {
				spawn.ReleaseStart = &ReleaseStart{Generation: 0, Row: row}
			}
			if err := h.handle(spawn); err != nil {
				t.Fatalf("the start answered %v, want it handled", err)
			}
			h.advance(h.deps.Timeouts.Probe)
			stored := h.store.load(h.token)
			if tc.starts {
				h.wantStarts(h.token, 2)
				if stored.Generation != ended.Generation+1 {
					t.Fatalf("the started architect is at generation %d, want %d", stored.Generation, ended.Generation+1)
				}
			} else {
				h.wantStarts(h.token, 1)
				if stored.State != StateQueued || stored.Generation != ended.Generation || stored.Session != ended.Session {
					t.Fatalf("the start native custody holds changed the queued architect: %+v, want it queued at generation %d with session %q",
						stored, ended.Generation, ended.Session)
				}
			}
			wantRow := ended.LastStartRow
			if tc.row {
				wantRow = row
			}
			if stored.LastStartRow != wantRow || roster.Load() != tc.roster {
				t.Fatalf("the start recorded start row %d and asked the roster %d times, want row %d and %d asks",
					stored.LastStartRow, roster.Load(), wantRow, tc.roster)
			}
		})
	}
}

// A paced release restart records its start row in the write that admits it, so a daemon that stops while the
// restart's turn waits keeps the row: the claim the next daemon rebuilds holds it, with no process started.
func TestAPacedReleaseRestartKeepsItsStartRowThroughAStopWhileItsTurnWaits(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.pace = pacedDeps(wakeRate)
	h.pace(&h.deps)
	h.restart()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	released := h.claim()
	start := ReleaseStart{Generation: released.Generation, Row: released.LastStartRow + 12}
	h.must(RequestSpawn{Claim: h.token, ReleaseStart: &start})
	h.wantWaitingWake(WakeLaunch)
	h.wantStarts(h.token, 1)
	kept := h.store.load(h.token)
	if kept.LastStartRow != start.Row || !kept.ProjectReleaseStopped || kept.Generation != released.Generation ||
		kept.Locator != nil || !bytes.Equal(kept.BootTokenHash, released.BootTokenHash) {
		t.Fatalf("while the turn waits the store holds %+v, want the released claim at generation %d with start row %d and no new launch try",
			kept, released.Generation, start.Row)
	}
	h.restart()
	if rebuilt := h.claim(); rebuilt.LastStartRow != start.Row {
		t.Fatalf("the daemon that stopped while the turn waited rebuilt %+v, want start row %d", rebuilt, start.Row)
	}
}

// A paced release restart that native custody refuses at its turn writes back the start row its admission
// replaced, in the write that queues the claim for the task roster. A person's stop from before the restart then
// holds again, so the roster is given a claim whose stop holds, and it starts nothing of the stopped task.
func TestAReleaseRestartRefusedAtItsTurnGivesBackItsStartRowAndAPersonsStopHoldsAgain(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.pace = pacedDeps(wakeRate)
	h.pace(&h.deps)
	var held atomic.Bool
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) {
		return token == h.token && held.Load(), nil
	}
	var mu sync.Mutex
	var handed []Claim
	h.deps.TaskStartDue = func(c Claim, _ func()) {
		if c.Token == h.token {
			mu.Lock()
			defer mu.Unlock()
			handed = append(handed, c)
		}
	}
	h.restart()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
	stopped := h.store.load(h.token)
	stopped.StoppedStartRow = stopped.LastStartRow + 7
	if _, err := h.store.PutClaim(h.ctx, stopped); err != nil {
		t.Fatal(err)
	}
	h.pace = nil
	h.restart()
	before := h.claim()
	if !before.ProjectReleased() || !before.StopHolds() {
		t.Fatalf("fixture: the claim is %+v, want it released with a person's stop holding", before)
	}
	start := ReleaseStart{Generation: before.Generation, Row: before.StoppedStartRow + 5}
	h.must(RequestSpawn{Claim: h.token, ReleaseStart: &start})
	h.wantWaitingWake(WakeLaunch)
	if waiting := h.store.load(h.token); waiting.LastStartRow != start.Row || waiting.StopHolds() {
		t.Fatalf("while the turn waits the store holds start row %d with the stop holding: %t, want the restart's row %d, written after the stop",
			waiting.LastStartRow, waiting.StopHolds(), start.Row)
	}
	if err := h.m.ReserveTaskClaim(func(Claim) error {
		held.Store(true)
		return nil
	}); err != nil {
		t.Fatalf("reserve the native launch while the release restart waits: %v", err)
	}
	h.advance(h.deps.WakePace.Interval + wakePart)
	h.wantStarts(h.token, 1)
	after := h.store.load(h.token)
	if !after.ProjectReleased() || after.Generation != before.Generation || after.LastStartRow != before.LastStartRow ||
		after.StoppedStartRow != before.StoppedStartRow || !after.StopHolds() {
		t.Fatalf("the restart custody refused at its turn left %+v, want it released at generation %d with start row %d and the stop at %d holding",
			after, before.Generation, before.LastStartRow, before.StoppedStartRow)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(handed) != 1 || !handed[0].StopHolds() || handed[0].LastStartRow != before.LastStartRow {
		t.Fatalf("the roster was given %+v, want one claim whose stop holds at start row %d", handed, before.LastStartRow)
	}
}

// A release restart the machine finds no longer holding its claim starts nothing. Where the claim's launch waits out
// the window after a refused claim write for its admission, the restart answers that wait, so its caller retries it
// when the window's launch is made or refused; otherwise it finishes and logs why.
func TestAReleaseRestartThatNoLongerHoldsItsClaimWaitsForItsAdmissionOrSaysWhyItFinishes(t *testing.T) {
	t.Parallel()
	t.Run("the claim's launch waits for its admission", func(t *testing.T) {
		t.Parallel()
		h, s := refusingHarness(t, rootClaim())
		s.refuseWhere(func(method string, c Claim) bool { return method == "PutClaim" && c.State == StateLaunching })
		if err := h.handle(RequestSpawn{Claim: h.token}); err == nil {
			t.Fatal("fixture: the store took the launching write it refuses")
		}
		if err := h.handle(RequestSpawn{Claim: h.token}); err != nil {
			t.Fatalf("fixture: the start in the window after the refused write answered %v", err)
		}
		if got := h.state(); got != StateLaunching || h.m.SpawnAdmissionWait() == nil {
			t.Fatalf("fixture: the start in the window left the claim %s, want its launch waiting out the window for its admission", got)
		}
		err := h.handle(RequestSpawn{Claim: h.token, CallerRetriesAdmission: true, ReleaseStart: &ReleaseStart{Row: 12}})
		if !wait.OnlyRoutine(err) || !errors.Is(err, errSpawnAdmissionWaiting) {
			t.Fatalf("the release restart of the claim whose launch waits for its admission answered %v, want that routine wait", err)
		}
		h.wantStarts(h.token, 0)
		if dropped := h.records.of(releaseStartDroppedLine); len(dropped) != 0 {
			t.Fatalf("the release restart that waits logged %d drops, want none", len(dropped))
		}
	})
	t.Run("the row is before the claim's start row", func(t *testing.T) {
		t.Parallel()
		c := rootClaim()
		c.LastStartRow = 20
		h := newHarnessOf(t, c)
		if err := h.handle(RequestSpawn{Claim: h.token, CallerRetriesAdmission: true, ReleaseStart: &ReleaseStart{Row: 12}}); err != nil {
			t.Fatalf("the release restart of an earlier row answered %v, want it finished", err)
		}
		h.wantStarts(h.token, 0)
		if stored := h.store.load(h.token); stored.State != StateQueued || stored.LastStartRow != 20 {
			t.Fatalf("the release restart of an earlier row left %+v, want the claim queued at start row 20", stored)
		}
		dropped := h.records.of(releaseStartDroppedLine)
		if len(dropped) != 1 {
			t.Fatalf("the release restart of an earlier row logged %d drops, want one", len(dropped))
		}
		for key, want := range map[string]string{"claim": string(h.token), "row": "12", "state": string(StateQueued), "generation": "0",
			"release_generation": "0", "last_start_row": "20", "stopped_start_row": "0"} {
			if got, ok := dropped[0].attr(key); !ok || got.String() != want {
				t.Errorf("the drop's line carries %s=%v (%t), want %q", key, got, ok, want)
			}
		}
	})
}
