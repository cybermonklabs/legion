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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
			if _, err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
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
			if _, err := h.store.PutClaim(h.ctx, suspended); err != nil {
				t.Fatal(err)
			}
			h.start(suspended)

			err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase})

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
			if _, err := h.store.PutClaim(h.ctx, failed); err != nil {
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
			if got.State != StateQueued || got.Pending != nil {
				t.Fatalf("the parked start's claim after its turn = %s holding %+v, want queued holding no task",
					got.State, got.Pending)
			}
			h.wantNoTimerFaults()
		})
	}
}

// A start that brings its role back and hands it nothing can have its launch parked by the wake
// pacing, and while it waits a task can reach the claim: a tester's return to implementing, whose
// task the outbox delivers to the claim it finds launching (deliverLater), a production check
// look's task, or an operator's own task, which names no phase. By the turn the issue has left the
// start's work, so the launch goes on for the task the claim holds where its send would still
// deliver it (pendingWorkHolds): the claim is not suspended, its process starts, and the task it is
// sent at its ready is that one. A task of no phase is never put to the phase judge, and holds by
// it, whatever that judge would answer of a phase, but a look's task is held to its look as its
// send holds it (lookHolds): the launch goes on for an operator's task and for the task of a look
// that holds. The controls are the same park over a newer task its send would drop as well
// (pendingDrop) — a task of a phase the issue left, a look's whose look ended, a retro's wake its
// tree takes no more, a retro after a close that is no longer open, an older daemon's ask of an
// update round, the daemon's own delivery of a relaunch's record that no longer tells — each of
// which suspends the claim for the daemon with no process started, as every park whose start's
// work the issue left does over a claim that holds no task its send would deliver; a task of a
// phase is retired unsent with the suspension (settle), and one of no phase waits on the suspended
// claim for its own send's drop.
//
// The negative controls are the rule reverted (the `return false, nil` of startLeftWhileParked's
// `if holds` branch deleted, so the case falls through to startLeft), under which the cases that
// go on suspend the claim with no process started; pendingWorkHolds refusing every task of no
// phase (`|| p.Phase == ""`), under which the claim that holds the operator's task is suspended
// with no process started; and pendingWorkHolds asking the phase judge alone, under which the
// look's, the retro wake's, the retro's and the update round's tasks start a process. The relaunch
// record's delivery is no work of the claim's (HoldsWork) before any drop is asked.
func TestAParkedBroughtBackStartGoesOnForTheNewerTaskItsClaimHolds(t *testing.T) {
	t.Parallel()
	look := CheckLook{Look: 2, OpenedAt: epoch}
	lookTask := RequestDeliver{ID: "outbox:42", Row: 42, Task: "Production check of LEGION-209.", Generation: 1,
		CheckLook: look, LookID: "LOOKIDOFLOOKTWO"}
	for _, tc := range []struct {
		name       string
		newer      RequestDeliver
		newerHolds bool
		fenceHolds bool
		goesOn     bool
	}{
		{"the newer task's work still holds at the turn", RequestDeliver{ID: "outbox:41", Row: 41,
			Task: "implement what the tester returned", Phase: phase.Implementing, Generation: 1}, true, true, true},
		{"an operator's own task, of no phase", RequestDeliver{Task: "look at the flaky test first"}, false, false, true},
		{"a production check look's task whose look still holds", lookTask, false, true, true},
		{"the control: the issue has left the newer task's work too", RequestDeliver{ID: "outbox:41", Row: 41,
			Task: "implement what the tester returned", Phase: phase.Implementing, Generation: 1}, false, true, false},
		{"the control: a production check look's task whose look ended", lookTask, true, false, false},
		{"the control: a retro's wake whose tree takes it no more", RequestDeliver{ID: RetroWakeTaskID("outbox:43"), Row: 43,
			Task: "A retro's finding wakes the tree's architect."}, true, false, false},
		{"the control: a retro after a close that is no longer open", RequestDeliver{ID: "outbox:44", Row: 44,
			Task: "Continue Closed. Issue: LEGION-209. Phase: retro.", Generation: 1, RetroRun: 1}, true, false, false},
		{"the control: an older daemon's ask of an update round", RequestDeliver{ID: updateTaskID("pod:r1"),
			Task: "Push your work: the pod is updated next."}, true, true, false},
		{"the control: the daemon's own delivery of a relaunch's record that no longer tells", RequestDeliver{ID: relaunchTaskID(),
			Task: "Your last process ended while it worked."}, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broughtBackHolds := true
			h := pacedHarness(t, wakeRate, func(deps *Deps) {
				deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
					if d.Phase == phase.Testing {
						return broughtBackHolds, nil
					}
					return tc.newerHolds, nil
				}
				deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) { return tc.fenceHolds, nil }
				deps.RetroWakeHolds = func(context.Context, string) (bool, error) { return tc.fenceHolds, nil }
				deps.RetroAfterCloseHolds = func(context.Context, string, RetroRun) (bool, error) { return tc.fenceHolds, nil }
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
				if got.State != StateQueued || (newer.Phase != "" && got.Pending != nil) {
					t.Fatalf("the parked start's claim after its turn = %s holding %+v, want queued holding no task of a phase",
						got.State, got.Pending)
				}
				return
			}
			h.wantStarts(h.token, 1)
			if got.State != StateLaunching || got.Pending == nil || got.Pending.Task != newer.Task {
				t.Fatalf("the parked start's claim after its turn = %s holding %+v, want launching holding the newer task %q",
					got.State, got.Pending, newer.Task)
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
	t.Parallel()
	holds := true
	h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase})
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
			h.mustPostTo(first.m, RequestSpawn{Claim: first.token, Exempt: true})
			h.wantStarts(first.token, 1)
			h.parks(second, RequestSpawn{Claim: second.token, Start: startOfPhase}, 0)
			h.parks(third, RequestSpawn{Claim: third.token, Exempt: true}, 0)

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
			if _, err := h.store.PutClaim(h.ctx, suspended); err != nil {
				t.Fatal(err)
			}
			h.start(suspended)
			storeDown := fmt.Errorf("resume %s: %w: dial tcp: connection refused", testToken, runtime.ErrSessionStore)
			h.rt.OnResume = func(context.Context) error { return storeDown }

			if err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase}); !errors.Is(err, runtime.ErrSessionStore) {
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
	t.Parallel()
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
			h, s := refusingHarness(t, queuedClaim(), func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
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

// A request whose revive met the window after a refused claim write is answered with no error, so
// its launch is the machine's to make at the window's end (reviveAfterWindow), and nothing else
// makes it: the request is done. So the revive at the window's end settles the claim as the
// request found it, as the head of the request's own decision did, and where the store does not
// answer a call of that settle or of the revive — a claim write the rule owes, or a read that
// failed (storeUnanswered) — the revive is made again at the probe interval, for a workflow start
// and for a person's retry alike: the claim waits launching with no process, and starts once the
// store answers. A refusal at the window's end decides the revive: the tree's lifecycle closed
// leaves the claim as the request found it, and nothing makes the revive again.
//
// The negative controls are the revive at the window's end arming nothing where the store did not
// answer, which leaves the claim as the request found it in the first three rows, and the code
// before the window's end settled the claim, under which the look's row launches without the read;
// and the check reading no answer (launchUnmade taking every claim with no process in the state
// the request found as unmade), which retries the tree's refusal of the control row.
func TestARequestRevivedAtItsWindowsEndIsMadeAgainWhereTheStoreDidNotAnswer(t *testing.T) {
	t.Parallel()
	failed := func() Claim {
		c := queuedClaim()
		c.State, c.Generation = StateFailed, 1
		c.Failure, c.FailureCause = "launch failures ran out", CauseNeverRegistered
		return c
	}
	lookTask := &Delivery{ID: "outbox:55", Task: "look at the production check", CheckLook: CheckLook{Look: 1, OpenedAt: epoch},
		LookID: "look-1", QueuedAt: epoch}
	for _, tc := range []struct {
		name    string
		claim   func() Claim
		task    *Delivery
		request Event
		retried bool
		// fault makes the row's store call at the window's end go unanswered, or refused, and
		// answers what removes it.
		fault func(h *harness, lookFails *atomic.Bool) (answer func())
	}{
		{name: "a workflow start's spawn whose admission is not answered", claim: queuedClaim,
			request: RequestSpawn{Claim: testToken, Start: startOfPhase}, retried: true,
			fault: func(h *harness, _ *atomic.Bool) func() {
				h.store.fail("AdmitClaim", fmt.Errorf("admit claim %s: %w", testToken, context.DeadlineExceeded))
				return func() { h.store.fail("AdmitClaim", nil) }
			}},
		{name: "a person's retry of a failed claim whose admission is not answered", claim: failed,
			request: RequestAskedRetry{Claim: testToken, By: AskedByOperator}, retried: true,
			fault: func(h *harness, _ *atomic.Bool) func() {
				h.store.fail("AdmitClaim", fmt.Errorf("admit claim %s: %w", testToken, context.DeadlineExceeded))
				return func() { h.store.fail("AdmitClaim", nil) }
			}},
		{name: "a workflow start's spawn whose read of its task's production check look fails", claim: queuedClaim, task: lookTask,
			request: RequestSpawn{Claim: testToken, Start: startOfPhase}, retried: true,
			fault: func(_ *harness, lookFails *atomic.Bool) func() {
				lookFails.Store(true)
				return func() { lookFails.Store(false) }
			}},
		{name: "the control: a workflow start's spawn whose admission the tree's lifecycle refuses", claim: queuedClaim,
			request: RequestSpawn{Claim: testToken, Start: startOfPhase},
			fault: func(h *harness, _ *atomic.Bool) func() {
				h.store.fail("AdmitClaim", fmt.Errorf("admit claim %s: %w", testToken, treelifecycle.ErrLifecycleClosed))
				return func() { h.store.fail("AdmitClaim", nil) }
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var lookFails atomic.Bool
			c := tc.claim()
			c.Pending = tc.task
			found := c.State
			h, s := refusingHarness(t, c, func(h *harness) {
				h.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) {
					if lookFails.Load() {
						return false, errors.New("read the look of LEGION-209: connection refused")
					}
					return true, nil
				}
			})
			if tc.task != nil {
				if err := h.store.PutDelivery(h.ctx, testToken, *tc.task); err != nil {
					t.Fatal(err)
				}
			}
			until := h.clock.Now().Add(testProbe)
			s.refuseCalls("PutClaim")
			if err := h.m.Retree(h.ctx, "LEGION-300"); !errors.Is(err, s.err) {
				t.Fatalf("the write that opens the window answered %v, want the store's refusal", err)
			}
			h.settle(h.m)
			s.refuseWhere(nil)
			if err := h.handle(tc.request); err != nil {
				t.Fatalf("the request inside the window answered %v, want it taken for the window's end", err)
			}
			if got := h.claim(); got.State != StateLaunching || got.Locator != nil || h.starts(testToken) != 0 {
				t.Fatalf("the request inside the window left the claim %s with process %+v and %d starts; want it launching with no process until the window's end",
					got.State, got.Locator, h.starts(testToken))
			}

			answer := tc.fault(h, &lookFails)
			h.advance(until.Sub(h.clock.Now()))

			got := h.claim()
			h.wantStarts(testToken, 0)
			if tc.retried && (got.State != StateLaunching || got.Locator != nil) {
				t.Fatalf("the revive at the window's end the store did not answer left the claim %s with process %+v; want it launching with no process for the retry",
					got.State, got.Locator)
			}
			if !tc.retried && (got.State != found || got.Locator != nil) {
				t.Fatalf("the revive at the window's end a refusal decided left the claim %s with process %+v; want it %s as the request found it",
					got.State, got.Locator, found)
			}
			answer()
			h.advance(testProbe)
			want := 0
			if tc.retried {
				want = 1
			}
			h.wantStarts(testToken, want)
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
		{"a spawn", queuedClaim, RequestSpawn{Claim: testToken, Start: startOfPhase}},
		{"a spawn of an ended session", func() Claim {
			c := queuedClaim()
			c.State, c.Generation, c.Session, c.SessionFile = StateQueued, 1, session, sessionFile
			return c
		}, RequestSpawn{Claim: testToken, Start: startOfPhase}},
		{"a retry", func() Claim {
			c := queuedClaim()
			c.State, c.Generation, c.Session, c.SessionFile = StateFailed, 1, session, sessionFile
			c.Failure, c.FailureCause = "launch failures ran out", CauseNeverRegistered
			return c
		}, RequestRetry{Claim: testToken, FreshSession: true, Start: startOfPhase}},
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
// judges its start where the restart's wait ends (startLeftWhileParked),
// and nothing else makes that relaunch again before the next restart. So a judge whose read fails
// once — the read of the start's work, or of the task the claim holds once the start's work is
// left — leaves the launch to the machine: the relaunch's own decision is answered the read's
// failure, which the boot logs, the claim is written launching with no process, and the launch is
// tried again at the probe interval, which starts the process once the read answers: for the
// start's work that holds, or for the task the claim holds.
//
// The negative control is startReadFailed answering the read's error with no retryLaunchAtProbe:
// the claim then stays queued with no process, and nothing starts one.
func TestABootRelaunchWhoseReadFailedIsTriedAgainAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		task    *Delivery
		failing phase.Phase
	}{
		{"the read of the start's work fails once", nil, phase.Testing},
		{"the read of the task the claim holds fails once", &Delivery{ID: "outbox:41", Task: "implement what the tester returned",
			Phase: phase.Implementing, Generation: 1, QueuedAt: epoch}, phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readFails := true
			h := newBareHarness(t)
			h.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				switch {
				case readFails && d.Phase == tc.failing:
					return false, errors.New("read LEGION-209: connection refused")
				case d.Phase == startOfPhase.Phase:
					return tc.task == nil, nil
				}
				return true, nil
			}
			released := queuedClaim()
			released.State, released.Generation, released.Start, released.Pending = StateLaunching, 1, startOfPhase, tc.task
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

// A launch the previous daemon left parked keeps its original obligation through the restart: the
// boot's relaunch of it (RequestSpawn.Unfinished) that fails records the failure against that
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
			released.Generation, released.Start = 1, startOfPhase
			released.Start.Obligation = tc.identity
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
