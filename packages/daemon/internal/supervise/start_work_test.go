package supervise

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// startOfPhase is the work of a workflow start of testing on run 1, which the outbox's start row
// names and its request carries (StartWork).
var startOfPhase = StartWork{Phase: phase.Testing, Generation: 1}

// phaseHoldsAnswering sets a machine's PhaseHolds to answer *holds for every delivery, and counts
// its calls in *asked where the test gives a counter to read.
func phaseHoldsAnswering(holds *bool, asked *int) func(*Deps) {
	return func(d *Deps) {
		d.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) {
			if asked != nil {
				*asked++
			}
			return *holds, nil
		}
	}
}

// wantNoTimerFaults fails t where a timer's decision of the claims' machines logged a fault
// (`supervise: timer`, fire), or a decision moved a claim outside its row's end states.
func (h *harness) wantNoTimerFaults() {
	h.t.Helper()
	if lines := append(h.logs.lines("supervise: timer"), h.logs.lines(", outside [")...); len(lines) != 0 {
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
			phaseHoldsAnswering(&holds, &asked)(&h.deps)
			if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())

			err := h.handle(RequestSpawn{Claim: testToken, Start: tc.start})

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

// A workflow start's resume by rule of a claim the daemon suspended is judged before anything of
// the claim changes, as its spawn is: a resume of work the issue has left answers ErrStartLeft,
// resumes no session and leaves the claim suspended by the daemon with the session it kept. The
// control is the same resume while its work holds, which resumes that session.
func TestARuleResumeOfWorkTheIssueLeftResumesNoSession(t *testing.T) {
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
			phaseHoldsAnswering(&holds, nil)(&h.deps)
			suspended := queuedClaim()
			suspended.State, suspended.Generation, suspended.Session, suspended.SessionFile = StateSuspended, 1, session, sessionFile
			suspended.SuspendedBy = SuspendedByDaemon
			if err := h.store.PutClaim(h.ctx, suspended); err != nil {
				t.Fatal(err)
			}
			h.start(suspended)

			err := h.handle(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase", Start: startOfPhase})

			if tc.holds {
				if err != nil {
					t.Fatalf("the resume by rule = %v, want it to resume the session", err)
				}
				h.wantCalls("Resume", 1)
				return
			}
			got := h.claim()
			if !errors.Is(err, ErrStartLeft) || got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || got.Session != session {
				t.Fatalf("the resume by rule of work the issue left = %v, the claim %s by %q in session %q; want ErrStartLeft and the claim suspended by the daemon as it was",
					err, got.State, got.SuspendedBy, got.Session)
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
			phaseHoldsAnswering(&holds, nil)(&h.deps)
			failed := queuedClaim()
			failed.State, failed.Generation, failed.Session, failed.SessionFile = StateFailed, 1, session, sessionFile
			failed.Failure, failed.FailureCause = "launch failures ran out", CauseNeverRegistered
			if err := h.store.PutClaim(h.ctx, failed); err != nil {
				t.Fatal(err)
			}
			h.start(failed)

			err := h.handle(RequestRetry{Claim: testToken, FreshSession: true, Start: startOfPhase})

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
			h := pacedHarness(t, wakeRate, phaseHoldsAnswering(&holds, nil))
			second := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.must(RequestSpawn{Claim: h.token})
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase})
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
			if got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || got.Pending != nil {
				t.Fatalf("the parked start's claim after its turn = %s by %q holding %+v, want suspended by the daemon holding no task",
					got.State, got.SuspendedBy, got.Pending)
			}
			h.wantNoTimerFaults()
		})
	}
}

// A start that brings its role back and hands it nothing (the promotion's start of a role of a
// mid-phase member that has run) can have its launch parked by the wake pacing, and while it
// waits a task can reach the claim: a tester's return to implementing, whose task the outbox
// delivers to the claim it finds launching (deliverLater), or an operator's own task, which names
// no phase. By the turn the issue has left the start's work, so the launch goes on for the task
// the claim holds where that task's work still holds (startLeftWhileParked): the claim is not
// suspended, its process starts, and the task it is sent at its ready is that one. A task of no
// phase is never put to the judge, and holds by it, whatever the judge would answer of a phase:
// the launch goes on for an operator's task too. The control is the same park over a newer task of
// a phase whose work the issue has left as well, which suspends the claim for the daemon and
// retires that task unsent, as every park whose start's work the issue left does over a claim
// that holds no task of work its issue still holds.
//
// The negative controls are the rule reverted (the `return false, nil` of startLeftWhileParked's
// `if holds` branch deleted, so the case falls through to startLeft), under which the first two
// cases suspend the claim with no process started, and pendingWorkHolds refusing every task of no
// phase (`|| p.Phase == ""`), under which the operator's task is retired with a suspension.
func TestAParkedBroughtBackStartGoesOnForTheNewerTaskItsClaimHolds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		newer      RequestDeliver
		newerHolds bool
		goesOn     bool
	}{
		{"the newer task's work still holds at the turn", RequestDeliver{ID: "outbox:41", Row: 41,
			Task: "implement what the tester returned", Phase: phase.Implementing, Generation: 1}, true, true},
		{"an operator's own task, of no phase", RequestDeliver{Task: "look at the flaky test first"}, false, true},
		{"the control: the issue has left the newer task's work too", RequestDeliver{ID: "outbox:41", Row: 41,
			Task: "implement what the tester returned", Phase: phase.Implementing, Generation: 1}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broughtBackHolds := true
			h := pacedHarness(t, wakeRate, func(deps *Deps) {
				deps.PhaseHolds = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
					if d.Phase == phase.Testing {
						return broughtBackHolds, nil
					}
					return tc.newerHolds, nil
				}
			})
			other := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.mustPostTo(other, RequestSpawn{Claim: secondToken})
			h.must(RequestSpawn{Claim: h.token, Start: StartWork{Phase: phase.Testing, Generation: 1}})
			h.wantState(StateLaunching)
			h.wantStarts(h.token, 0)

			broughtBackHolds = false
			newer := tc.newer
			newer.Claim = h.token
			h.must(newer)
			if p := h.claim().Pending; p == nil || p.Task != newer.Task {
				t.Fatalf("the parked claim holds %+v, want the newer task %q pending", p, newer.Task)
			}

			h.advance(wakeInterval + wakePart)

			got := h.claim()
			if !tc.goesOn {
				h.wantStarts(h.token, 0)
				if got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || got.Pending != nil {
					t.Fatalf("the parked start's claim after its turn = %s by %q holding %+v, want suspended by the daemon holding no task",
						got.State, got.SuspendedBy, got.Pending)
				}
				return
			}
			h.wantStarts(h.token, 1)
			if got.State != StateLaunching || got.SuspendedBy != "" || got.Pending == nil || got.Pending.Task != newer.Task {
				t.Fatalf("the parked start's claim after its turn = %s by %q holding %+v, want launching, not suspended, holding the newer task %q",
					got.State, got.SuspendedBy, got.Pending, newer.Task)
			}
			id := got.Pending.ID
			h.relaunched()
			if prompts := h.wantPrompts(1); prompts[0].DeliveryID != id {
				t.Fatalf("the launched process was sent delivery %s, want the newer task's %s", prompts[0].DeliveryID, id)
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
	holds := true
	h := pacedHarness(t, wakeRate, phaseHoldsAnswering(&holds, nil))
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase})
	if held := second.View().WakeWaiting; held == nil {
		t.Fatal("the second claim's launch is not waiting its turn")
	}
	h.wantStarts(secondToken, 0)

	holds = false
	err := h.postTo(second, RequestAskedRetry{Claim: secondToken, By: SuspendedByOperator})

	got := h.claimOf(second)
	if err != nil || h.starts(secondToken) != 1 || got.State != StateLaunching || got.SuspendedBy != "" {
		t.Fatalf("the operator's retry = %v; the runtime started %d processes and the claim is %s by %q; want no error, one process and the claim launching",
			err, h.starts(secondToken), got.State, got.SuspendedBy)
	}
}

// A start's launch parked by the wake pacing whose judge cannot read the issue's record at its
// turn starts no process and is tried again at the probe interval, and the line it writes is the
// phase read's, naming the start's phase and run, not a lifecycle check's: an operator who reads it
// looks at the record the judge reads, not at the tree's lifecycle.
//
// The negative control is the read's failure handed to relaunchRefused as it was, whose line says
// the lifecycle check of the relaunch failed.
func TestAFailedReadOfAParkedStartsWorkIsLoggedAsThatRead(t *testing.T) {
	failing := false
	h := pacedHarness(t, wakeRate, func(d *Deps) {
		d.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) {
			if failing {
				return false, errors.New("read LEGION-209: connection refused")
			}
			return true, nil
		}
	})
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase})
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
// decision logs nothing at Error. The control is the same parked start whose work still holds at
// the grant, which starts once while the next start waits.
func TestAStartParkedAtThePodsGateIsJudgedAgainAtItsGrant(t *testing.T) {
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
			phaseHoldsAnswering(&holds, nil)(&h.deps)
			first, second := h.podRole(claim.RoleArchitect, StateSuspended), h.podRole(claim.RoleImplementer, StateSuspended)
			third := h.podRole(claim.RoleTester, StateSuspended)
			h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
			h.wantStarts(first.token, 1)
			h.parks(second, RequestRuleResume{Claim: second.token, Reason: "it owns its issue's phase", Start: startOfPhase}, 0)
			h.parks(third, RequestResume{Claim: third.token, By: SuspendedByOperator}, 0)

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
			if got := h.claimOf(second.m); got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || got.Locator != nil {
				t.Fatalf("the parked start's claim after the grant = %s by %q recording %+v, want suspended by the daemon with no process",
					got.State, got.SuspendedBy, got.Locator)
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
			phaseHoldsAnswering(&holds, nil)(&h.deps)
			suspended := queuedClaim()
			suspended.State, suspended.Generation, suspended.Session, suspended.SessionFile = StateSuspended, 1, session, sessionFile
			suspended.SuspendedBy = SuspendedByDaemon
			if err := h.store.PutClaim(h.ctx, suspended); err != nil {
				t.Fatal(err)
			}
			h.start(suspended)
			storeDown := fmt.Errorf("resume %s: %w: dial tcp: connection refused", testToken, runtime.ErrSessionStore)
			h.rt.OnResume = func(context.Context) error { return storeDown }

			if err := h.handle(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase", Start: startOfPhase}); !errors.Is(err, runtime.ErrSessionStore) {
				t.Fatalf("the start's resume answered %v, want the store's refusal", err)
			}
			h.wantState(StateLaunching)
			h.rt.OnResume = nil
			holds = tc.holds
			h.advance(sessionStoreRetry)

			h.wantCalls("Resume", tc.resumes)
			if got := h.claim(); !tc.holds && (got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon) {
				t.Fatalf("the retried start's claim = %s by %q, want suspended by the daemon", got.State, got.SuspendedBy)
			}
		})
	}
}

// A start's spawn that meets the window after a refused claim write's read is taken, and its launch
// is made at the window's end over the claim as the spawn found it (reviveAfterWindow). The window
// is a wait of the start, the probe interval long, so its end judges the start's work again: a
// start whose work the issue left during the window starts no process and leaves the claim queued,
// as the spawn found it. The control is the same spawn whose work still holds at the window's end,
// which starts once.
//
// The negative control is the window's end judging nothing (the startHolds of reviveAfterWindow's
// closure deleted): the launch is then made for work the issue has left.
func TestAStartWhoseSpawnMetTheWindowIsJudgedAtTheWindowsEnd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		holds  bool
		starts int
	}{
		{"the issue leaves the start's work during the window", false, 0},
		{"the control: the work still holds at the window's end", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := true
			h, s := refusingHarness(t, queuedClaim(), func(h *harness) { phaseHoldsAnswering(&holds, nil)(&h.deps) })
			until := h.clock.Now().Add(testProbe)
			refused := false
			s.refuseWhere(func(method string, _ Claim) bool {
				if refused || method != "AdmitClaim" {
					return false
				}
				refused = true
				return true
			})
			if err := h.handle(RequestSpawn{Claim: h.token, Start: startOfPhase}); !errors.Is(err, s.err) {
				t.Fatalf("the spawn that opens the window returned %v, want the store's refusal", err)
			}
			h.advance(testProbe / 2)
			if err := h.handle(RequestSpawn{Claim: h.token, Start: startOfPhase}); err != nil {
				t.Fatalf("the spawn inside the window answered %v, want it taken", err)
			}

			holds = tc.holds
			h.advance(until.Sub(h.clock.Now()))

			if n := h.starts(h.token); n != tc.starts {
				t.Fatalf("once the window ended %d processes started, want %d", n, tc.starts)
			}
			if got := h.claim(); !tc.holds && (got.State != StateQueued || got.Locator != nil) {
				t.Fatalf("once the window ended the claim is %s with process %+v, want it queued as the spawn found it", got.State, got.Locator)
			}
		})
	}
}

// A start's spawn whose first try fails is tried again after the backoff its charge asks
// (launchTries, backOff), and a try under a Sandbox can take minutes, so the next try judges the
// start's work again: where the issue left it during the failed try, the claim is suspended for
// the daemon with no second try made, and the spawn answers ErrStartLeft alone, so the start's
// runner finishes its row without delivering its task. The spawn's row allows that end (onSpawn's
// suspended). The control is the same spawn whose work still holds, which tries again and starts
// the process.
//
// The negative controls are the next try judged by nothing (the l.charged judge of launchTries
// deleted), which spawns a second time, and the spawn's row without suspended among its ends,
// which joins the row's own error to the spawn's answer.
func TestAStartsNextTryAfterAFailedTryJudgesItsWorkAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		holds  bool
		spawns int
	}{
		{"the issue leaves the start's work during the failed try", false, 1},
		{"the control: the work still holds at the next try", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := true
			h := newBareHarness(t)
			phaseHoldsAnswering(&holds, nil)(&h.deps)
			if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())
			tries := 0
			h.rt.OnSpawn = func(context.Context) error {
				tries++
				if tries > 1 {
					return nil
				}
				holds = tc.holds
				return errors.New("the pod did not come up")
			}

			err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase})

			h.wantCalls("Spawn", tc.spawns)
			got := h.claim()
			if tc.holds {
				if err != nil || got.State != StateLaunching || got.Locator == nil {
					t.Fatalf("the spawn = %v and the claim is %s with process %+v, want no error and the process its second try started", err, got.State, got.Locator)
				}
				return
			}
			if !errors.Is(err, ErrStartLeft) || !StartLeftAlone(err) || got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon {
				t.Fatalf("the spawn = %v and the claim is %s by %q, want ErrStartLeft alone and the claim suspended by the daemon", err, got.State, got.SuspendedBy)
			}
		})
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
// over the row with Start cleared, as before the row held it): the relaunch then launches.
func TestARebuiltParkedStartOfWorkTheIssueLeftStartsNoProcess(t *testing.T) {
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
				phaseHoldsAnswering(&holds, nil)(&h.deps)
			})
			other := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.mustPostTo(other, RequestSpawn{Claim: secondToken})
			h.must(RequestSpawn{Claim: h.token, Start: startOfPhase})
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
			if got := h.claim(); !tc.holds && (got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon) {
				t.Fatalf("after the rebuild's relaunch the claim is %s by %q, want suspended by the daemon", got.State, got.SuspendedBy)
			}
			h.wantNoTimerFaults()
		})
	}
}
