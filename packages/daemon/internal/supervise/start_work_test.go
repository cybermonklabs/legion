package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// startOfPhase is the work of a workflow start of testing on run 1, which the outbox's start row
// names and its request carries (StartWork).
var startOfPhase = StartWork{Phase: phase.Testing, Generation: 1}

// stepStandsAnswering sets a machine's StepStands to answer *holds for every delivery, and counts
// its calls in *asked where the test gives a counter to read.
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

// wantNoTimerFaults fails t where a timer's decision of the claims' machines logged a fault
// (`supervise: timer`, fire), or answered that a decision moved a claim outside its row's end
// states (errOutsideRow), which a timer's answer of a start left logs whole at Debug (fire).
func (h *harness) wantNoTimerFaults() {
	h.t.Helper()
	if lines := append(h.logs.lines("supervise: timer"), h.logs.lines(errOutsideRow.Error())...); len(lines) != 0 {
		h.t.Fatalf("the machines logged %d timer faults, want none: %v", len(lines), lines)
	}
}

// A workflow start brings its claim back for the work its row was queued for (StartWork), and the
// machine judges that work again under its own lock before it starts a process, asking the judge
// once: a spawn of work the issue has left starts nothing, answers ErrStartLeft and leaves the
// claim queued, as it was. The controls: the same spawn while the work holds starts the process,
// and a spawn that names no work — the operator's — is judged by nothing and asks the judge
// nothing.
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
			if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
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

// A workflow start of a claim whose session was ended is judged before anything of the claim
// changes, as its spawn of a fresh claim is: a start of work the issue has left answers
// ErrStartLeft, resumes no session and leaves the claim queued with the session it kept
// (startLeft). The control is the same start while its work holds, which resumes that session.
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
			if err := h.store.PutClaim(h.ctx, suspended); err != nil {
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

// A workflow retry of work the issue has left is judged before anything of the claim changes: the
// failed claim keeps its state, its session and the record of its failure, and no process starts.
// The control is the same retry while its work holds, which relaunches the claim, in the new
// session its FreshSession asks for.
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
			if err := h.store.PutClaim(h.ctx, failed); err != nil {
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

// A start's launch the wake pacing parks waits its turn written launching with no process, and the
// issue can leave the start's work during the wait. The turn judges the work again: a launch whose
// work the issue left, over a claim whose task is of that same work, starts no process and
// suspends the claim for the daemon, its task retired with the suspension, so the start of the
// role's next work resumes it by rule. The control is the same parked start whose work still holds
// at the turn, which launches.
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

// A workflow start's launch that the wake pacing parks is judged at its turn at its own start's
// work alone (startLeftWhileParked), as the launch gate judges it at its try (admitTry). While it
// waits a task of other work can reach the claim: a tester's return to implementing, whose task the
// outbox delivers to the claim it finds launching (deliverLater), a production check look's task,
// an operator's own task, which names no phase, and the rest of the tasks a send can drop. By the
// turn the issue has left the start's work, so the launch starts no process and the claim is
// suspended for the daemon, whatever task it holds and whether that task's send would deliver it:
// the held task's own work is not read at the turn. A task of a phase is retired with the
// suspension (settle), and an operator's own task and a look's whose look holds wait on the
// suspended claim for their own send; any other task of no phase is left to its own send's drop.
// The newer start's own row brings the claim back under its own work (internal/daemon's
// TestOutboxKeepsTheCurrentTasksStartBehindAParkedLaunchOfAnEndedTask). The control is the same
// park whose own start's work still holds at the turn, which launches.
//
// The negative control is the held task read again at the turn (startLeftWhileParked going on
// where pendingWorkHolds answers true): the first three cases then start a process in this
// harness, whose store answers every launch's own run standing (TryFactsOf), and the newer phase
// task's work is read at the turn.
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
				deps.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) { return tc.fenceHolds, nil }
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

// An operator's retry of a claim whose start's launch the wake pacing parked runs that launch now
// (runDroppedLaunchForRetry), and an operator's request is judged by nothing: the claim's process
// starts although the issue left the work of the start the launch was raised for. The retry is
// answered with no error, and the claim is launching, not suspended.
//
// The negative control is the start's work left on the claim for that launch (the operator's
// retry no longer clearing Claim.Start): its turn then judges the work, and suspends the claim with
// no process started.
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

// A start's launch parked by the wake pacing whose judge cannot read the issue's record at its
// turn starts no process and is tried again at the probe interval, and the line it writes is the
// phase read's, naming the start's phase and run, not a lifecycle check's: an operator who reads it
// looks at the record the judge reads, not at the tree's lifecycle.
//
// The negative control is the read's failure handed to relaunchRefused, whose line says the
// lifecycle check of the relaunch failed.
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

// A start's launch can park at its issue pod's gate as well, behind another role's session load
// (askPod), written launching with no process, and the issue can leave the start's work before the
// gate grants the pod. The grant judges the work again, as the wake pacing's turn does
// (startLeftWhileParked): a launch whose work the issue left, over a claim that holds no task,
// starts no process, its claim is suspended for the daemon, and the pod goes to the next start
// that waits. The grant's row allows that end (onPodStartTimer's suspended), so the grant's
// decision answers the start left and nothing more, which its timer logs whole at Debug, with no
// row's error among it (wantNoTimerFaults), and logs nothing at Error. The control is the same
// parked start whose work still holds at the grant, which starts once while the next start waits.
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

// A start's launch the session store could not answer is tried again a minute later with the claim
// launching and no process (startWaitsForStore), and that retry judges the claim's start
// (Claim.Start) as a parked launch's turn does: a start whose work the issue left during the
// minute, over a claim that holds no task, starts no process and the claim is suspended for the
// daemon. The control is the same retry while the work holds, which resumes the session again.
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
			if err := h.store.PutClaim(h.ctx, suspended); err != nil {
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

// A workflow start's launch whose first try fails is tried again after the backoff its charge asks
// (launchTries, backOff), and a try under a Sandbox can take minutes, so the next try judges the
// start's work again: where the issue left it during the failed try, the claim is left queued with
// no second try made (startLeft), and the request answers ErrStartLeft with no row's error beside
// it, so the start's runner finishes its row without delivering its task. It holds for the three
// requests of a workflow start alike: a spawn of a queued claim, a spawn of a claim whose session
// was ended, which resumes it, and a retry of a failed claim, whose row allows that end too
// (onRetry's queued). The control is each request whose work still holds, which tries again and
// starts the process.
//
// The negative controls are the next try judged by nothing (the l.charged judge of launchTries
// deleted), which launches a second time, and the spawn's or the retry's row without queued among
// its ends, which joins the row's own error to the request's answer.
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
				if err := h.store.PutClaim(h.ctx, request.claim()); err != nil {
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

// A start's launch the wake pacing parked waits written launching with no process, the start's
// work written with it (Claim.Start), and a refused claim write of the claim then rebuilds its
// machine over the row it reads back (rebuild), which relaunches a launch the row names
// unfinished at the probe interval. That relaunch is a wait's end: it judges the start's work the
// row kept, so a start whose work the issue left meanwhile starts no process and the claim is
// suspended for the daemon. The control is the same rebuild while the work holds, which launches.
//
// The negative control is the rebuild forgetting the start's work its row kept (rebuild building
// over the row with Start cleared): the relaunch then launches.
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

// joinOf is an error that joins errs as errors.Join does, which also builds the empty join that
// errors.Join never returns.
type joinOf []error

func (j joinOf) Error() string   { return fmt.Sprintf("%d errors", len(j)) }
func (j joinOf) Unwrap() []error { return j }

// StartLeftAlone reads an answer as the start left and nothing more where it is ErrStartLeft,
// wrapped or not, or a join of nothing else, and as a fault where anything else is beside it: a
// row's error that a decision moved its claim outside its end states, or a write that failed
// beside the suspension. nil and a join of nothing are no start left.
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

// The boot launches again a launch the previous daemon left, which it released to queued, and
// judges its start where the restart's wait ends (startLeftWhileParked), and nothing else makes
// that relaunch again before the next restart. So a judge whose read of the start's work fails once
// leaves the launch to the machine: the relaunch's own decision is answered the read's failure,
// which the boot logs, the claim is written launching with no process, and the launch is tried
// again at the probe interval, which starts the process once the read answers that the start's
// work holds. A start whose work its issue has left is judged at that work alone, as the launch
// gate judges it (admitTry): the launch ends at once, the claim queued with no process and no retry,
// and the task of other work the claim holds is never read for it, so a read of that task that
// would fail decides nothing (TestAParkedStartDoesNotGoOnForAnotherTaskItsClaimHolds is the same
// rule at the wake pacing's turn).
//
// The negative controls are startReadFailed answering the read's error with no retryLaunchAtProbe,
// under which the claim of the first case stays queued with no process and nothing starts one; and
// the held task read again where the start's work left (startLeftWhileParked going on where
// pendingWorkHolds answers), under which the second case answers the task's read failure and waits
// launching.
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
			if err := h.store.PutClaim(h.ctx, released); err != nil {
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

// bootRelaunchRig is one row's boot relaunch of
// TestABootRelaunchTheStoreDidNotAnswerIsMadeAgainAtTheProbeInterval: the harness, its store's
// refusals, and how the row's read of the production check look answers: failing
// (lookReadFails), or with the look ended (lookEnded), each read counted (lookReads).
type bootRelaunchRig struct {
	h             *harness
	s             *refusingStore
	lookReadFails bool
	lookEnded     bool
	lookReads     atomic.Int32
}

// admissions is how many admissions of the claim the store was asked for.
func (r *bootRelaunchRig) admissions() int {
	return len(slices.DeleteFunc(r.s.since(0), func(call string) bool { return call != "AdmitClaim" }))
}

// spawnUnfinished is the boot's relaunch of the launch it released (internal/daemon's
// launchUnfinished).
var spawnUnfinished = RequestSpawn{Claim: testToken, Unfinished: true}

// The boot launches again a launch the previous daemon left, which it released to queued with the
// relaunch owed in its row (Claim.RelaunchOwedAt), and nothing else makes that relaunch before the
// next restart: the supervisor drops a failed decision's event, and the boot's start of the queued
// owners passes the claim over for the relaunch (BootRelaunchOwed). So where a store that did not
// answer leaves the relaunch unmade — a claim write the rule owes, or a read that failed — the
// machine makes it again at the probe interval, whichever step of the decision met the store: the
// admission, the take-back written before it, the lifecycle check after it, the read of the
// session a forget asks, the read of the production check look of the task the claim holds and
// the retirement of a task whose look ended (settle, before the row), and, for a relaunch that met
// the window after a refused claim write, which answers the window's wait (revive), the admission
// at the window's end and the lifecycle check after an admission that landed there, each made by
// the boot's own retry armed at the window's end (armBootRelaunch). Before its launch's first write
// the claim waits queued with the relaunch owed and its retry armed (TimerBootRelaunch), and each
// retry admits it again; past that write, launching with no process for the launch's own retry. A
// store that stays silent across probe intervals is asked again at each, and the process starts
// once, when the store answers. A claim write the store refused leaves the row as it was, owing the
// relaunch, so the rebuild over it arms the relaunch again (rebuild), and the process starts once
// the store takes the write. A relaunch an answer decides leaves the claim queued and is made by
// nothing here: the tree's refusal and a start whose work its issue left, which end the relaunch
// owed, and a decision the daemon's stop ended, whose claim the next boot takes up by its mark.
//
// The negative controls are the retry left unarmed where the decision ends (endBootRelaunch arming
// nothing), which fails every row the store did not answer; and endBootRelaunch arming the retry
// whatever the answer, which fails the tree's refusal and the start left.
func TestABootRelaunchTheStoreDidNotAnswerIsMadeAgainAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	unanswered := func(what string) error {
		return fmt.Errorf("%s claim %s: %w", what, testToken, context.DeadlineExceeded)
	}
	lookTask := &Delivery{ID: "outbox:51", Task: "look at the production check", CheckLook: CheckLook{Look: 1, OpenedAt: epoch},
		LookID: "look-1", QueuedAt: epoch}
	phaseTask := &Delivery{ID: "outbox:54", Task: "test the change", Phase: phase.Testing, Generation: 1, QueuedAt: epoch}
	lookReads := func(r *bootRelaunchRig) int { return int(r.lookReads.Load()) }
	for _, tc := range []struct {
		name      string
		task      *Delivery
		start     StartWork
		startLeft bool
		// edit changes the released claim before the machine is built over it.
		edit    func(c *Claim)
		retried bool
		// outage is how many probe intervals the store stays silent past the relaunch's own
		// decision, each asked again (attempts rises) with nothing launched.
		outage   int
		attempts func(r *bootRelaunchRig) int
		// relaunch makes the boot's relaunch over the row's fault, and every decision of it up to
		// the one that ends it, and answers what removes the fault (answer).
		relaunch func(t *testing.T, r *bootRelaunchRig) (answer func())
		// after checks what the row's recovery left beside its one launch.
		after func(t *testing.T, r *bootRelaunchRig)
	}{
		{name: "its admission is not answered", retried: true, relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
			r.h.store.fail("AdmitClaim", unanswered("admit"))
			if err := r.h.handle(spawnUnfinished); err == nil {
				t.Fatal("the relaunch whose admission the store did not answer answered nil, want the admission's failure")
			}
			return func() { r.h.store.fail("AdmitClaim", nil) }
		}},
		{name: "its admission is not answered through two probe intervals", retried: true, outage: 2,
			attempts: (*bootRelaunchRig).admissions, relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
				r.h.store.fail("AdmitClaim", unanswered("admit"))
				if err := r.h.handle(spawnUnfinished); err == nil {
					t.Fatal("the relaunch whose admission the store did not answer answered nil, want the admission's failure")
				}
				return func() { r.h.store.fail("AdmitClaim", nil) }
			}},
		{name: "the take-back written before its admission is not answered", task: phaseTask, retried: true,
			relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
				// The store's row holds the task confirmed, and memory took the confirmation back with
				// a write that failed, so the next claim write carries the task (carryTakeBack): the
				// state no machine built over a row reaches before its first decision.
				confirmed := *phaseTask
				confirmed.ConfirmedAt = epoch
				if err := r.h.store.PutDelivery(r.h.ctx, testToken, confirmed); err != nil {
					t.Fatal(err)
				}
				r.h.m.mu.Lock()
				r.h.m.carryPending = true
				r.h.m.mu.Unlock()
				r.h.store.fail("PutDelivery", unanswered("write the delivery of"))
				if err := r.h.handle(spawnUnfinished); err == nil {
					t.Fatal("the relaunch whose carried take-back the store did not answer answered nil, want the write's failure")
				}
				if n := r.admissions(); n != 0 {
					t.Fatalf("the relaunch asked %d admissions past the take-back the store did not answer, want none", n)
				}
				return func() { r.h.store.fail("PutDelivery", nil) }
			}, after: func(t *testing.T, r *bootRelaunchRig) {
				r.h.store.mu.Lock()
				kept, held := r.h.store.deliveries[testToken]
				r.h.store.mu.Unlock()
				if !held || kept.ID != phaseTask.ID || !kept.ConfirmedAt.IsZero() {
					t.Fatalf("the store holds the delivery %+v (held %t), want %s kept with its confirmation taken back", kept, held, phaseTask.ID)
				}
			}},
		{name: "its tree lifecycle check is not answered", retried: true, relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
			r.h.store.fail("CheckLaunch", unanswered("launch"))
			if err := r.h.handle(spawnUnfinished); err == nil {
				t.Fatal("the relaunch whose lifecycle check the store did not answer answered nil, want the check's failure")
			}
			return func() { r.h.store.fail("CheckLaunch", nil) }
		}},
		{name: "the read of the session its forget leaves is not answered", retried: true,
			start: StartWork{Phase: phase.Testing, Generation: 1, Agent: "tester-b"},
			edit: func(c *Claim) {
				c.Session, c.SessionFile, c.SessionAgent = session, sessionFile, "tester-a"
			},
			relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
				r.h.store.fail("HoldSessions", unanswered("hold the sessions of"))
				if err := r.h.handle(spawnUnfinished); err == nil {
					t.Fatal("the relaunch whose read of the session it leaves failed answered nil, want the read's failure")
				}
				return func() { r.h.store.fail("HoldSessions", nil) }
			}, after: func(t *testing.T, r *bootRelaunchRig) {
				if spawns, resumes := len(r.h.rt.CallsOf("Spawn")), len(r.h.rt.CallsOf("Resume")); spawns != 1 || resumes != 0 {
					t.Fatalf("the retry made %d spawns and %d resumes, want the step's agent spawned in a session of its own, not the other agent's session resumed",
						spawns, resumes)
				}
			}},
		{name: "the read of its task's production check look fails", task: lookTask, retried: true, relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
			if err := r.h.handle(spawnUnfinished); err == nil {
				t.Fatal("the relaunch whose read of the look failed answered nil, want the read's failure")
			}
			return func() { r.lookReadFails = false }
		}},
		{name: "the read of its task's production check look fails through two probe intervals", task: lookTask, retried: true,
			outage: 2, attempts: lookReads, relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
				if err := r.h.handle(spawnUnfinished); err == nil {
					t.Fatal("the relaunch whose read of the look failed answered nil, want the read's failure")
				}
				return func() { r.lookReadFails = false }
			}},
		{name: "the retirement of its task whose look ended is not answered", task: lookTask, retried: true,
			relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
				r.lookReadFails, r.lookEnded = false, true
				r.h.store.fail("RetireDelivery", unanswered("retire the delivery of"))
				if err := r.h.handle(spawnUnfinished); err == nil {
					t.Fatal("the relaunch whose retirement of the ended look's task the store did not answer answered nil, want the retirement's failure")
				}
				return func() { r.h.store.fail("RetireDelivery", nil) }
			}, after: func(t *testing.T, r *bootRelaunchRig) {
				r.h.store.mu.Lock()
				left, held := r.h.store.deliveries[testToken]
				r.h.store.mu.Unlock()
				if held {
					t.Fatalf("the store still holds the task %+v of the ended look, want it retired before the launch", left)
				}
			}},
		{name: "its admission at the end of the window after a refused claim write is not answered", retried: true,
			relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
				until := r.h.clock.Now().Add(testProbe)
				r.s.refuseCalls("PutClaim")
				if err := r.h.m.Retree(r.h.ctx, "LEGION-300"); !errors.Is(err, r.s.err) {
					t.Fatalf("the write that opens the window answered %v, want the store's refusal", err)
				}
				r.h.settle(r.h.m)
				r.s.refuseWhere(nil)
				if err := r.h.handle(spawnUnfinished); !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the relaunch inside the window answered %v, want the window's wait", err)
				}
				if got := r.h.claim(); !got.OwedBootRelaunch() || got.Locator != nil || !r.h.armed(TimerBootRelaunch) || r.h.starts(testToken) != 0 {
					t.Fatalf("the relaunch inside the window left the claim %s (relaunch owed %t, retry armed %t) with process %+v and %d starts; want it owed with its retry at the window's end",
						got.State, got.OwedBootRelaunch(), r.h.armed(TimerBootRelaunch), got.Locator, r.h.starts(testToken))
				}
				r.h.store.fail("AdmitClaim", unanswered("admit"))
				r.h.advance(until.Sub(r.h.clock.Now()))
				return func() { r.h.store.fail("AdmitClaim", nil) }
			}},
		{name: "its lifecycle check after the admission at the end of the window is not answered", retried: true,
			relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
				until := r.h.clock.Now().Add(testProbe)
				r.s.refuseCalls("PutClaim")
				if err := r.h.m.Retree(r.h.ctx, "LEGION-300"); !errors.Is(err, r.s.err) {
					t.Fatalf("the write that opens the window answered %v, want the store's refusal", err)
				}
				r.h.settle(r.h.m)
				r.s.refuseWhere(nil)
				if err := r.h.handle(spawnUnfinished); !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the relaunch inside the window answered %v, want the window's wait", err)
				}
				r.h.store.fail("CheckLaunch", unanswered("launch"))
				r.h.advance(until.Sub(r.h.clock.Now()))
				// The admission at the window's end landed and wrote the claim queued with the
				// relaunch owed; the check after it went unanswered, so the boot's retry is armed
				// again, over the row that still owes it.
				if stored := r.h.store.load(testToken); !stored.OwedBootRelaunch() || !r.h.armed(TimerBootRelaunch) {
					t.Fatalf("after the admission at the window's end the store holds %s (relaunch owed %t), retry armed %t; want it owed with its retry armed",
						stored.State, stored.OwedBootRelaunch(), r.h.armed(TimerBootRelaunch))
				}
				return func() { r.h.store.fail("CheckLaunch", nil) }
			}},
		{name: "the store refuses its admission", retried: true, relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
			r.s.refuseCalls("AdmitClaim")
			if err := r.h.handle(spawnUnfinished); !errors.Is(err, r.s.err) {
				t.Fatalf("the relaunch whose admission the store refused answered %v, want the refusal", err)
			}
			return func() { r.s.refuseWhere(nil) }
		}},
		{name: "the tree's lifecycle refuses its admission", relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
			r.h.store.fail("AdmitClaim", fmt.Errorf("admit claim %s: %w", testToken, treelifecycle.ErrLifecycleClosed))
			if err := r.h.handle(spawnUnfinished); !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
				t.Fatalf("the relaunch whose tree's lifecycle is closed answered %v, want the lifecycle's refusal", err)
			}
			return func() { r.h.store.fail("AdmitClaim", nil) }
		}},
		{name: "its start's work is left by its issue", start: startOfPhase, startLeft: true, relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
			if err := r.h.handle(spawnUnfinished); !StartLeftAlone(err) {
				t.Fatalf("the relaunch of a start whose work its issue left answered %v, want the start left", err)
			}
			return func() {}
		}},
		{name: "the daemon's stop ends its admission", relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
			r.h.store.fail("AdmitClaim", fmt.Errorf("admit claim %s: %w", testToken, context.Canceled))
			stopped, stop := context.WithCancel(r.h.ctx)
			stop()
			err := r.h.m.Handle(stopped, spawnUnfinished)
			r.h.settle(r.h.m)
			if err == nil {
				t.Fatal("the relaunch the daemon's stop ended answered nil, want the admission's failure")
			}
			return func() { r.h.store.fail("AdmitClaim", nil) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &bootRelaunchRig{lookReadFails: true}
			released := queuedClaim()
			released.State, released.Generation, released.Start, released.Pending = StateLaunching, 1, tc.start, tc.task
			released.LaunchFrom = AutomaticLaunch()
			if tc.edit != nil {
				tc.edit(&released)
			}
			r.h, r.s = refusingHarness(t, released, func(h *harness) {
				h.deps.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) {
					r.lookReads.Add(1)
					if r.lookReadFails {
						return false, errors.New("read the look of LEGION-209: connection refused")
					}
					return !r.lookEnded, nil
				}
				holds := !tc.startLeft
				stepStandsAnswering(&holds, nil)(&h.deps)
			})
			if tc.task != nil {
				if err := r.h.store.PutDelivery(r.h.ctx, testToken, *tc.task); err != nil {
					t.Fatal(err)
				}
			}
			if ok, err := r.h.m.ReleaseUnfinishedLaunch(r.h.ctx); err != nil || !ok {
				t.Fatalf("the boot's release of the uncertain launch = %t, %v; want it released", ok, err)
			}

			answer := tc.relaunch(t, r)

			// The relaunch waits for its retry as the boot's, queued with the relaunch owed and its
			// timer armed, or, past an admission that landed, as its launch's own, launching with no
			// process.
			waitsForRetry := func() bool {
				got := r.h.claim()
				return got.Locator == nil && ((got.OwedBootRelaunch() && r.h.armed(TimerBootRelaunch)) || got.State == StateLaunching)
			}
			got := r.h.claim()
			r.h.wantStarts(testToken, 0)
			if tc.retried && !waitsForRetry() {
				t.Fatalf("the relaunch the store did not answer left the claim %s (relaunch owed %t, retry armed %t) with process %+v; want it waiting for the retry",
					got.State, got.OwedBootRelaunch(), r.h.armed(TimerBootRelaunch), got.Locator)
			}
			if !tc.retried && (got.State != StateQueued || got.Locator != nil || r.h.armed(TimerBootRelaunch)) {
				t.Fatalf("the relaunch an answer decided left the claim %s with process %+v, retry armed %t; want it queued with no process and no retry",
					got.State, got.Locator, r.h.armed(TimerBootRelaunch))
			}
			for probe := 1; probe <= tc.outage; probe++ {
				before := tc.attempts(r)
				r.h.advance(testProbe)
				r.h.wantStarts(testToken, 0)
				if got := r.h.claim(); !waitsForRetry() {
					t.Fatalf("at probe interval %d of the outage the claim is %s with process %+v; want it waiting for the next retry",
						probe, got.State, got.Locator)
				}
				if now := tc.attempts(r); now <= before {
					t.Fatalf("at probe interval %d of the outage the store was asked %d times, as before it; want the relaunch tried again", probe, now)
				}
			}
			answer()
			r.h.advance(testProbe)
			want := 0
			if tc.retried {
				want = 1
			}
			r.h.wantStarts(testToken, want)
			if tc.after != nil {
				tc.after(t, r)
			}
		})
	}
}

// The boot's relaunch of a start whose work its issue left starts no process: the start left ends
// the claim's session (startLeft), and the settle after the row retires the task the end leaves.
// Where the store does not answer that retirement, the answer still holds the start left, which
// decides the relaunch: the end leaves no relaunch owed (letGo, endBootRelaunch), so no process
// starts for the work the issue left once the retirement lands. The control is the same relaunch
// whose retirement lands, which is retried by nothing either.
//
// The negative control is endBootRelaunch arming the relaunch's retry over a claim whose mark the
// end cleared: the relaunch is then retried at the probe interval, over a claim whose start the end
// cleared.
func TestABootRelaunchRefusedForItsWorkDoesNotRetryAFailedRetirement(t *testing.T) {
	t.Parallel()
	for _, retirementFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("retirement fails %t", retirementFails), func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
			released := queuedClaim()
			released.State, released.Generation, released.Start = StateLaunching, 1, startOfPhase
			released.LaunchFrom = WorkflowLaunch(7)
			released.Pending = &Delivery{ID: "outbox:52", Task: "the old phase's task", Phase: phase.Testing, Generation: 1, QueuedAt: epoch}
			if err := h.store.PutClaim(h.ctx, released); err != nil {
				t.Fatal(err)
			}
			if err := h.store.PutDelivery(h.ctx, testToken, *released.Pending); err != nil {
				t.Fatal(err)
			}
			h.start(released)
			if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !ok {
				t.Fatalf("release unfinished launch = %t, %v", ok, err)
			}
			if retirementFails {
				h.store.fail("RetireDelivery", context.DeadlineExceeded)
			}
			if err := h.handle(spawnUnfinished); !errors.Is(err, ErrStartLeft) {
				t.Fatalf("relaunch = %v, want the start whose work was left", err)
			}
			if h.m.BootRelaunchOwed() {
				t.Error("the refused relaunch is still owed after its task's retirement failed")
			}
			h.store.fail("RetireDelivery", nil)
			h.advance(testProbe)
			h.wantState(StateQueued)
			h.wantStarts(testToken, 0)
		})
	}
}

// The boot's relaunch that a refusal decides — the tree's lifecycle closed, or a session the claim
// records and another claim holds (resumeRefusal) — leaves the claim queued, and the settle after
// the row reads the production check look of the task the claim holds again. Where that read
// fails, the answer still holds the refusal, which decides the relaunch: the relaunch is owed no
// more (endBootRelaunch).
//
// The negative control is endBootRelaunch arming the relaunch's retry whatever the answer: the
// relaunch is then retried at the probe interval.
func TestABootRelaunchRefusalIsNotRetriedWhenItsFinalLookReadFails(t *testing.T) {
	t.Parallel()
	for _, refusal := range []string{"tree lifecycle", "session hold"} {
		t.Run(refusal, func(t *testing.T) {
			h := newBareHarness(t)
			reads := 0
			h.deps.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) {
				reads++
				if reads > 1 {
					return false, context.DeadlineExceeded
				}
				return true, nil
			}
			released := queuedClaim()
			released.State, released.Generation = StateLaunching, 1
			released.LaunchFrom = AutomaticLaunch()
			released.Pending = &Delivery{ID: "outbox:53", Task: "look at the production check", CheckLook: CheckLook{Look: 1, OpenedAt: epoch},
				LookID: "look-1", QueuedAt: epoch}
			if refusal == "session hold" {
				released.Session, released.SessionFile = session, sessionFile
				h.store.setHold(sessionID(session), rootToken)
			}
			if err := h.store.PutClaim(h.ctx, released); err != nil {
				t.Fatal(err)
			}
			if err := h.store.PutDelivery(h.ctx, testToken, *released.Pending); err != nil {
				t.Fatal(err)
			}
			h.start(released)
			if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !ok {
				t.Fatalf("release unfinished launch = %t, %v", ok, err)
			}
			if refusal == "tree lifecycle" {
				h.store.fail("AdmitClaim", treelifecycle.ErrLifecycleClosed)
			}
			err := h.handle(spawnUnfinished)
			if !errors.Is(err, context.DeadlineExceeded) || reads != 2 {
				t.Fatalf("relaunch = %v after %d look reads, want the final look read's failure", err, reads)
			}
			if refusal == "tree lifecycle" && !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
				t.Fatalf("relaunch = %v, want the lifecycle refusal beside the read's failure", err)
			}
			if refusal == "session hold" && !errors.As(err, new(*RefusedError)) {
				t.Fatalf("relaunch = %v, want the session refusal beside the read's failure", err)
			}
			if h.m.BootRelaunchOwed() {
				t.Error("the refused relaunch is still owed after the final look read failed")
			}
			h.advance(testProbe)
			h.wantState(StateQueued)
			h.wantStarts(testToken, 0)
		})
	}
}

// A boot launch whose work its issue left is not revived by an unanswered final look read. The
// boot's relaunch of a launch it released meets the window after a refused claim write, so it
// waits for the window's end as the boot's own retry (armBootRelaunch). The issue leaves the
// start's work meanwhile, so the retry at the window's end judges the start left
// (startLeftWhileParked), as the launch gate judges it (admitTry), and ends the claim's session at
// once with no process (startLeft): the check look task the claim holds is not read to keep the
// launch, so the read of that look after the window-end decision's own settle, which fails, decides
// nothing about it. The claim is queued, no boot relaunch is owed in memory or in the store, no
// retry is armed, and no process ever starts.
//
// The negative controls are a let-go that keeps the mark (letGo), under which the store still owes
// the boot's relaunch of work its issue left, so the next boot would relaunch it; and the held
// task read again to keep the launch where the start's work left (startLeftWhileParked going on
// where pendingWorkHolds answers), under which the failed read leaves the launch waiting launching
// for the machine's retry.
func TestWindowBootStartLeftSurvivesAFailedFinalLookRead(t *testing.T) {
	t.Parallel()
	holds := true
	// reads counts the reads of the look. failAt, once set, is the first read that fails: the read
	// after the window-end decision's own settle, which holds.
	reads, failAt := 0, 0
	c := queuedClaim()
	c.State, c.Generation, c.Start = StateLaunching, 1, startOfPhase
	c.LaunchFrom = WorkflowLaunch(7)
	c.Pending = &Delivery{ID: "outbox:56", Task: "check", CheckLook: CheckLook{Look: 1, OpenedAt: epoch}, LookID: "look-1", QueuedAt: epoch}
	h, s := refusingHarness(t, c, func(h *harness) {
		stepStandsAnswering(&holds, nil)(&h.deps)
		h.deps.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) {
			reads++
			if failAt > 0 && reads >= failAt {
				return false, context.DeadlineExceeded
			}
			return true, nil
		}
	})
	if err := h.store.PutDelivery(h.ctx, testToken, *c.Pending); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !ok {
		t.Fatalf("release unfinished launch: %t, %v", ok, err)
	}
	until := h.clock.Now().Add(testProbe)
	s.refuseCalls("PutClaim")
	if err := h.m.Retree(h.ctx, "LEGION-300"); !errors.Is(err, s.err) {
		t.Fatalf("opening the window: %v", err)
	}
	s.refuseWhere(nil)
	if err := h.handle(spawnUnfinished); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("boot relaunch in window answered %v, want the window's wait", err)
	}
	holds, failAt = false, reads+2
	h.advance(until.Sub(h.clock.Now()))
	if reads < failAt {
		t.Fatalf("look read %d times, want the final read after the window-end decision's settle (read %d), which fails", reads, failAt)
	}
	h.wantStarts(testToken, 0)
	got, stored := h.claim(), h.store.load(testToken)
	if got.State != StateQueued || got.Locator != nil || h.m.BootRelaunchOwed() || stored.OwedBootRelaunch() || !stored.RelaunchOwedAt.IsZero() {
		t.Fatalf("at the window's end the claim is %s with process %+v, boot relaunch owed %t; the store holds %s with relaunch owed at %v; want it queued with no process and no boot relaunch owed in either",
			got.State, got.Locator, h.m.BootRelaunchOwed(), stored.State, stored.RelaunchOwedAt)
	}
	if h.armed(TimerRelaunch) || h.armed(TimerBootRelaunch) {
		t.Fatalf("at the window's end the machine's retry is armed %t and the boot's %t; want neither", h.armed(TimerRelaunch), h.armed(TimerBootRelaunch))
	}
	failAt = 0
	h.advance(testProbe)
	h.wantStarts(testToken, 0)
}

// A fresh session asked in the window after a refused claim write stops nothing: its launch would
// wait for the window's end, where no one makes it, so the asker is answered the window's wait
// (writesHeldUntil) and the agent keeps running in its session, the process it runs and the claim
// as they were. The asker asks again once the window is over, and the fresh session is made then.
//
// The negative control is the fresh session stopping the agent before its revive meets the window
// (freshSessionOf reading no window): the process is stopped, and the claim is left with no process
// and nothing to launch it.
func TestAFreshSessionInTheWindowStopsNothing(t *testing.T) {
	t.Parallel()
	h, s := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	running := h.locator()
	s.refuseCalls("PutClaim")
	c := h.claim()
	if err := h.m.EntryGiven(h.ctx, c.Role, c.GivenEntry+1); !errors.Is(err, s.err) {
		t.Fatalf("the write that opens the window answered %v, want the store's refusal", err)
	}
	h.settle(h.m)
	s.refuseWhere(nil)
	stops, starts := len(h.calls("Stop")), h.starts(testToken)

	err := h.handle(RequestFreshSession{Claim: testToken, By: AskedByOperator})
	if !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the fresh session inside the window answered %v, want the window's wait", err)
	}
	if got := h.claim(); got.State != StateReady || got.Locator == nil || *got.Locator != running || len(h.calls("Stop")) != stops {
		t.Fatalf("after the fresh session inside the window the claim is %s with process %+v, %d stops; want it ready over %+v, nothing stopped",
			got.State, got.Locator, len(h.calls("Stop"))-stops, running)
	}
	h.advance(testProbe)
	h.must(RequestFreshSession{Claim: testToken, By: AskedByOperator})
	if n := h.starts(testToken) - starts; n != 1 {
		t.Fatalf("the fresh session asked again after the window started %d processes, want its one launch", n)
	}
}

// Retiring a task while the boot's relaunch waits keeps that relaunch owed, in memory and in the
// store, with its retry armed, and the relaunch is made once.
func TestARetirementWhileTheBootsRelaunchWaitsKeepsItOwed(t *testing.T) {
	t.Parallel()
	for _, look := range []bool{false, true} {
		t.Run(fmt.Sprintf("look=%t", look), func(t *testing.T) {
			lookHolds := true
			c := queuedClaim()
			c.State, c.Generation = StateLaunching, 1
			c.LaunchFrom = AutomaticLaunch()
			c.Pending = &Delivery{ID: "outbox:58", Task: "old task", Phase: phase.Testing, Generation: 1, QueuedAt: epoch}
			if look {
				c.Pending.CheckLook = CheckLook{Look: 1, OpenedAt: epoch}
				c.Pending.LookID = "look-1"
			}
			h, _ := refusingHarness(t, c, func(h *harness) {
				h.deps.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) {
					return lookHolds, nil
				}
			})
			if err := h.store.PutDelivery(h.ctx, testToken, *c.Pending); err != nil {
				t.Fatal(err)
			}
			if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !ok || err != nil {
				t.Fatalf("release unfinished launch: %t, %v", ok, err)
			}
			h.store.fail("AdmitClaim", context.DeadlineExceeded)
			if err := h.handle(spawnUnfinished); err == nil {
				t.Fatal("boot relaunch with unanswered admission returned no error")
			}
			h.store.fail("AdmitClaim", nil)
			lookHolds = false
			var retired bool
			var err error
			if look {
				retired, err = h.m.RetireLookTask(h.ctx, c.Pending.CheckLook, false)
			} else {
				retired, err = h.m.RetireStoppedTask(h.ctx, phase.Testing, 1, 0)
			}
			if !retired || err != nil {
				t.Fatalf("retiring task: %t, %v", retired, err)
			}
			stored := h.store.load(testToken)
			if stored.State != StateQueued || stored.Pending != nil {
				t.Fatalf("stored claim after retirement = %s, task %+v; want queued and no task", stored.State, stored.Pending)
			}
			// The boot's relaunch waits as its mark in the store (Claim.OwedBootRelaunch), the claim
			// queued in memory as in the store and its retry armed.
			if got := h.claim(); !got.OwedBootRelaunch() || got.Locator != nil || !stored.OwedBootRelaunch() || !h.armed(TimerBootRelaunch) {
				t.Fatalf("live claim after retirement = %s (relaunch owed %t, stored %t), process %+v, retry armed %t; want the boot's relaunch owed in both and its retry armed",
					got.State, got.OwedBootRelaunch(), stored.OwedBootRelaunch(), got.Locator, h.armed(TimerBootRelaunch))
			}
			h.advance(testProbe)
			h.wantStarts(testToken, 1)
		})
	}
}

// A claim that records its process carries no start's work (Claim.Start), so the start a row
// keeps beside the process it records — one a daemon of the release before the start's columns
// wrote after a rollback, which never clears them — is cleared where the claim is read back or
// written (NormalizeClaim), and the change is reported so the boot writes the row back. A claim
// with no process keeps its start: its launch is still to be judged by it.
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

// A launch the previous daemon left unfinished keeps its original obligation through the restart:
// the boot releases it with its relaunch owed (ReleaseUnfinishedLaunch, Claim.RelaunchOwedAt), and
// the boot's relaunch of it (RequestSpawn.Unfinished) that fails records the failure against that
// exact episode and the relaunch's own launch generation, read back from the stored claim, not
// from anything the relaunch request carries. The negative control is the same restart of a
// claim whose stored start holds no obligation, which records nothing.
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
			released.State, released.Generation, released.Start = StateLaunching, 1, startOfPhase
			released.Start.Obligation = tc.identity
			released.LaunchFrom = WorkflowLaunch(7)
			if err := h.store.PutClaim(h.ctx, released); err != nil {
				t.Fatal(err)
			}
			h.start(released)
			if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !ok {
				t.Fatalf("the boot's release of the unfinished launch = %t, %v; want it released", ok, err)
			}
			h.restart()
			h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})

			_ = h.handle(spawnUnfinished)

			if !tc.want {
				if calls != 0 {
					t.Fatalf("recorded %d failures for a start with no obligation, want none", calls)
				}
				return
			}
			// The released claim is at launch 1; the boot's relaunch is launch 2, which fails and is
			// the one recorded; its retry, launch 3, starts. A failure must name its own launch, so a
			// later delayed write of it cannot overwrite launch 3's (the store's generation fence).
			if calls != 1 || got != tc.identity || launch != 2 || h.claim().Generation != 3 {
				t.Fatalf("recorded %d failures for %+v at launch %d (claim now at %d), want one for the original obligation %+v at the failed launch 2",
					calls, got, launch, h.claim().Generation, tc.identity)
			}
		})
	}
}
