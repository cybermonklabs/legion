package supervise

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

var startOfPhase = StartWork{Phase: phase.Testing, Generation: 1}

func stepStandsAnswering(holds *bool, asked *int) func(*Deps) {
	return func(d *Deps) {
		d.StepStands = func(context.Context, Claim, Delivery) (bool, error) {
			if asked != nil {
				*asked++
			}
			return *holds, nil
		}
	}
}

func (h *harness) wantNoTimerFaults() {
	h.t.Helper()
	if lines := append(h.logs.lines("supervise: timer"), h.logs.lines(errOutsideRow.Error())...); len(lines) != 0 {
		h.t.Fatalf("the machines logged %d timer faults, want none: %v", len(lines), lines)
	}
}

func TestASpawnOfWorkTheIssueLeftStartsNoProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		start  StartWork
		holds  bool
		starts bool
		asked  int
	}{
		{"a start of work the issue has left", startOfPhase, false, false, 1},
		{"the control: a start of work that holds", startOfPhase, true, true, 1},
		{"the control: a spawn that names no work", StartWork{}, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds, asked := tc.holds, 0
			h := newBareHarness(t)
			stepStandsAnswering(&holds, &asked)(&h.deps)
			if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())

			err := h.handle(RequestSpawn{Claim: testToken, Start: tc.start, From: WorkflowLaunch(1)})

			if asked != tc.asked {
				t.Fatalf("the spawn asked the judge %d times, want %d", asked, tc.asked)
			}
			if tc.starts {
				if err != nil {
					t.Fatalf("the spawn = %v, want it to start the process", err)
				}
				h.wantStarts(testToken, 1)
				h.wantState(StateLaunching)
				return
			}
			if !errors.Is(err, ErrStartLeft) {
				t.Fatalf("the spawn of work the issue left = %v, want ErrStartLeft", err)
			}
			h.wantStarts(testToken, 0)
			h.wantState(StateQueued)
		})
	}
}

func TestAStartOfAnEndedSessionForWorkTheIssueLeftResumesNoSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		holds bool
	}{
		{"a resume of work the issue has left", false},
		{"the control: a resume of work that holds", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := tc.holds
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			suspended := queuedClaim()
			suspended.State, suspended.Generation, suspended.Session, suspended.SessionFile = StateQueued, 1, session, sessionFile
			if _, err := h.store.PutClaim(h.ctx, suspended); err != nil {
				t.Fatal(err)
			}
			h.start(suspended)

			err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(1)})

			if tc.holds {
				if err != nil {
					t.Fatalf("the start = %v, want it to resume the session", err)
				}
				h.wantCalls("Resume", 1)
				return
			}
			got := h.claim()
			if !errors.Is(err, ErrStartLeft) || got.State != StateQueued || got.Session != session {
				t.Fatalf("the start of work the issue left = %v, the claim %s in session %q; want ErrStartLeft and the claim queued as it was",
					err, got.State, got.Session)
			}
			h.wantCalls("Resume", 0)
		})
	}
}

func TestARetryOfWorkTheIssueLeftLeavesTheFailedClaimAsItWas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		holds bool
	}{
		{"a retry of work the issue has left", false},
		{"the control: a retry of work that holds", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := tc.holds
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			failed := queuedClaim()
			failed.State, failed.Generation, failed.Session, failed.SessionFile = StateFailed, 1, session, sessionFile
			failed.Failure, failed.FailureCause = "launch failures ran out", CauseNeverRegistered
			if _, err := h.store.PutClaim(h.ctx, failed); err != nil {
				t.Fatal(err)
			}
			h.start(failed)

			err := h.handle(RequestRetry{Claim: testToken, FreshSession: true, Start: startOfPhase, From: WorkflowLaunch(1)})

			if tc.holds {
				if err != nil {
					t.Fatalf("the retry = %v, want it to relaunch the claim", err)
				}
				h.wantStarts(testToken, 1)
				return
			}
			got := h.claim()
			if !errors.Is(err, ErrStartLeft) || got.State != StateFailed || got.Session != session || got.Failure != failed.Failure {
				t.Fatalf("the retry of work the issue left = %v, the claim %s in session %q with failure %q; want ErrStartLeft and the failed claim as it was",
					err, got.State, got.Session, got.Failure)
			}
			h.wantStarts(testToken, 0)
		})
	}
}

func TestAParkedStartOfWorkTheIssueLeftStartsNoProcessAtItsTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		holds  bool
		starts bool
	}{
		{"the issue leaves the start's work during the wait", false, false},
		{"the control: the work still holds at the turn", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := true
			h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
			second := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase, From: WorkflowLaunch(1)})
			h.mustPostTo(second, RequestDeliver{Claim: secondToken, Task: "test the change", Phase: phase.Testing, Generation: 1})
			if state := h.claimOf(second).State; state != StateLaunching {
				t.Fatalf("the parked start's claim is %s, want %s", state, StateLaunching)
			}
			h.wantStarts(secondToken, 0)

			holds = tc.holds
			h.clock.Advance(wakeInterval + wakePart)
			h.settle(second)

			got := h.claimOf(second)
			if tc.starts {
				h.wantStarts(secondToken, 1)
				if got.State != StateLaunching {
					t.Fatalf("the parked start's claim is %s after its turn, want %s", got.State, StateLaunching)
				}
				return
			}
			h.wantStarts(secondToken, 0)
			if got.State != StateQueued || got.Pending != nil {
				t.Fatalf("the parked start's claim after its turn = %s holding %+v, want queued holding no task",
					got.State, got.Pending)
			}
			h.wantNoTimerFaults()
		})
	}
}

func TestAParkedStartDoesNotGoOnForAnotherTaskItsClaimHolds(t *testing.T) {
	t.Parallel()
	look := CheckLook{Look: 2, OpenedAt: epoch}
	lookTask := RequestDeliver{ID: "outbox:42", Row: 42, Task: "Production check of LEGION-209.", Generation: 1,
		CheckLook: look, LookID: "LOOKIDOFLOOKTWO"}
	newerPhase := RequestDeliver{ID: "outbox:41", Row: 41, Task: "implement what the tester returned", Phase: phase.Implementing, Generation: 1}
	const (
		kept    = "kept"
		retired = "retired"
	)
	for _, tc := range []struct {
		name string
		// newer is the task of other work the claim is given while its launch waits.
		newer RequestDeliver
		// newerHolds is what the phase judge answers of the newer task's work, and fenceHolds what
		// the fence of a task of no phase answers of it.
		newerHolds, fenceHolds bool
		// startHolds is whether the parked start's own work still holds at the turn.
		startHolds bool
		// pending is what becomes of the newer task on the suspended claim: kept, retired, or ""
		// where its own send's drop decides it.
		pending string
	}{
		{name: "the newer task's work still holds at the turn", newer: newerPhase, newerHolds: true, fenceHolds: true, pending: retired},
		{name: "an operator's own task, of no phase", newer: RequestDeliver{Task: "look at the flaky test first"}, pending: kept},
		{name: "a production check look's task whose look still holds", newer: lookTask, fenceHolds: true, pending: kept},
		{name: "the control: the issue has left the newer task's work too", newer: newerPhase, fenceHolds: true, pending: retired},
		{name: "the control: a production check look's task whose look ended", newer: lookTask, newerHolds: true},
		{name: "the control: a retro's wake whose tree takes it no more", newer: RequestDeliver{ID: RetroWakeTaskID("outbox:43"), Row: 43,
			Task: "A retro's finding wakes the tree's architect."}, newerHolds: true},
		{name: "the control: a retro after a close that is no longer open", newer: RequestDeliver{ID: "outbox:44", Row: 44,
			Task: "Continue Closed. Issue: LEGION-209. Phase: retro.", Generation: 1, RetroRun: 1}, newerHolds: true},
		{name: "the control: an older daemon's ask of an update round", newer: RequestDeliver{ID: updateTaskID("pod:r1"),
			Task: "Push your work: the pod is updated next."}, newerHolds: true, fenceHolds: true},
		{name: "the control: the daemon's own delivery of a relaunch's record that no longer tells", newer: RequestDeliver{ID: relaunchTaskID(),
			Task: "Your last process ended while it worked."}, newerHolds: true, fenceHolds: true},
		{name: "the control: the parked start's own work still holds at the turn", newer: newerPhase, newerHolds: true, fenceHolds: true, startHolds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broughtBackHolds := true
			var newerReads atomic.Int32
			h := pacedHarness(t, wakeRate, func(deps *Deps) {
				deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
					if d.Phase == phase.Testing {
						return broughtBackHolds, nil
					}
					newerReads.Add(1)
					return tc.newerHolds, nil
				}
				deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) { return tc.fenceHolds, nil }
				deps.RetroWakeHolds = func(context.Context, string) (bool, error) { return tc.fenceHolds, nil }
				deps.RetroAfterCloseHolds = func(context.Context, string, RetroRun) (bool, error) { return tc.fenceHolds, nil }
			})
			other := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.mustPostTo(other, RequestSpawn{Claim: secondToken, From: AutomaticLaunch()})
			h.must(RequestSpawn{Claim: h.token, From: WorkflowLaunch(1), Start: StartWork{Phase: phase.Testing, Generation: 1}})
			h.wantState(StateLaunching)
			h.wantStarts(h.token, 0)

			broughtBackHolds = tc.startHolds
			newer := tc.newer
			newer.Claim = h.token
			h.must(newer)
			if p := h.claim().Pending; p == nil || p.Task != newer.Task {
				t.Fatalf("the parked claim holds %+v, want the newer task %q pending", p, newer.Task)
			}
			newerReads.Store(0)

			h.advance(wakeInterval + wakePart)

			got := h.claim()
			if tc.startHolds {
				h.wantStarts(h.token, 1)
				if got.State != StateLaunching {
					t.Fatalf("the parked start's claim after its turn = %s, want launching", got.State)
				}
				return
			}
			h.wantStarts(h.token, 0)
			if got.State != StateQueued {
				t.Fatalf("the parked start's claim after its turn = %s, want queued with no process", got.State)
			}
			holds := got.Pending != nil && got.Pending.Task == newer.Task
			if (tc.pending == kept && !holds) || (tc.pending == retired && got.Pending != nil) {
				t.Fatalf("the suspended claim holds %+v, want the newer task %s", got.Pending, tc.pending)
			}
			if n := newerReads.Load(); n != 0 {
				t.Fatalf("the turn read the newer task's work %d times, want none: the launch is judged at its own start's work alone", n)
			}
		})
	}
}

func TestAnOperatorsRetryOfAParkedStartOfWorkTheIssueLeftRunsItsLaunch(t *testing.T) {
	t.Parallel()
	holds := true
	h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase, From: WorkflowLaunch(1)})
	if held := second.View().WakeWaiting; held == nil {
		t.Fatal("the second claim's launch is not waiting its turn")
	}
	h.wantStarts(secondToken, 0)

	holds = false
	err := h.postTo(second, RequestAskedRetry{Claim: secondToken, By: AskedByOperator})

	got := h.claimOf(second)
	if err != nil || h.starts(secondToken) != 1 || got.State != StateLaunching {
		t.Fatalf("the operator's retry = %v; the runtime started %d processes and the claim is %s; want no error, one process and the claim launching",
			err, h.starts(secondToken), got.State)
	}
}

func TestAFailedReadOfAParkedStartsWorkIsLoggedAsThatRead(t *testing.T) {
	t.Parallel()
	failing := false
	h := pacedHarness(t, wakeRate, func(d *Deps) {
		d.StepStands = func(context.Context, Claim, Delivery) (bool, error) {
			if failing {
				return false, errors.New("read LEGION-209: connection refused")
			}
			return true, nil
		}
	})
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase, From: WorkflowLaunch(1)})
	h.wantStarts(secondToken, 0)

	failing = true
	h.clock.Advance(wakeInterval + wakePart)
	h.settle(second)

	h.wantStarts(secondToken, 0)
	read := h.logs.lines("the read of the phase of the start this launch waited for failed", "phase=testing", "generation=1")
	lifecycle := h.logs.lines("the lifecycle check of the retired process's relaunch failed")
	if len(read) != 1 || len(lifecycle) != 0 {
		t.Fatalf("the failed read at the turn logged %d phase-read lines and %d lifecycle lines, want one and none: %v %v",
			len(read), len(lifecycle), read, lifecycle)
	}
}

func TestAStartParkedAtThePodsGateIsJudgedAgainAtItsGrant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		holds bool
	}{
		{"the issue leaves the start's work before the grant", false},
		{"the control: the work still holds at the grant", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := true
			h := podHarness(t, "")
			stepStandsAnswering(&holds, nil)(&h.deps)
			first, second := h.endedPodRole(claim.RoleArchitect), h.endedPodRole(claim.RoleImplementer)
			third := h.endedPodRole(claim.RoleTester)
			h.mustPostTo(first.m, RequestSpawn{Claim: first.token, From: AskedLaunch(), Exempt: true})
			h.wantStarts(first.token, 1)
			h.parks(second, RequestSpawn{Claim: second.token, Start: startOfPhase, From: WorkflowLaunch(1)}, 0)
			h.parks(third, RequestSpawn{Claim: third.token, From: AskedLaunch(), Exempt: true}, 0)

			holds = tc.holds
			h.loadEnds(first)

			if tc.holds {
				h.wantGrantedStart(second, 1)
				h.wantStarts(third.token, 0)
				h.wantNoTimerFaults()
				return
			}
			h.wantGrantedStart(third, 1)
			h.settle(second.m)
			h.wantStarts(second.token, 0)
			if got := h.claimOf(second.m); got.State != StateQueued || got.Locator != nil {
				t.Fatalf("the parked start's claim after the grant = %s recording %+v, want queued with no process",
					got.State, got.Locator)
			}
			h.postsReturned()
			h.wantNoTimerFaults()
		})
	}
}

func TestAStartRetriedAfterTheSessionStoreFailedJudgesItsWorkAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		holds   bool
		resumes int
	}{
		{"the issue leaves the start's work before the retry", false, 1},
		{"the control: the work still holds at the retry", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := true
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			suspended := queuedClaim()
			suspended.State, suspended.Generation, suspended.Session, suspended.SessionFile = StateQueued, 1, session, sessionFile
			if _, err := h.store.PutClaim(h.ctx, suspended); err != nil {
				t.Fatal(err)
			}
			h.start(suspended)
			storeDown := fmt.Errorf("resume %s: %w: dial tcp: connection refused", testToken, runtime.ErrSessionStore)
			h.rt.OnResume = func(context.Context) error { return storeDown }

			if err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(1)}); !errors.Is(err, runtime.ErrSessionStore) {
				t.Fatalf("the start's resume answered %v, want the store's refusal", err)
			}
			h.wantState(StateLaunching)
			h.rt.OnResume = nil
			holds = tc.holds
			h.advance(sessionStoreRetry)

			h.wantCalls("Resume", tc.resumes)
			if got := h.claim(); !tc.holds && (got.State != StateQueued) {
				t.Fatalf("the retried start's claim = %s, want queued", got.State)
			}
		})
	}
}

func TestAStartsNextTryAfterAFailedTryJudgesItsWorkAgain(t *testing.T) {
	t.Parallel()
	for _, request := range []struct {
		name  string
		claim func() Claim
		ev    Event
	}{
		{"a spawn", queuedClaim, RequestSpawn{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(1)}},
		{"a spawn of an ended session", func() Claim {
			c := queuedClaim()
			c.State, c.Generation, c.Session, c.SessionFile = StateQueued, 1, session, sessionFile
			return c
		}, RequestSpawn{Claim: testToken, Start: startOfPhase, From: WorkflowLaunch(1)}},
		{"a retry", func() Claim {
			c := queuedClaim()
			c.State, c.Generation, c.Session, c.SessionFile = StateFailed, 1, session, sessionFile
			c.Failure, c.FailureCause = "launch failures ran out", CauseNeverRegistered
			return c
		}, RequestRetry{Claim: testToken, FreshSession: true, Start: startOfPhase, From: WorkflowLaunch(1)}},
	} {
		for _, tc := range []struct {
			name     string
			holds    bool
			launches int
		}{
			{"the issue leaves the start's work during the failed try", false, 1},
			{"the control: the work still holds at the next try", true, 2},
		} {
			t.Run(request.name+": "+tc.name, func(t *testing.T) {
				holds := true
				h := newBareHarness(t)
				stepStandsAnswering(&holds, nil)(&h.deps)
				if _, err := h.store.PutClaim(h.ctx, request.claim()); err != nil {
					t.Fatal(err)
				}
				h.start(request.claim())
				tries := 0
				try := func(context.Context) error {
					tries++
					if tries > 1 {
						return nil
					}
					holds = tc.holds
					return errors.New("the pod did not come up")
				}
				h.rt.OnSpawn, h.rt.OnResume = try, try

				err := h.handle(request.ev)

				h.wantStarts(testToken, tc.launches)
				got := h.claim()
				if tc.holds {
					if err != nil || got.State != StateLaunching || got.Locator == nil {
						t.Fatalf("%s = %v and the claim is %s with process %+v, want no error and the process its second try started", request.name, err, got.State, got.Locator)
					}
					return
				}
				if !errors.Is(err, ErrStartLeft) || errors.Is(err, errOutsideRow) || got.State != StateQueued {
					t.Fatalf("%s = %v and the claim is %s, want ErrStartLeft with no row's error and the claim queued", request.name, err, got.State)
				}
			})
		}
	}
}

func TestARebuiltParkedStartOfWorkTheIssueLeftStartsNoProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		holds  bool
		starts int
	}{
		{"the issue leaves the start's work before the relaunch", false, 0},
		{"the control: the work still holds at the relaunch", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := true
			h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
				h.pace = pacedDeps(wakeRate)
				h.pace(&h.deps)
				stepStandsAnswering(&holds, nil)(&h.deps)
			})
			other := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.mustPostTo(other, RequestSpawn{Claim: secondToken, From: AutomaticLaunch()})
			h.must(RequestSpawn{Claim: h.token, Start: startOfPhase, From: WorkflowLaunch(1)})
			h.wantState(StateLaunching)
			h.wantStarts(h.token, 0)
			if stored := h.store.load(h.token); stored.State != StateLaunching || stored.Start != startOfPhase {
				t.Fatalf("the parked launch's row is %s with start %+v, want launching with %+v", stored.State, stored.Start, startOfPhase)
			}

			refused := false
			s.refuseWhere(func(method string, c Claim) bool {
				if refused || c.Token != h.token {
					return false
				}
				refused = true
				return true
			})
			if err := h.handle(RequestDeliver{Claim: h.token, Task: "look at the flaky test first"}); !errors.Is(err, s.err) {
				t.Fatalf("the delivery whose write the store refuses answered %v, want the store's refusal", err)
			}

			holds = tc.holds
			h.advance(testProbe)
			h.advance(2 * wakeInterval)

			if n := h.starts(h.token); n != tc.starts {
				t.Fatalf("after the rebuild's relaunch %d processes started, want %d", n, tc.starts)
			}
			if got := h.claim(); !tc.holds && (got.State != StateQueued) {
				t.Fatalf("after the rebuild's relaunch the claim is %s, want queued", got.State)
			}
			h.wantNoTimerFaults()
		})
	}
}

type joinOf []error

func (j joinOf) Error() string   { return fmt.Sprintf("%d errors", len(j)) }
func (j joinOf) Unwrap() []error { return j }

func TestStartLeftAloneReadsAnAnswerOfTheStartLeftAndNothingMore(t *testing.T) {
	t.Parallel()
	left := fmt.Errorf("start of %s for phase testing of run 1: %w", testToken, ErrStartLeft)
	outside := fmt.Errorf("supervise: row %q moved %s from %s to %s, %w", "launch", testToken, StateQueued, StateIdle, errOutsideRow)
	written := errors.New("put claim: the store did not answer")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"ErrStartLeft itself", ErrStartLeft, true},
		{"ErrStartLeft wrapped", left, true},
		{"a join of two ErrStartLeft", errors.Join(left, ErrStartLeft), true},
		{"a join of ErrStartLeft with a row's outside error", errors.Join(left, outside), false},
		{"a join of ErrStartLeft with a failed write", errors.Join(left, written), false},
		{"nil", nil, false},
		{"an empty join", joinOf{}, false},
	} {
		if got := StartLeftAlone(tc.err); got != tc.want {
			t.Errorf("StartLeftAlone of %s (%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestABootRelaunchWhoseReadFailedIsTriedAgainAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		task    *Delivery
		failing phase.Phase
		// left is whether the start's work has left: the launch then ends at once, and the task the
		// claim holds, whose read fails, is never read.
		left bool
	}{
		{"the read of the start's work fails once", nil, phase.Testing, false},
		{"the start's work left beside a held task whose read would fail", &Delivery{ID: "outbox:41", Task: "implement what the tester returned",
			Phase: phase.Implementing, Generation: 1, QueuedAt: epoch}, phase.Implementing, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readFails, heldReads := true, 0
			h := newBareHarness(t)
			h.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				if tc.left && d.Phase == tc.failing {
					heldReads++
				}
				switch {
				case readFails && d.Phase == tc.failing:
					return false, errors.New("read LEGION-209: connection refused")
				case d.Phase == startOfPhase.Phase:
					return !tc.left, nil
				}
				return true, nil
			}
			released := queuedClaim()
			released.State, released.Generation, released.Start, released.Pending = StateLaunching, 1, startOfPhase, tc.task
			released.LaunchFrom = WorkflowLaunch(7)
			if _, err := h.store.PutClaim(h.ctx, released); err != nil {
				t.Fatal(err)
			}
			if tc.task != nil {
				if err := h.store.PutDelivery(h.ctx, testToken, *tc.task); err != nil {
					t.Fatal(err)
				}
			}
			h.start(released)
			if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !ok {
				t.Fatalf("the boot's release of the uncertain launch = %t, %v; want it released", ok, err)
			}

			err := h.handle(RequestSpawn{Claim: testToken, Unfinished: true})

			if tc.left {
				if got := h.claim(); !errors.Is(err, ErrStartLeft) || got.State != StateQueued || got.Locator != nil || heldReads != 0 {
					t.Fatalf("the boot's relaunch of a start whose work left = %v, the claim %s with process %+v after %d reads of the held task; want the start left, the claim queued with no process, and the held task never read",
						err, got.State, got.Locator, heldReads)
				}
				h.wantStarts(testToken, 0)
				readFails = false
				h.advance(testProbe)
				h.wantStarts(testToken, 0)
				return
			}
			if got := h.claim(); err == nil || got.State != StateLaunching || got.Locator != nil {
				t.Fatalf("the boot's relaunch whose read failed = %v, the claim %s with process %+v; want the read's failure and the claim launching with no process",
					err, got.State, got.Locator)
			}
			h.wantStarts(testToken, 0)
			readFails = false
			h.advance(testProbe)
			h.wantStarts(testToken, 1)
		})
	}
}

func TestNormalizeClaimClearsTheStartOfAClaimThatRecordsItsProcess(t *testing.T) {
	t.Parallel()
	process := &runtime.Locator{Runtime: "fake", Claim: testToken, Incarnation: "inc-1"}
	for _, tc := range []struct {
		name    string
		locator *runtime.Locator
		state   ClaimState
		want    StartWork
		changed bool
	}{
		{"a claim working over its process", process, StateWorking, StartWork{}, true},
		{"a claim launching over its process", process, StateLaunching, StartWork{}, true},
		{"a claim launching with no process", nil, StateLaunching, startOfPhase, false},
		{"a launch the boot released", nil, StateQueued, startOfPhase, false},
	} {
		c := queuedClaim()
		c.State, c.Generation, c.Locator, c.Start = tc.state, 1, tc.locator, startOfPhase
		if _, changed := NormalizeClaim(&c); c.Start != tc.want || changed != tc.changed {
			t.Errorf("NormalizeClaim of %s left the start %+v and reported a change %v, want %+v and %v", tc.name, c.Start, changed, tc.want, tc.changed)
		}
	}
}

func TestKeptStartRetainsItsOriginalObligation(t *testing.T) {
	want := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/2/tester/4", Episode: 17}
	start := StartWork{Agent: "worker", Obligation: want}
	got := start.kept()
	if got.Agent != "" || got.Obligation != want {
		t.Fatalf("kept start = %+v, want no admission agent and original obligation %+v", got, want)
	}
}

func TestABootRelaunchThatFailsRecordsItsOriginalObligation(t *testing.T) {
	identity := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/2/tester/4", Episode: 17}
	for _, tc := range []struct {
		name     string
		identity StartObligation
		want     bool
	}{
		{"a parked start with its obligation", identity, true},
		{"a parked start with no obligation", StartObligation{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
			var got StartObligation
			var launch uint64
			calls := 0
			h.deps.RecordStartFailure = func(_ context.Context, _ claim.Token, o StartObligation, g uint64, _ string) (bool, error) {
				calls++
				got, launch = o, g
				return true, nil
			}
			released := queuedClaim()
			released.Generation, released.Start = 1, startOfPhase
			released.Start.Obligation = tc.identity
			released.RelaunchOwedAt, released.LaunchFrom = epoch, AutomaticLaunch()
			if _, err := h.store.PutClaim(h.ctx, released); err != nil {
				t.Fatal(err)
			}
			h.start(released)
			h.restart()
			h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})

			_ = h.handle(RequestSpawn{Claim: testToken, Unfinished: true})

			if !tc.want {
				if calls != 0 {
					t.Fatalf("recorded %d failures for a start with no obligation, want none", calls)
				}
				return
			}
			if calls != 1 || got != tc.identity || launch != 2 || h.claim().Generation != 3 {
				t.Fatalf("recorded %d failures for %+v at launch %d (claim now at %d), want one for the original obligation %+v at the failed launch 2",
					calls, got, launch, h.claim().Generation, tc.identity)
			}
		})
	}
}
