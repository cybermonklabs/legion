package supervise

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func TestLegacyBootRecoveryRequiresAnEligibleIssueAndNoStopFence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, origin, status string
		fence                int64
		starts               int
		wantErr              error
	}{
		{name: "active issue, no fence", origin: "legacy", status: "in_progress", starts: 1},
		{name: "issue left workflow", origin: "legacy", status: "backlog", wantErr: ErrStartLeft},
		{name: "unknown row cannot clear a fence", origin: "legacy", status: "in_progress", fence: 7, wantErr: ErrStartStopped},
		{name: "an unset origin is not legacy", status: "in_progress", wantErr: errLaunchOriginUnset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := true
			c := queuedClaim()
			c.State, c.Generation, c.LastStartRow = StateLaunching, 1, 19
			c.Start, c.StoppedStartRow = startOfPhase, tc.fence
			c.LaunchFrom = LaunchFrom{Origin: launchOrigin(tc.origin)}
			h, _ := refusingHarness(t, c, func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
			h.store.setIssueStatus(c.Issue, tc.status)
			if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
				t.Fatalf("release = %t, %v; want released", released, err)
			}
			if err := h.handle(RequestSpawn{Claim: h.token, Unfinished: true}); !errors.Is(err, tc.wantErr) {
				t.Errorf("legacy recovery returned %v, want %v", err, tc.wantErr)
			}
			h.wantStarts(h.token, tc.starts)
			if tc.starts != 0 {
				if got, row := lastLaunch(h, h.token); got != "legacy" || row != 0 {
					t.Fatalf("legacy recovery names (%q, %d), want (legacy, 0)", got, row)
				}
			}
			if c := h.store.load(h.token); c.LaunchFrom != (LaunchFrom{}) || c.OwedBootRelaunch() {
				t.Fatalf("the finished recovery still records %+v, boot relaunch owed %t", c.LaunchFrom, c.OwedBootRelaunch())
			}
		})
	}
}

func TestAutomaticSpawnKeepsItsOriginWithOrWithoutWakePacing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		exempt bool
	}{
		{name: "paced"},
		{name: "pacing exempt", exempt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := refusingHarness(t, queuedClaim())
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch(), Exempt: tc.exempt})
			h.wantStarts(h.token, 1)
			facts, read := h.store.lastTry(h.token)
			if !read || facts.LaunchFrom != (LaunchFrom{Origin: "automatic"}) {
				t.Fatalf("the launch gate read %t with origin %+v; want (automatic, 0)", read, facts.LaunchFrom)
			}
		})
	}
}

// A stop written after the outbox's start row was recorded on the claim (StartedBy) ends that
// start: the spawn the row then asks launches nothing, the claim stays queued with no process, and
// the spawn answers ErrStartStopped, so the row finishes without acting. The stop's fence is
// checked where the launch is made, not only where the row is accepted.
//
// The negative control is the launch gate taken out of launchTries (admitTry), under which the
// spawn after the stop starts a process.
func TestAStopAfterItsStartWasRecordedLeavesTheStartUnlaunched(t *testing.T) {
	t.Parallel()
	holds := true
	h, _ := refusingHarness(t, queuedClaim(), func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
	if err := h.m.StartedBy(h.ctx, StartRow{ID: 7}); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.must(operatorStop)

	err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(7)})
	h.wantStarts(testToken, 0)
	if !errors.Is(err, ErrStartStopped) {
		t.Fatalf("the spawn of start row 7 after the stop answered %v, want ErrStartStopped", err)
	}
	if got, stored := h.claim(), h.store.load(testToken); got.State != StateQueued || got.Locator != nil || stored.State != StateQueued {
		t.Fatalf("after the stopped start's spawn the claim is %s with process %+v and stored %s, want it queued with none",
			got.State, got.Locator, stored.State)
	}
}

// A start's launch parked at its issue pod's gate, written launching with no process, is ended by
// an operator's stop while it waits: the grant that comes after starts nothing and the claim stays
// queued. This pins the stop the launch gate's read of the row holds to (admitTry: the row still
// launching at the try's generation); the stop's let-go drops the parked wake first (letGo), so
// the grant's decision finds nothing to run.
func TestAStopWhileAStartWaitsAtThePodsGateLeavesTheStartUnlaunched(t *testing.T) {
	t.Parallel()
	holds := true
	h := podHarness(t, "")
	stepStandsAnswering(&holds, nil)(&h.deps)
	first, second := h.endedPodRole(claim.RoleArchitect), h.endedPodRole(claim.RoleImplementer)
	h.mustPostTo(first.m, RequestSpawn{Claim: first.token, From: AskedLaunch(), Exempt: true})
	h.wantStarts(first.token, 1)
	h.parks(second, RequestSpawn{Claim: second.token, Start: startOfPhase, From: WorkflowLaunch(7)}, 0)

	if err := h.postPromptly(second, RequestStop{Claim: second.token, By: AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("the operator's stop of the second, whose start waits at the pod's gate: %v", err)
	}
	h.loadEnds(first)
	h.settle(second.m)

	h.wantStarts(second.token, 0)
	if got := h.claimOf(second.m); got.State != StateQueued || got.Locator != nil {
		t.Fatalf("after the stop and the pod's grant the second is %s with process %+v, want it queued with none", got.State, got.Locator)
	}
}

// leavesAfterTheLaunchCheck is the store whose tree lifecycle check of a launch (CheckLaunch)
// answers as memStore's, and then has the claim's issue move to backlog, as a person's move that
// commits after that check and before the launch's try.
type leavesAfterTheLaunchCheck struct {
	*memStore
	leave bool
}

func (s *leavesAfterTheLaunchCheck) CheckLaunch(ctx context.Context, c Claim) error {
	err := s.memStore.CheckLaunch(ctx, c)
	if s.leave {
		s.setIssueStatus(c.Issue, "backlog")
	}
	return err
}

// An issue whose status leaves the workflow after its claim's launch passed the tree lifecycle
// check (CheckLaunch) and before the launch's try starts a process launches nothing: the gate
// right before the start reads the issue's status from the store (admitTry), and a claim that
// holds no task of work its issue still holds ends with no process started, queued. The control
// row is the same launch over an issue that stays in the workflow, which starts once.
//
// The negative control is the gate's read of the issue's status taken out, under which the launch
// over the issue moved to backlog starts a process.
func TestAnIssueThatLeftTheWorkflowAfterTheLaunchCheckLaunchesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		leave  bool
		starts int
	}{
		{"the issue moves to backlog after the launch check", true, 0},
		{"the control: the issue stays in the workflow", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holds := true
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			h.store.setIssueStatus(queuedClaim().Issue, "in_progress")
			h.deps.Store = &leavesAfterTheLaunchCheck{memStore: h.store, leave: tc.leave}
			if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())

			_ = h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(7)})
			h.wantStarts(testToken, tc.starts)
			if got := h.claim(); tc.leave && (got.State != StateQueued || got.Locator != nil) {
				t.Fatalf("after the launch over the issue that left the workflow the claim is %s with process %+v, want it queued with none",
					got.State, got.Locator)
			}
		})
	}
}

// A person's retry of a claim an operator stopped launches it (dispatch://INFRA-956 R3): the
// stop's end raised the fence to the claim's newest start row (Claim.StoppedStartRow), and the
// fence holds only a launch a workflow start raised (Claim.Start), which a person's retry is not.
//
// The negative control is the gate fencing every launch on the claim's newest start row, a
// person's retry among them, under which the retry starts nothing.
func TestAPersonsRetryOfAClaimAnOperatorStoppedLaunchesIt(t *testing.T) {
	t.Parallel()
	h, _ := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	if err := h.m.StartedBy(h.ctx, StartRow{ID: 7}); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.must(operatorStop)
	if stored := h.store.load(testToken); stored.State != StateQueued || stored.StoppedStartRow != 7 {
		t.Fatalf("after the stop the store holds %s with the stop's fence at %d, want queued at 7", stored.State, stored.StoppedStartRow)
	}
	started := h.starts(testToken)

	h.must(RequestAskedRetry{Claim: testToken, By: AskedByOperator})
	if n := h.starts(testToken) - started; n != 1 {
		t.Fatalf("the operator's retry of the stopped claim started %d processes, want one", n)
	}
	if got := h.claim(); got.State != StateLaunching || got.Locator == nil {
		t.Fatalf("after the retry the claim is %s with process %+v, want it launching with the process it started", got.State, got.Locator)
	}
}

// A person's retry of a claim an operator stopped while its start's launch waited at its issue
// pod's gate launches it (dispatch://INFRA-956 R3), though the claim still holds that start
// (Claim.Start) and the stop's fence stands at its start row: the fence holds only a try a
// workflow start raised, by that try's own start row, and a person's retry is no such try.
//
// The negative control is the fence weighed for every try, under which the retry starts nothing.
func TestAPersonsRetryOfAStoppedClaimThatHoldsAStartLaunchesIt(t *testing.T) {
	t.Parallel()
	holds := true
	h := podHarness(t, "")
	stepStandsAnswering(&holds, nil)(&h.deps)
	first, second := h.endedPodRole(claim.RoleArchitect), h.endedPodRole(claim.RoleImplementer)
	h.mustPostTo(first.m, RequestSpawn{Claim: first.token, From: AskedLaunch(), Exempt: true})
	h.wantStarts(first.token, 1)
	if err := second.m.StartedBy(h.ctx, StartRow{ID: 7}); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.parks(second, RequestSpawn{Claim: second.token, Start: startOfPhase, From: WorkflowLaunch(7)}, 0)
	if err := h.postPromptly(second, RequestStop{Claim: second.token, By: AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("the operator's stop of the second, whose start waits at the pod's gate: %v", err)
	}
	h.loadEnds(first)
	h.settle(second.m)
	if got := h.claimOf(second.m); got.State != StateQueued || got.Start == (StartWork{}) || got.StoppedStartRow != 7 {
		t.Fatalf("setup: after the stop the second is %s holding the start %+v with the stop's fence at %d, want it queued, holding its start, fenced at 7",
			got.State, got.Start, got.StoppedStartRow)
	}

	if err := h.postPromptly(second, RequestAskedRetry{Claim: second.token, By: AskedByOperator}); err != nil {
		t.Fatalf("the operator's retry of the stopped second: %v", err)
	}
	h.settle(second.m)
	h.wantStarts(second.token, 1)
}

// leavesWhileTheSpecIsBuilt builds every launch as testSpecs does, and has the claim's issue move
// while it builds the first one, as a person's move that commits while a launch's spec is built:
// into Dispatch backlog where backlog is set, which leaves the issue in the workflow, and out of the
// workflow, to icebox, where it is not.
type leavesWhileTheSpecIsBuilt struct {
	*testSpecs
	store   *memStore
	leave   bool
	backlog bool
}

func (s *leavesWhileTheSpecIsBuilt) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	spec, err := s.testSpecs.SpawnSpec(ctx, c)
	if s.leave {
		s.leave = false
		if s.backlog {
			s.store.setIssueBacklogged(c.Issue)
		} else {
			s.store.setIssueStatus(c.Issue, "icebox")
		}
	}
	return spec, err
}

// An issue moved out of the workflow, or into Dispatch backlog, while its claim's launch builds its
// spec launches nothing: the launch gate reads the issue right before the runtime is asked to start
// the process, after the spec is built (start, gateTry). A move that lands after that read is met by
// the move's own stop, which stops the process the launch started (internal/daemon's
// TestABacklogMoveAfterALaunchsGateReadStopsTheProcessItStarted). The Dispatch backlog's wait
// answers ErrLaunchWaits and ends no start (StoppedStartRow stays 0), so the start that asked for
// the launch tries it again once the issue returns.
//
// The negative controls are the gate read before the spec is built, under which the launch starts a
// process, and, for the backlog, admitTry without its Backlogged case.
func TestABacklogMoveWhileALaunchsSpecIsBuiltLaunchesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		backlog bool
	}{
		{name: "a move into Dispatch backlog", backlog: true},
		{name: "a move out of the workflow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holds := true
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			h.store.setIssueStatus(queuedClaim().Issue, "in_progress")
			h.deps.Specs = &leavesWhileTheSpecIsBuilt{testSpecs: h.specs, store: h.store, leave: true, backlog: tc.backlog}
			if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())
			if tc.backlog {
				// The start row is recorded on the claim, so an end of its start would raise the fence to it.
				h.startedBy(h.m, 7)
			}

			err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(7)})
			h.wantStarts(testToken, 0)
			got := h.claim()
			if got.State != StateQueued || got.Locator != nil {
				t.Fatalf("after the launch over the issue moved while its spec was built the claim is %s with process %+v, want it queued with none",
					got.State, got.Locator)
			}
			if tc.backlog && (!errors.Is(err, ErrLaunchWaits) || got.StoppedStartRow != 0) {
				t.Fatalf("the launch over the issue moved into Dispatch backlog answered %v with stop fence %d, want ErrLaunchWaits and no start ended",
					err, got.StoppedStartRow)
			}
		})
	}
}

type earlierStartInLaunchRow struct {
	*testSpecs
	store *memStore
}

func (s *earlierStartInLaunchRow) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	// Leave the in-flight try at row 19. Only the late read sees that the row now holds the
	// older, fenced launch at the same generation.
	stored := s.store.load(c.Token)
	stored.LaunchFrom, stored.StoppedStartRow = WorkflowLaunch(7), 7
	if _, err := s.store.PutClaim(ctx, stored); err != nil {
		return runtime.SpawnSpec{}, err
	}
	return s.testSpecs.SpawnSpec(ctx, c)
}

func TestTheLateGateDoesNotAdmitAnUnfencedMemoryCopyOfAStoredFencedLaunch(t *testing.T) {
	t.Parallel()
	holds := true
	h := newBareHarness(t)
	stepStandsAnswering(&holds, nil)(&h.deps)
	h.deps.Specs = &earlierStartInLaunchRow{testSpecs: h.specs, store: h.store}
	if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.startedBy(h.m, 19)
	_ = h.handle(RequestSpawn{Claim: h.token, Start: startOfPhase, From: WorkflowLaunch(19)})
	got, read := h.store.lastTry(h.token)
	if !read || got.LaunchFrom != (LaunchFrom{Origin: "started", StartRow: 7}) || got.StoppedStartRow != 7 {
		t.Fatalf("setup: the gate read %t with pair %+v and fence %d; want (started, 7) with fence 7",
			read, got.LaunchFrom, got.StoppedStartRow)
	}
	h.wantStarts(h.token, 0)
	h.wantState(StateQueued)
}

// The boot's relaunch of a workflow start's launch the previous daemon left unfinished
// (RequestSpawn.Unfinished) launches nothing where an operator's stop landed between the boot's
// release of that launch and the boot's relaunch of it: the stop ended the boot's relaunch owed
// (Claim.RelaunchOwedAt), which the spawn reads again under the claim's lock.
//
// The negative control is the boot's relaunch weighed as the machine's own launch with no read of
// the owed mark, under which it starts a process after the stop.
func TestABootRelaunchAfterAStopThatLandedBeforeItLaunchesNothing(t *testing.T) {
	t.Parallel()
	holds := true
	c := queuedClaim()
	c.State, c.Generation, c.Start, c.LastStartRow = StateLaunching, 1, startOfPhase, 7
	c.LaunchFrom = WorkflowLaunch(7)
	h, _ := refusingHarness(t, c, func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
		t.Fatalf("the boot's release = %t, %v; want it released", released, err)
	}
	h.must(operatorStop)

	_ = h.handle(RequestSpawn{Claim: testToken, Unfinished: true})
	h.wantStarts(testToken, 0)
	if got, stored := h.claim(), h.store.load(testToken); got.State != StateQueued || got.Locator != nil || stored.State != StateQueued || stored.OwedBootRelaunch() {
		t.Fatalf("after the boot's relaunch the claim is %s with process %+v and stored %s owing %t, want it queued, owing no boot relaunch",
			got.State, got.Locator, stored.State, stored.OwedBootRelaunch())
	}
}

// writtenStart parks workflow row 7 after the first try is written, not at the earlier pacing
// gate. Recovery tests start from the row that this launch wrote, not a fabricated launching row.
func writtenStart(t *testing.T) (*harness, *pauseFlag, *refusingStore) {
	t.Helper()
	flag := &pauseFlag{}
	holds := true
	h, writes := refusingHarness(t, queuedClaim(), func(h *harness) {
		h.deps.Paused = flag.Paused
		stepStandsAnswering(&holds, nil)(&h.deps)
		pacer, _ := countedPacer(h.deps.Clock, wakepace.New(0, 1, nil), func() { flag.set(7) })
		h.deps.WakePace = WakePace{Pacer: pacer, Rate: wakeRate, Burst: 1, Interval: time.Minute / wakeRate}
	})
	h.startedBy(h.m, 7)
	h.must(RequestSpawn{Claim: h.token, Start: startOfPhase, From: WorkflowLaunch(7)})
	h.wantStarts(h.token, 0)
	if c := h.store.load(h.token); c.State != StateLaunching || c.Generation != 1 || c.Locator != nil || c.LastStartRow != 7 || !h.armed(TimerPause) {
		t.Fatalf("setup: want a written try of row 7 held by the pause; got state %s, generation %d, locator %v, last row %d, pause timer %t",
			c.State, c.Generation, c.Locator, c.LastStartRow, h.armed(TimerPause))
	}
	return h, flag, writes
}

func TestBootRelaunchFencesTheOriginalStartAfterALaterStartIsRecorded(t *testing.T) {
	t.Parallel()
	before, _, _ := writtenStart(t)
	before.startedBy(before.m, 19)
	c := before.store.load(before.token)
	if c.LastStartRow != 19 || c.Generation != 1 {
		t.Fatalf("setup: the later start should only advance the last row: row %d, generation %d", c.LastStartRow, c.Generation)
	}
	// The late gate can see a fence before the old launch's end reaches its machine. Keep
	// the stored unfinished launch in this fixture so the boot must judge it at that gate.
	c.StoppedStartRow = 7
	holds := true
	h, _ := refusingHarness(t, c, func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
		t.Fatalf("release = %t, %v; want released", released, err)
	}
	if err := h.handle(RequestSpawn{Claim: h.token, Unfinished: true}); !errors.Is(err, ErrStartStopped) {
		t.Errorf("the boot's relaunch answered %v, want ErrStartStopped for row 7, not row 19", err)
	}
	h.wantStarts(h.token, 0)
	h.wantState(StateQueued)
}

func TestRecoveryKeepsTheOriginalWorkflowStart(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"boot", "stranded", "rebuild"} {
		t.Run(path, func(t *testing.T) {
			before, flag, store := writtenStart(t)
			before.startedBy(before.m, 19)
			h := before
			c := before.store.load(before.token)
			switch path {
			case "boot", "stranded":
				holds := true
				h, _ = refusingHarness(t, c, func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
				if path == "boot" {
					if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
						t.Fatalf("release = %t, %v; want released", released, err)
					}
					h.must(RequestSpawn{Claim: h.token, Unfinished: true})
				} else {
					h.m.RelaunchUnfinished()
					h.advance(testProbe)
				}
			case "rebuild":
				flag.set(0)
				h.m.deps.WakePace = WakePace{}
				store.refuseCalls("PutClaim")
				if err := h.m.StartedBy(h.ctx, StartRow{ID: 23}); writeFailureOf(err) != WriteRefused {
					t.Fatalf("recording row 23 answered %v; want a refused write and rebuild", err)
				}
				store.refuseWhere(nil)
				h.advance(testProbe)
			}
			h.wantStarts(h.token, 1)
			if got, row := lastLaunch(h, h.token); got != "started" || row != 7 {
				t.Fatalf("the recovered launch names (%q, %d), want (started, 7)", got, row)
			}
		})
	}
}

type lostClaimWriteAnswer struct {
	Store
	lose bool
}

func (s *lostClaimWriteAnswer) PutClaim(ctx context.Context, c Claim) (bool, error) {
	over, err := s.Store.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	if s.lose {
		s.lose = false
		return false, unansweredCall("write the claim")
	}
	return over, nil
}

func TestAskedRetryTakesOverAPausedWrittenTry(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"direct", "after an unanswered lifecycle read", "refused takeover write", "lost takeover write answer"} {
		t.Run(path, func(t *testing.T) {
			h, flag, writes := writtenStart(t)
			flag.set(0)
			h.m.deps.WakePace = WakePace{}
			h.store.setIssueStatus(h.claim().Issue, "backlog")
			reads := &unansweredCheckLaunchStore{memStore: h.store}
			lost := &lostClaimWriteAnswer{Store: writes, lose: true}
			switch path {
			case "after an unanswered lifecycle read":
				reads.failing = true
				h.m.deps.Store = reads
			case "refused takeover write":
				h.store.setIssueStatus(h.claim().Issue, "in_progress")
				writes.refuseWhere(func(method string, c Claim) bool {
					return method == "PutClaim" && c.State == StateLaunching && c.Generation == 1
				})
			case "lost takeover write answer":
				h.m.deps.Store = lost
			}

			err := h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator})
			switch path {
			case "direct":
				if err != nil {
					t.Fatalf("the asked takeover answered %v", err)
				}
			case "after an unanswered lifecycle read", "lost takeover write answer":
				if err == nil || !h.armed(TimerRelaunch) {
					t.Fatalf("the unanswered store call returned %v with retry armed %t", err, h.armed(TimerRelaunch))
				}
				h.wantStarts(h.token, 0)
				if c := h.store.load(h.token); c.LaunchFrom != (LaunchFrom{Origin: "asked"}) || c.Generation != 1 {
					t.Fatalf("before the probe the store holds pair %+v at generation %d; want (asked, 0) at generation 1", c.LaunchFrom, c.Generation)
				}
				reads.failing = false
				h.advance(testProbe)
			case "refused takeover write":
				if writeFailureOf(err) != WriteRefused {
					t.Errorf("the takeover whose write was refused answered %v; want a refused write", err)
				}
				h.wantStarts(h.token, 0)
				if c := h.store.load(h.token); c.LaunchFrom != (LaunchFrom{Origin: "started", StartRow: 7}) {
					t.Fatalf("the refused takeover changed the stored pair to %+v, want (started, 7)", c.LaunchFrom)
				}
				writes.refuseWhere(nil)
				h.advance(testProbe)
				h.wantStarts(h.token, 1)
				if got, row := lastLaunch(h, h.token); got != "started" || row != 7 {
					t.Fatalf("the launch after the refused takeover names (%q, %d), want the original (started, 7)", got, row)
				}
				return
			}
			h.wantStarts(h.token, 1)
			if got, row := lastLaunch(h, h.token); got != "asked" || row != 0 {
				t.Fatalf("the taken-over launch names (%q, %d), want (asked, 0)", got, row)
			}
		})
	}
}

// An operator's retry of a claim whose workflow start's launch the pacing parked over no process
// takes that launch over (runDroppedLaunchForRetry), and the launch it runs is then the person's:
// a move of the issue out of the workflow committed while the launch waited does not make the
// person's retry start nothing.
//
// The negative control is the taken-over launch keeping the workflow start's origin, under which
// the gate ends it for the issue that left the workflow.
func TestAnOperatorsRetryOfAParkedStartWhoseIssueLeftLaunchesIt(t *testing.T) {
	t.Parallel()
	holds := true
	h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	if err := second.StartedBy(h.ctx, StartRow{ID: 7}); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase, From: WorkflowLaunch(7)})
	h.wantStarts(secondToken, 0)
	h.store.setIssueStatus(second.Claim().Issue, "backlog")

	h.mustPostTo(second, RequestAskedRetry{Claim: secondToken, By: AskedByOperator})
	h.wantStarts(secondToken, 1)
}

func TestAskedRetryStillOwnsAPacedStartWhenALifecycleReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	holds := true
	h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	h.startedBy(second, 7)
	h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase, From: WorkflowLaunch(7)})
	h.wantStarts(secondToken, 0)
	if c := h.store.load(secondToken); c.State != StateLaunching || c.Generation != 0 {
		t.Fatalf("setup: want a parked launch before writeTry, got %s at generation %d", c.State, c.Generation)
	}
	h.store.setIssueStatus(second.Claim().Issue, "backlog")
	reads := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	second.deps.Store, second.deps.WakePace = reads, WakePace{}
	if err := h.postTo(second, RequestAskedRetry{Claim: secondToken, By: AskedByOperator}); err == nil {
		t.Fatal("the unanswered lifecycle read returned no error")
	}
	h.wantStarts(secondToken, 0)

	reads.failing = false
	h.clock.Advance(testProbe)
	h.settle(second)
	h.wantStarts(secondToken, 1)
	if got, row := lastLaunch(h, secondToken); got != "asked" || row != 0 {
		t.Fatalf("the rearmed launch names (%q, %d), want (asked, 0)", got, row)
	}
}

func TestReviewerWaitKeepsTheLaunchOwnerAfterARearmedWake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		takeover bool
		want     LaunchFrom
	}{
		{"operator takes over", true, LaunchFrom{Origin: "asked"}},
		{"control: workflow start keeps the wait", false, LaunchFrom{Origin: "started", StartRow: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// One turn per minute: the initial try uses the free turn, and the retry 30
			// seconds later can only park if its head read cannot answer.
			h := pacedHarness(t, 1)
			keep := h.clock.Now().Add(10 * time.Minute)
			h.deps.FirstMessageKeepEnds = func(_ context.Context, c Claim) (time.Time, error) {
				if c.Token == thirdToken && c.LastStartRow == 7 {
					return keep, nil
				}
				return time.Time{}, nil
			}
			headReads := 0
			head, headErr := "", errors.New("the review head read did not answer")
			h.deps.ReviewHead = func(context.Context, string, claim.Role, claim.Token) (string, error) {
				headReads++
				return head, headErr
			}
			c := wakeClaim(thirdToken, StateQueued)
			c.Role = claim.RoleReviewer
			reviewer := h.machineFor(c)
			h.specs.err = ErrNoReviewPullRequest
			h.startedBy(reviewer, 7)
			err := h.postTo(reviewer, RequestSpawn{Claim: c.Token, From: WorkflowLaunch(7)})
			if !errors.Is(err, ErrReviewPullRequestWaits) {
				t.Fatalf("the initial spec found no pull request and answered %v, want a wait for the first pull request", err)
			}
			h.wantStarts(c.Token, 0)
			delay := min(testProbe, reviewPullRequestRetry)
			h.clock.Advance(delay)
			h.settle(reviewer)
			if wake := reviewer.View().WakeWaiting; headReads != 1 || wake == nil || wake.Kind != WakeLaunch {
				t.Fatalf("the first retry should park after one failed head read, got %d reads and wake %+v", headReads, wake)
			}

			reads := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			reviewer.deps.Store = reads
			if tc.takeover {
				if err := h.postTo(reviewer, RequestAskedRetry{Claim: c.Token, By: AskedByOperator}); err == nil {
					t.Fatal("the takeover's lifecycle recheck answered nil while the store could not answer")
				}
			} else {
				h.advanceToTurn(reviewer)
			}
			if got := h.store.load(c.Token); headReads != 1 || got.LaunchFrom != tc.want || got.Generation != 1 {
				t.Fatalf("before the next head read: %d reads, generation %d, pair %+v; want 1 read, generation 1, pair %+v",
					headReads, got.Generation, got.LaunchFrom, tc.want)
			}

			reads.failing = false
			headErr = nil // No pull request yet, so its pre-wake check must rearm the wait.
			h.clock.Advance(delay)
			h.settle(reviewer)
			rearmed := h.store.load(c.Token)
			if headReads != 2 || rearmed.Generation != 1 || rearmed.Locator != nil {
				t.Fatalf("the no-pull-request look should rearm without a new try; got %d head reads, generation %d, locator %v",
					headReads, rearmed.Generation, rearmed.Locator)
			}
			if rearmed.LaunchFrom != tc.want {
				t.Errorf("the rearmed review wait stored pair %+v, want %+v", rearmed.LaunchFrom, tc.want)
			}
			h.wantStarts(c.Token, 0)

			head = "01234567890abcdef01234567890abcdef0123456"
			h.specs.err = nil
			h.specs.setReviewHead(head)
			reviewer.deps.WakePace = WakePace{}
			h.clock.Advance(delay)
			h.settle(reviewer)
			h.wantStarts(c.Token, 1)
			finished := h.store.load(c.Token)
			facts, read := h.store.lastTry(c.Token)
			if !read || facts.Generation != finished.Generation || facts.LaunchFrom != tc.want {
				t.Errorf("the late gate saw read=%t, generation %d, pair %+v; want generation %d and pair %+v",
					read, facts.Generation, facts.LaunchFrom, finished.Generation, tc.want)
			}
			if finished.Locator == nil || finished.LaunchFrom != (LaunchFrom{}) {
				t.Fatalf("the finished launch must record its process and clear the pair, got locator %v and pair %+v",
					finished.Locator, finished.LaunchFrom)
			}
		})
	}
}

// A Claude Code start the launch gate refuses forgets nothing: a claim whose recorded session ran
// another role profile than this launch is to forget that session and start fresh
// (SessionLossProfileChanged), and the forget is written only once the gate admits the try. Here
// an operator's stop ended the start row the spawn serves, so the gate refuses the try, and the
// claim still records its session for the next launch to resume.
//
// The negative control is the gate read after the forget is written, under which the refused try
// leaves the claim with its session forgotten.
func TestAFencedClaudeStartOnAnotherProfileForgetsNothing(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, runtime.BackendClaude, "legacy")
	r.reach(StateReady)
	recorded := r.claim().Session
	if err := r.m.StartedBy(r.ctx, StartRow{ID: 7}); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	r.must(RequestStop{Claim: r.token, By: AskedByOperator, Asked: true})
	r.profiles.set("rebuilt")

	_ = r.handle(RequestSpawn{Claim: r.token, Start: startOfPhase, From: WorkflowLaunch(7)})
	r.wantStarts(r.token, 1)
	if stored := r.store.load(r.token); recorded == "" || stored.Session != recorded || stored.State != StateQueued {
		t.Fatalf("after the refused start the store holds %s with session %q, want it queued still recording %q", stored.State, stored.Session, recorded)
	}
	r.wantNothingLost()
}

func lastLaunch(h *harness, token claim.Token) (string, int64) {
	var origin string
	row := int64(-1)
	for _, r := range h.records.of("supervise: launched") {
		if c, ok := r.attr("claim"); ok && c.String() == string(token) {
			if o, ok := r.attr("origin"); ok {
				origin = o.String()
			}
			row = -1
			if n, ok := r.attr("startRow"); ok {
				row = n.Int64()
			}
		}
	}
	return origin, row
}

type pairAtLifecycleCheck struct {
	*memStore
	read bool
	pair LaunchFrom
}

func (s *pairAtLifecycleCheck) CheckLaunch(ctx context.Context, c Claim) error {
	s.read, s.pair = true, s.load(c.Token).LaunchFrom
	return s.memStore.CheckLaunch(ctx, c)
}

// Each case runs a launch raiser and checks the origin and row recorded by its latest start.
func TestEveryLaunchSetterNamesItsOrigin(t *testing.T) {
	t.Parallel()
	queued := func(t *testing.T, c Claim) *harness {
		holds := true
		h, _ := refusingHarness(t, c, func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
		return h
	}
	unfinished := func(from LaunchFrom) Claim {
		c := queuedClaim()
		c.State, c.Generation, c.LastStartRow = StateLaunching, 1, 19
		c.LaunchFrom = from
		return c
	}
	bootBeforeFirstTry := func(t *testing.T, before *harness, token claim.Token) (*harness, claim.Token) {
		t.Helper()
		before.wantStarts(token, 0)
		c := before.store.load(token)
		if c.State != StateLaunching || c.Generation != 0 || c.Locator != nil ||
			c.LaunchFrom != (LaunchFrom{Origin: "started", StartRow: 7}) {
			t.Fatalf("before the first try the store holds %s at generation %d with locator %v and pair %+v; want launching at 0 with (started, 7)",
				c.State, c.Generation, c.Locator, c.LaunchFrom)
		}
		h := queued(t, c)
		if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
			t.Fatalf("release = %t, %v; want released", released, err)
		}
		h.must(RequestSpawn{Claim: token, Unfinished: true})
		h.wantStarts(token, 1)
		return h, token
	}
	heldRetry := func(t *testing.T, request Event, want LaunchFrom) (*harness, claim.Token) {
		t.Helper()
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		holds := true
		stepStandsAnswering(&holds, nil)(&h.m.deps)
		h.startedBy(h.m, 7)
		h.must(RequestRetry{Claim: h.token, Start: startOfPhase, From: WorkflowLaunch(7)})
		wantWaitingOutTheHour(h, 0, epoch.Add(40*time.Minute))
		if got := h.store.load(h.token).LaunchFrom; got != (LaunchFrom{Origin: "started", StartRow: 7}) {
			t.Fatalf("the failed-launch hold stores %+v, want (started, 7)", got)
		}
		h.startedBy(h.m, 19)
		store := &pairAtLifecycleCheck{memStore: h.store}
		h.m.deps.Store = store
		h.must(request)
		if !store.read || store.pair != want {
			t.Fatalf("the first lifecycle check read %t with pair %+v, want the existing admission to have written %+v", store.read, store.pair, want)
		}
		h.wantStarts(h.token, 1)
		return h, h.token
	}
	failed := queuedClaim()
	failed.State = StateFailed
	for _, tc := range []struct {
		name  string
		raise func(t *testing.T) (*harness, claim.Token)
		want  string
		row   int64
	}{
		{"the operator's spawn", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, queuedClaim())
			h.must(RequestSpawn{Claim: testToken, From: AskedLaunch(), Exempt: true})
			return h, testToken
		}, "asked", 0},
		{"the controller keeper's spawn", func(t *testing.T) (*harness, claim.Token) {
			c := Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
			h := queued(t, c)
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			return h, h.token
		}, "automatic", 0},
		{"a workflow start's spawn", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, queuedClaim())
			if err := h.m.StartedBy(h.ctx, StartRow{ID: 7}); err != nil {
				t.Fatal(err)
			}
			h.must(RequestSpawn{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(7)})
			return h, testToken
		}, "started", 7},
		{"a workflow start's retry", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, failed)
			if err := h.m.StartedBy(h.ctx, StartRow{ID: 7}); err != nil {
				t.Fatal(err)
			}
			h.must(RequestRetry{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(7)})
			return h, testToken
		}, "started", 7},
		{"an asked retry", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, failed)
			h.must(RequestAskedRetry{Claim: testToken, By: AskedByOperator})
			return h, testToken
		}, "asked", 0},
		{"a fresh session", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, queuedClaim())
			h.must(RequestFreshSession{Claim: testToken, By: AskedByOperator})
			return h, testToken
		}, "asked", 0},
		{"the boot's relaunch of a workflow start's launch", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, unfinished(LaunchFrom{Origin: "started", StartRow: 7}))
			if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
				t.Fatalf("release = %t, %v", released, err)
			}
			h.must(RequestSpawn{Claim: testToken, Unfinished: true})
			return h, testToken
		}, "started", 7},
		{"the boot's relaunch of a launch no workflow start raised", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, unfinished(LaunchFrom{Origin: "automatic"}))
			if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
				t.Fatalf("release = %t, %v", released, err)
			}
			h.must(RequestSpawn{Claim: testToken, Unfinished: true})
			return h, testToken
		}, "automatic", 0},
		{"a death's relaunch", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, queuedClaim())
			h.reach(StateReady)
			h.dies()
			h.relaunched()
			return h, testToken
		}, "automatic", 0},
		{"relaunch of an earlier release's process whose registration was refused", func(t *testing.T) (*harness, claim.Token) {
			r := newByIDRig(t, byIDClaim(StateLaunching, 3), nil)
			r.connect()
			if err := r.registerAs(otherSession, otherSessionFile, r.olderContract()); !errors.Is(err, claim.SameAgentRefusal) {
				t.Fatalf("registering another session returned %v, want the same-agent refusal", err)
			}
			r.observe(runtime.Gone)
			r.wantBudgets(Budgets{})
			r.wantStarts(r.token, 1)
			return r.harness, r.token
		}, "automatic", 0},
		{"relaunch after a registration deadline", func(t *testing.T) (*harness, claim.Token) {
			h := newHarness(t)
			h.reach(StateRegistered)
			h.advance(deadline)
			h.wantStarts(h.token, 2)
			return h, h.token
		}, "automatic", 0},
		{"the relaunch of a launch no process carries", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, unfinished(LaunchFrom{Origin: "automatic"}))
			h.m.RelaunchUnfinished()
			h.advance(testProbe)
			return h, testToken
		}, "automatic", 0},
		{"boot recovery of a launch parked in the pacing before its first try", func(t *testing.T) (*harness, claim.Token) {
			holds := true
			h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
			second := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			h.startedBy(second, 7)
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase, From: WorkflowLaunch(7)})
			return bootBeforeFirstTry(t, h, secondToken)
		}, "started", 7},
		{"boot recovery of a launch paused before its first try", func(t *testing.T) (*harness, claim.Token) {
			holds := true
			h, flag := pauseHarness(t, queuedClaim(), stepStandsAnswering(&holds, nil))
			flag.set(7)
			h.startedBy(h.m, 7)
			h.must(RequestSpawn{Claim: h.token, Start: startOfPhase, From: WorkflowLaunch(7)})
			return bootBeforeFirstTry(t, h, h.token)
		}, "started", 7},
		{"the paced launch an operator's retry takes over", func(t *testing.T) (*harness, claim.Token) {
			holds := true
			h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
			second := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			if err := second.StartedBy(h.ctx, StartRow{ID: 7}); err != nil {
				t.Fatal(err)
			}
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase, From: WorkflowLaunch(7)})
			h.mustPostTo(second, RequestAskedRetry{Claim: secondToken, By: AskedByOperator})
			return h, secondToken
		}, "asked", 0},
		{"the boot's relaunch of an asked launch", func(t *testing.T) (*harness, claim.Token) {
			c := unfinished(LaunchFrom{Origin: "asked"})
			c.Start, c.StoppedStartRow = startOfPhase, 19
			h := queued(t, c)
			h.store.setIssueStatus(c.Issue, "backlog")
			if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
				t.Fatalf("release = %t, %v; want released", released, err)
			}
			h.must(RequestSpawn{Claim: h.token, Unfinished: true})
			return h, h.token
		}, "asked", 0},
		{"the rebuild after a refused write", func(t *testing.T) (*harness, claim.Token) {
			h, store := refusingHarness(t, unfinished(LaunchFrom{Origin: "started", StartRow: 7}))
			store.refuseCalls("PutClaim")
			if err := h.m.StartedBy(h.ctx, StartRow{ID: 23}); writeFailureOf(err) != WriteRefused {
				t.Fatalf("recording row 23 answered %v; want a refused write and rebuild", err)
			}
			store.refuseWhere(nil)
			h.advance(testProbe)
			return h, h.token
		}, "started", 7},
		{"admission at the tree's reopened epoch", func(t *testing.T) (*harness, claim.Token) {
			// An asked launch owns no work, so its stale epoch is traded for the open run's task
			// (relaunchRefused); a workflow launch that owns its work is refused instead.
			c := unfinished(AskedLaunch())
			c.TreeEpoch = 1
			store := &epochStore{epoch: 2}
			h := lifecycleHarness(t, store, c)
			holds := true
			stepStandsAnswering(&holds, nil)(&h.m.deps)
			h.must(RequestDeliver{Claim: h.token, ID: "outbox:61", Row: 61, Task: "work of the reopened tree",
				Phase: startOfPhase.Phase, Generation: startOfPhase.Generation})
			h.m.RelaunchUnfinished()
			h.advance(testProbe)
			if got := h.claim().TreeEpoch; got != 2 {
				t.Fatalf("the attempt binds epoch %d, want the reopened epoch 2", got)
			}
			return h, h.token
		}, "automatic", 0},
		{"relaunch after an end outside the pod", func(t *testing.T) (*harness, claim.Token) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone,
				At: h.clock.Now(), EndReading: runtime.PodEndNotOurs}})
			h.wantStarts(h.token, 2)
			return h, h.token
		}, "automatic", 0},
		{"boot replay of an end outside the pod", func(t *testing.T) (*harness, claim.Token) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateReady)
			queueAhead(h, 1)
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone,
				At: h.clock.Now(), EndReading: runtime.PodEndNotOurs}})
			if c := h.store.load(h.token); !c.DeathCharged || !c.decidedFromOutside() {
				t.Fatal("setup: the boot needs a recorded end outside the pod")
			}
			restartBehindAWave(t, h)
			h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})
			h.advanceToTurn(h.m)
			h.wantStarts(h.token, 2)
			return h, h.token
		}, "automatic", 0},
		{"relaunch replacing a stale address", func(t *testing.T) (*harness, claim.Token) {
			h := newHarness(t)
			h.reach(StateWorking)
			h.observe(runtime.StaleAddress)
			h.wantStarts(h.token, 2)
			return h, h.token
		}, "automatic", 0},
		{"relaunch after prompt failures", func(t *testing.T) (*harness, claim.Token) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "the task"})
			for range testLimits().PromptFailures - 1 {
				h.advance(testRPC)
				h.observe(runtime.Alive)
			}
			h.advance(testRPC)
			h.wantStarts(h.token, 2)
			return h, h.token
		}, "automatic", 0},
		{"the reviewer assignment's rowless retry", func(t *testing.T) (*harness, claim.Token) {
			c := failed
			c.Token, c.Role = claim.Token("legion-LEGION-209-reviewer"), claim.RoleReviewer
			c.FailureCause = CauseAssignedHeadMoved
			h := queued(t, c)
			if _, err := h.m.PrepareAskedRetry(h.ctx, Asker(rootToken), false); err != nil {
				t.Fatalf("prepare the reviewer's retry: %v", err)
			}
			h.must(RequestRetry{Claim: h.token, From: AskedLaunch()})
			return h, h.token
		}, "asked", 0},
		{"the keeper's rowless retry of its controller", func(t *testing.T) (*harness, claim.Token) {
			c := Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateFailed}
			h := queued(t, c)
			h.must(RequestRetry{Claim: h.token, From: AutomaticLaunch()})
			return h, h.token
		}, "automatic", 0},
		{"the written try an operator's retry takes over", func(t *testing.T) (*harness, claim.Token) {
			h, flag, _ := writtenStart(t)
			flag.set(0)
			h.m.deps.WakePace = WakePace{}
			h.must(RequestAskedRetry{Claim: h.token, By: AskedByOperator})
			return h, h.token
		}, "asked", 0},
		{"asked retry takes over a launch held for failed launches", func(t *testing.T) (*harness, claim.Token) {
			return heldRetry(t, RequestAskedRetry{Claim: testToken, By: AskedByController}, LaunchFrom{Origin: "asked"})
		}, "asked", 0},
		{"workflow readmission takes over a launch held for failed launches", func(t *testing.T) (*harness, claim.Token) {
			return heldRetry(t, RequestRetry{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(19),
				Readmission: Readmission{Issue: "LEGION-209", Seq: 15}}, LaunchFrom{Origin: "started", StartRow: 19})
		}, "started", 19},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, token := tc.raise(t)
			stored := h.store.load(token)
			if stored.Locator == nil || stored.LaunchFrom != (LaunchFrom{}) || stored.OwedBootRelaunch() {
				t.Fatalf("the finished launch records locator %v, provenance %+v, boot relaunch owed %t",
					stored.Locator, stored.LaunchFrom, stored.OwedBootRelaunch())
			}
			got, read := h.store.lastTry(token)
			if !read || got.State != StateLaunching || got.Generation != stored.Generation ||
				string(got.LaunchFrom.Origin) != tc.want || got.LaunchFrom.StartRow != tc.row {
				t.Fatalf("the runtime's admission read %t in %s at generation %d with (%q, %d), want launching at generation %d with (%q, %d)",
					read, got.State, got.Generation, got.LaunchFrom.Origin, got.LaunchFrom.StartRow, stored.Generation, tc.want, tc.row)
			}
		})
	}
}

// A launch that names no origin is refused at the gate: it starts nothing, and the claim's
// session ends, queued (errLaunchOriginUnset).
func TestALaunchThatNamesNoOriginStartsNothing(t *testing.T) {
	t.Parallel()
	holds := true
	c := queuedClaim()
	c.State, c.Generation = StateLaunching, 1
	h, _ := refusingHarness(t, c, func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
	err := h.insideDecision(h.m, func() error { return h.m.launchTries(h.ctx, launchTry{}, nil) })
	h.wantStarts(testToken, 0)
	if !errors.Is(err, errLaunchOriginUnset) {
		t.Fatalf("the launch with no origin answered %v, want errLaunchOriginUnset", err)
	}
	if got := h.claim(); got.State != StateQueued || got.Locator != nil {
		t.Fatalf("after the launch with no origin the claim is %s with process %+v, want it queued with none", got.State, got.Locator)
	}
}
