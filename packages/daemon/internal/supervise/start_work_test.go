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

// The boot launches again a launch the previous daemon left, which it released to queued, and
// nothing else makes that relaunch before the next restart: the supervisor drops a failed
// decision's event, and the boot's start of the queued owners passed the claim over for the
// relaunch (BootRelaunchOwed). So where a store that did not answer leaves the relaunch unmade — a
// claim write the rule owes, or a read that failed — the machine makes it again at the probe
// interval, whichever step of the decision met the store: the admission, the take-back written
// before it, the lifecycle check after it, the read of the session a forget asks, the read of the
// production check look of the task the claim holds and the retirement of a task whose look
// ended (settle, before the row), and, for a relaunch the window after a refused claim write held
// back to its end (reviveAfterWindow), the admission there and the lifecycle check after an
// admission that landed there, whose retry stays the boot's relaunch's and one admission does. The
// claim waits launching with no process; each retry settles the claim again as the boot released
// it, so a store that stays silent across probe intervals is asked again at each, and the process
// starts once, when the store answers. A relaunch an answer decides leaves the claim queued and is
// made by nothing here: a claim write the store refused, the tree's refusal, a start whose work
// its issue left, and a decision the daemon's stop ended, whose claim the next boot takes up.
//
// The negative controls are the retry left unarmed where the decision ends (endBootRelaunch arming
// nothing), which fails every row the store did not answer but the two at the window's end, which
// the window's own retry makes again (reviveAfterWindow); the check reading no answer
// (launchUnmade taking every claim with no process in the state the launch found as unmade), which
// fails the tree's refusal, the start left and the stop; the retry of the launch admitted at the
// window's end left unmarked as the boot's, which fails that row at its wait; and a second
// admission planted in that retry, which fails that row's count of admissions after the retry. A
// claim write the store refused passes under all four: the rebuild over the row drops whatever the
// refused decision armed.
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
				if err := r.h.handle(spawnUnfinished); err != nil {
					t.Fatalf("the relaunch inside the window answered %v, want it taken for the window's end", err)
				}
				if got := r.h.claim(); got.State != StateLaunching || got.Locator != nil || r.h.starts(testToken) != 0 {
					t.Fatalf("the relaunch inside the window left the claim %s with process %+v and %d starts; want it launching with no process until the window's end",
						got.State, got.Locator, r.h.starts(testToken))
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
				if err := r.h.handle(spawnUnfinished); err != nil {
					t.Fatalf("the relaunch inside the window answered %v, want it taken for the window's end", err)
				}
				r.h.store.fail("CheckLaunch", unanswered("launch"))
				r.h.advance(until.Sub(r.h.clock.Now()))
				r.h.m.mu.Lock()
				waiting := r.h.m.relaunch
				r.h.m.mu.Unlock()
				if waiting == nil || !waiting.boot {
					t.Fatalf("the launch admitted at the window's end waits as %+v, want a retry of the boot's relaunch", waiting)
				}
				if n := r.admissions(); n != 1 {
					t.Fatalf("the store was asked %d admissions, want the one at the window's end", n)
				}
				if stored := r.h.store.load(testToken); !stored.UnfinishedLaunch() {
					t.Fatalf("the store holds the admitted launch %s, want an unfinished launch", stored.State)
				}
				return func() { r.h.store.fail("CheckLaunch", nil) }
			}, after: func(t *testing.T, r *bootRelaunchRig) {
				if n := r.admissions(); n != 1 {
					t.Fatalf("after the retry launched the claim the store was asked %d admissions, want the one at the window's end", n)
				}
			}},
		{name: "the store refuses its admission", relaunch: func(t *testing.T, r *bootRelaunchRig) func() {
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
			if tc.edit != nil {
				tc.edit(&released)
			}
			r.h, r.s = refusingHarness(t, released, func(h *harness) {
				h.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) {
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

			got := r.h.claim()
			r.h.wantStarts(testToken, 0)
			if tc.retried && (got.State != StateLaunching || got.Locator != nil) {
				t.Fatalf("the relaunch the store did not answer left the claim %s with process %+v; want it launching with no process for the retry",
					got.State, got.Locator)
			}
			if !tc.retried && (got.State != StateQueued || got.Locator != nil) {
				t.Fatalf("the relaunch an answer decided left the claim %s with process %+v; want it queued with no process", got.State, got.Locator)
			}
			for probe := 1; probe <= tc.outage; probe++ {
				before := tc.attempts(r)
				r.h.advance(testProbe)
				r.h.wantStarts(testToken, 0)
				if got := r.h.claim(); got.State != StateLaunching || got.Locator != nil {
					t.Fatalf("at probe interval %d of the outage the claim is %s with process %+v; want it launching with no process for the next retry",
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
// decides the relaunch: it is not made again (relaunchUnmade), so no process starts for the work
// the issue left once the retirement lands. The control is the same relaunch whose retirement
// lands, which is retried by nothing either.
//
// The negative control is launchUnmade reading the retirement the store did not answer alone,
// beside the start left: the relaunch is then retried at the probe interval, over a claim whose
// start the end cleared.
func TestABootRelaunchRefusedForItsWorkDoesNotRetryAFailedRetirement(t *testing.T) {
	t.Parallel()
	for _, retirementFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("retirement fails %t", retirementFails), func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
			released := queuedClaim()
			released.State, released.Generation, released.Start = StateLaunching, 1, startOfPhase
			released.Pending = &Delivery{ID: "outbox:52", Task: "the old phase's task", Phase: phase.Testing, Generation: 1, QueuedAt: epoch}
			if _, err := h.store.PutClaim(h.ctx, released); err != nil {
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
// fails, the answer still holds the refusal, which decides the relaunch: it is not made again
// (relaunchUnmade).
//
// The negative control is launchUnmade reading the failed read alone, beside the refusal: the
// relaunch is then retried at the probe interval, and the claim waits launching for it.
func TestABootRelaunchRefusalIsNotRetriedWhenItsFinalLookReadFails(t *testing.T) {
	t.Parallel()
	for _, refusal := range []string{"tree lifecycle", "session hold"} {
		t.Run(refusal, func(t *testing.T) {
			h := newBareHarness(t)
			reads := 0
			h.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) {
				reads++
				if reads > 1 {
					return false, context.DeadlineExceeded
				}
				return true, nil
			}
			released := queuedClaim()
			released.State, released.Generation = StateLaunching, 1
			released.Pending = &Delivery{ID: "outbox:53", Task: "look at the production check", CheckLook: CheckLook{Look: 1, OpenedAt: epoch},
				LookID: "look-1", QueuedAt: epoch}
			if refusal == "session hold" {
				released.Session, released.SessionFile = session, sessionFile
				h.store.setHold(sessionID(session), rootToken)
			}
			if _, err := h.store.PutClaim(h.ctx, released); err != nil {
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

// A retry the machine armed for another decision is no retry of the boot's relaunch: a workflow
// start's spawn that met the window after a refused claim write leaves its revive waiting for the
// window's end (reviveAfterWindow), and the boot's relaunch that comes meanwhile finds the claim
// launching and is refused (the claim is already launched). The waiting revive stays the start's
// (waitingRelaunch.boot, set where relaunchLater arms it), so its decision at the window's end is
// no decision of the boot's relaunch: where the store does not answer its admission, the revive
// is made again at the probe interval as the start's own (the window's end's retry), never as the
// boot's relaunch, and the start's launch is made once the store answers.
//
// The negative control is the boot's decision marking whatever retry waits as its own: the
// start's waiting revive, and the retry it arms at the window's end, are then the boot's.
func TestABootRelaunchRefusedBesideAnotherRequestsRetryLeavesThatRetryTheRequests(t *testing.T) {
	t.Parallel()
	released := queuedClaim()
	released.State, released.Generation = StateLaunching, 1
	h, s := refusingHarness(t, released)
	if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !ok {
		t.Fatalf("the boot's release of the uncertain launch = %t, %v; want it released", ok, err)
	}
	until := h.clock.Now().Add(testProbe)
	s.refuseCalls("PutClaim")
	if err := h.m.Retree(h.ctx, "LEGION-300"); !errors.Is(err, s.err) {
		t.Fatalf("the write that opens the window answered %v, want the store's refusal", err)
	}
	h.settle(h.m)
	s.refuseWhere(nil)
	if err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase}); err != nil {
		t.Fatalf("the start's spawn inside the window answered %v, want it taken for the window's end", err)
	}
	var refused *RefusedError
	if err := h.handle(spawnUnfinished); !errors.As(err, &refused) {
		t.Fatalf("the boot's relaunch beside the start's waiting revive answered %v, want it refused: the claim is already launched", err)
	}
	wantRetryOfTheStart := func(when string) {
		t.Helper()
		h.m.mu.Lock()
		waiting := h.m.relaunch
		h.m.mu.Unlock()
		if waiting == nil || waiting.boot {
			t.Fatalf("%s the retry waiting is %+v; want the start's revive, no retry of the boot's relaunch", when, waiting)
		}
	}
	wantRetryOfTheStart("after the boot's refused relaunch")

	h.store.fail("AdmitClaim", fmt.Errorf("admit claim %s: %w", testToken, context.DeadlineExceeded))
	h.advance(until.Sub(h.clock.Now()))

	if lines := h.logs.lines("supervise: the store did not answer the boot's relaunch"); len(lines) != 0 {
		t.Fatalf("the start's revive at the window's end was made again as the boot's relaunch: %q", lines)
	}
	if lines := h.logs.lines("supervise: the store did not answer the launch made at the window's end"); len(lines) != 1 {
		t.Fatalf("the start's revive the store did not answer at the window's end wrote %q; want its own retry's one line", lines)
	}
	wantRetryOfTheStart("after the window's end the store did not answer")
	h.wantStarts(testToken, 0)
	h.store.fail("AdmitClaim", nil)
	h.advance(testProbe)
	h.wantStarts(testToken, 1)
}

// A retry asked in the window after a refused claim write is admitted once, at the window's end,
// and its budget stays one attempt short of the limit. Where the lifecycle check after that
// admission goes unanswered, the admitted retry waits as an unfinished launch: the store records it
// launching for agent-b at every step — a second unanswered check, an unanswered read of the
// start's work, a later claim write — no second admission writes the failed state back over it,
// and a restart reads it as a launch to make. The launch is made once the store answers.
//
// The negative controls are the window's revive made again whole after its admission landed,
// under which the store holds the retry failed after the first unanswered check, and a second
// admission planted in the launch's retry, which leaves the row launching and fails the count of
// admissions at the second unanswered check.
func TestWindowRetryKeepsOneAttemptAfterAnAdmittedLifecycleFailure(t *testing.T) {
	t.Parallel()
	c := queuedClaim()
	c.State, c.Generation = StateFailed, 1
	c.Budgets.LaunchFailures = testLimits().LaunchFailures
	c.Failure, c.FailureCause = "launch failures ran out", CauseNeverRegistered
	readFails := false
	c.Session, c.SessionFile, c.SessionAgent = session, sessionFile, "agent-a"
	h, s := refusingHarness(t, c, func(h *harness) {
		h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) {
			if readFails {
				return false, context.DeadlineExceeded
			}
			return true, nil
		}
	})
	until := h.clock.Now().Add(testProbe)
	s.refuseCalls("PutClaim")
	if err := h.m.Retree(h.ctx, "LEGION-300"); !errors.Is(err, s.err) {
		t.Fatalf("opening the window: %v", err)
	}
	s.refuseWhere(nil)
	start := StartWork{Phase: phase.Testing, Generation: 1, Agent: "agent-b"}
	if err := h.handle(RequestRetry{Claim: testToken, OneAttemptLeft: true, Start: start}); err != nil {
		t.Fatalf("retry in window: %v", err)
	}
	wantWaitingLaunch := func(when string) {
		t.Helper()
		h.wantStarts(testToken, 0)
		if got := h.claim().Budgets.LaunchFailures; got != testLimits().LaunchFailures-1 {
			t.Fatalf("%s the launch failure count is %d, want one short of the limit", when, got)
		}
		stored := h.store.load(testToken)
		if !stored.UnfinishedLaunch() || stored.SessionAgent != "agent-b" {
			t.Fatalf("%s the store holds the admitted retry %s (failure %q) with agent %q, want an unfinished launch of agent-b",
				when, stored.State, stored.Failure, stored.SessionAgent)
		}
		admissions := len(slices.DeleteFunc(s.since(0), func(call string) bool { return call != "AdmitClaim" }))
		if admissions != 1 {
			t.Fatalf("%s the store was asked %d admissions, want the one that landed", when, admissions)
		}
	}
	h.store.fail("CheckLaunch", context.DeadlineExceeded)
	h.advance(until.Sub(h.clock.Now()))
	wantWaitingLaunch("after the admission whose lifecycle check went unanswered,")
	h.advance(testProbe)
	wantWaitingLaunch("after a second unanswered lifecycle check,")
	h.store.fail("CheckLaunch", nil)
	readFails = true
	h.advance(testProbe)
	wantWaitingLaunch("after an unanswered read of the start's work,")
	h.m.mu.Lock()
	err := h.m.persist(h.ctx)
	h.m.unlock()
	if err != nil {
		t.Fatalf("writing the admitted retry: %v", err)
	}
	wantWaitingLaunch("after a later claim write,")
	restarted, quiet := h.rowMachine()
	defer quiet()
	if got := restarted.Claim(); !got.UnfinishedLaunch() || got.SessionAgent != "agent-b" {
		t.Fatalf("after restart the admitted retry is %s with agent %q, want an unfinished launch of agent-b", got.State, got.SessionAgent)
	}
	readFails = false
	h.advance(testProbe)
	h.wantStarts(testToken, 1)
	if got := h.claim().Budgets.LaunchFailures; got != testLimits().LaunchFailures-1 {
		t.Fatalf("after retry the launch failure count is %d, want one short of the limit", got)
	}
}

// A start asked in the window after a refused claim write is admitted at the window's end, and
// where the lifecycle check after that admission goes unanswered, its launch waits with no process.
// The issue then leaves the start's work. Where the wait ends, the launch is judged as every launch
// that waited is (startLeftWhileParked): a claim holding a newer task of work its issue still holds,
// which the outbox delivered to the launching claim, launches for that task; a claim holding no task
// starts no process, ends its session and is left queued with its start cleared, in memory and in
// the store alike.
func TestWindowStartLeftAfterAdmissionIsJudgedAsAWaitingLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		task bool
	}{
		{"the claim holds a newer task of work its issue still holds", true},
		{"the claim holds no task", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			startHolds := true
			h, s := refusingHarness(t, queuedClaim(), func(h *harness) {
				h.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
					if d.Phase == phase.Testing {
						return startHolds, nil
					}
					return true, nil
				}
			})
			until := h.clock.Now().Add(testProbe)
			s.refuseCalls("PutClaim")
			if err := h.m.Retree(h.ctx, "LEGION-300"); !errors.Is(err, s.err) {
				t.Fatalf("opening the window: %v", err)
			}
			s.refuseWhere(nil)
			if err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase}); err != nil {
				t.Fatalf("start in window: %v", err)
			}
			h.store.fail("CheckLaunch", context.DeadlineExceeded)
			h.advance(until.Sub(h.clock.Now()))
			h.wantStarts(testToken, 0)

			startHolds = false
			newer := RequestDeliver{Claim: testToken, ID: "outbox:41", Row: 41, Task: "implement what the tester returned",
				Phase: phase.Implementing, Generation: 1}
			if tc.task {
				if err := h.handle(newer); err != nil {
					t.Fatalf("delivering the newer task: %v", err)
				}
				if p := h.claim().Pending; p == nil || p.ID != newer.ID {
					t.Fatalf("the launching claim holds %+v, want the newer task %s pending", p, newer.ID)
				}
			}
			h.store.fail("CheckLaunch", nil)
			h.advance(testProbe)

			got, stored := h.claim(), h.store.load(testToken)
			if tc.task {
				h.wantStarts(testToken, 1)
				if got.State != StateLaunching || got.Pending == nil || got.Pending.ID != newer.ID {
					t.Fatalf("the claim after the wait = %s holding %+v, want launching for the newer task %s", got.State, got.Pending, newer.ID)
				}
				return
			}
			h.wantStarts(testToken, 0)
			if got.State != StateQueued || got.Start.Phase != "" || stored.State != StateQueued || stored.Start.Phase != "" {
				t.Fatalf("the claim after the wait = %s with start %+v, stored %s with start %+v; want queued with no start in both",
					got.State, got.Start, stored.State, stored.Start)
			}
		})
	}
}

// A launch admitted at the window's end whose lifecycle check the store did not answer waits as an
// unfinished launch, its check made again at each probe interval. Where the tree's lifecycle then
// refuses that launch — the tree reopened at a later epoch, or its lifecycle closed — the claim's
// session ends and the claim is left queued, in memory and in the store, with no process and no
// retry waiting, as a reserved cleanup leaves a refused relaunch (relaunchRefused): a claim bound to
// an epoch that is no longer open never launches, and the role's next start admits it again at the
// open epoch. No process starts, however many probe intervals pass.
//
// The negative control is the refusal of a claim with no process tried again like a store that did
// not answer (relaunchRefused's tree refusal narrowed to a reserved cleanup), under which the claim
// waits launching with its retry armed at every probe interval.
func TestWindowAdmittedLaunchTheTreeRefusesEndsItsSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
	}{
		{"a stale epoch", treelifecycle.ErrEpochStale},
		{"a closed lifecycle", treelifecycle.ErrLifecycleClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, s := refusingHarness(t, queuedClaim())
			until := h.clock.Now().Add(testProbe)
			s.refuseCalls("PutClaim")
			if err := h.m.Retree(h.ctx, "LEGION-300"); !errors.Is(err, s.err) {
				t.Fatalf("opening the window: %v", err)
			}
			s.refuseWhere(nil)
			if err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase}); err != nil {
				t.Fatalf("start in window: %v", err)
			}
			h.store.fail("CheckLaunch", fmt.Errorf("launch claim %s: %w", testToken, context.DeadlineExceeded))
			h.advance(until.Sub(h.clock.Now()))
			if stored := h.store.load(testToken); !stored.UnfinishedLaunch() {
				t.Fatalf("after the unanswered check the store holds the admitted launch %s, want an unfinished launch", stored.State)
			}

			h.store.fail("CheckLaunch", fmt.Errorf("launch claim %s: %w", testToken, tc.refusal))
			for range 3 {
				h.advance(testProbe)
			}

			got, stored := h.claim(), h.store.load(testToken)
			h.m.mu.Lock()
			waiting := h.m.relaunch
			_, armed := h.m.timers[TimerRelaunch]
			h.m.mu.Unlock()
			if got.State != StateQueued || got.Locator != nil || waiting != nil || armed || stored.State != StateQueued {
				t.Fatalf("after the tree's refusal the claim is %s (stored %s) with process %+v, retry %+v, timer armed %t; want queued in both, no process and no retry",
					got.State, stored.State, got.Locator, waiting, armed)
			}
			h.wantStarts(testToken, 0)
		})
	}
}

// A boot launch whose work left is not revived by an unanswered final look read.
func TestWindowBootStartLeftSurvivesAFailedFinalLookRead(t *testing.T) {
	t.Parallel()
	holds := true
	reads := 0
	c := queuedClaim()
	c.State, c.Generation, c.Start = StateLaunching, 1, startOfPhase
	c.Pending = &Delivery{ID: "outbox:56", Task: "check", CheckLook: CheckLook{Look: 1, OpenedAt: epoch}, LookID: "look-1", QueuedAt: epoch}
	h, s := refusingHarness(t, c, func(h *harness) {
		stepStandsAnswering(&holds, nil)(&h.deps)
		h.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) {
			reads++
			if reads >= 3 {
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
	if err := h.handle(spawnUnfinished); err != nil {
		t.Fatalf("boot relaunch in window: %v", err)
	}
	holds = false
	h.advance(until.Sub(h.clock.Now()))
	if reads < 3 {
		t.Fatalf("look read %d times, want failed final settlement", reads)
	}
	if h.m.BootRelaunchOwed() {
		t.Fatal("the refused boot launch is still owed after the final look read failed")
	}
	h.wantStarts(testToken, 0)
}

// A retirement repair before admission must not persist a launch for the previous session's agent.
func TestWindowRetirementRepairDoesNotPersistAnUnadmittedLaunch(t *testing.T) {
	t.Parallel()
	lookHolds := true
	c := queuedClaim()
	c.Generation, c.Session, c.SessionFile, c.SessionAgent = 1, session, sessionFile, "agent-a"
	c.Pending = &Delivery{ID: "outbox:57", Task: "check", CheckLook: CheckLook{Look: 1, OpenedAt: epoch}, LookID: "look-1", QueuedAt: epoch}
	h, s := refusingHarness(t, c, func(h *harness) {
		h.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) {
			return lookHolds, nil
		}
	})
	if err := h.store.PutDelivery(h.ctx, testToken, *c.Pending); err != nil {
		t.Fatal(err)
	}
	until := h.clock.Now().Add(testProbe)
	s.refuseCalls("PutClaim")
	if err := h.m.Retree(h.ctx, "LEGION-300"); !errors.Is(err, s.err) {
		t.Fatalf("opening the window: %v", err)
	}
	s.refuseWhere(nil)
	start := StartWork{Phase: phase.Testing, Generation: 1, Agent: "agent-b"}
	if err := h.handle(RequestSpawn{Claim: testToken, Start: start}); err != nil {
		t.Fatalf("start in window: %v", err)
	}
	lookHolds = false
	h.store.fail("RetireDelivery", context.DeadlineExceeded)
	h.advance(until.Sub(h.clock.Now()))
	h.wantStarts(testToken, 0)
	h.store.fail("RetireDelivery", nil)
	h.store.fail("AdmitClaim", context.DeadlineExceeded)
	h.advance(testProbe)
	stored := h.store.load(testToken)
	if stored.Pending != nil {
		t.Fatalf("retirement repair did not remove the task: %+v", stored.Pending)
	}
	h.restart()
	restarted := h.claim()
	if restarted.State != StateQueued || restarted.UnfinishedLaunch() {
		t.Fatalf("after retirement repair and restart claim is %s, unfinished=%t, session agent=%q; want queued with no unfinished launch before admission", restarted.State, restarted.UnfinishedLaunch(), restarted.SessionAgent)
	}
	h.wantStarts(testToken, 0)
}

// Retiring a task while a deferred admission waits keeps the live launch and its timer.
func TestWindowRetirementKeepsTheDeferredLaunch(t *testing.T) {
	t.Parallel()
	for _, boot := range []bool{false, true} {
		for _, look := range []bool{false, true} {
			t.Run(fmt.Sprintf("boot=%t/look=%t", boot, look), func(t *testing.T) {
				lookHolds := true
				c := queuedClaim()
				c.Generation = 1
				if boot {
					c.State = StateLaunching
				} else {
					c.State = StateFailed
					c.Failure, c.FailureCause = "launch failures ran out", CauseNeverRegistered
				}
				c.Pending = &Delivery{ID: "outbox:58", Task: "old task", Phase: phase.Testing, Generation: 1, QueuedAt: epoch}
				if look {
					c.Pending.CheckLook = CheckLook{Look: 1, OpenedAt: epoch}
					c.Pending.LookID = "look-1"
				}
				h, s := refusingHarness(t, c, func(h *harness) {
					h.deps.LookHolds = func(context.Context, string, claim.Role, CheckLook, string) (bool, error) {
						return lookHolds, nil
					}
				})
				if err := h.store.PutDelivery(h.ctx, testToken, *c.Pending); err != nil {
					t.Fatal(err)
				}
				if boot {
					if ok, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !ok || err != nil {
						t.Fatalf("release unfinished launch: %t, %v", ok, err)
					}
					h.store.fail("AdmitClaim", context.DeadlineExceeded)
					if err := h.handle(spawnUnfinished); err == nil {
						t.Fatal("boot relaunch with unanswered admission returned no error")
					}
				} else {
					until := h.clock.Now().Add(testProbe)
					s.refuseCalls("PutClaim")
					if err := h.m.Retree(h.ctx, "LEGION-300"); !errors.Is(err, s.err) {
						t.Fatalf("opening the window: %v", err)
					}
					s.refuseWhere(nil)
					if err := h.handle(RequestRetry{Claim: testToken}); err != nil {
						t.Fatalf("request inside window: %v", err)
					}
					h.store.fail("AdmitClaim", context.DeadlineExceeded)
					h.advance(until.Sub(h.clock.Now()))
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
				wantStored := StateFailed
				if boot {
					wantStored = StateQueued
				}
				if stored.State != wantStored || stored.Pending != nil {
					t.Fatalf("stored claim after retirement = %s, task %+v; want %s and no task", stored.State, stored.Pending, wantStored)
				}
				if got := h.claim(); got.State != StateLaunching || got.Locator != nil {
					t.Fatalf("live claim after retirement = %s, process %+v; want launching with no process", got.State, got.Locator)
				}
				h.m.mu.Lock()
				waiting := h.m.relaunch
				h.m.mu.Unlock()
				if waiting == nil || waiting.boot != boot {
					t.Fatalf("waiting launch = %+v, want boot ownership %t", waiting, boot)
				}
				h.advance(testProbe)
				h.wantStarts(testToken, 1)
			})
		}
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
