package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// A start that leaves the session its claim records (StartWork's LeaveSession) brings the claim
// back in a session of its own: the rule's resume of a suspended claim and the workflow's retry of
// a retired one each spawn a fresh agent, and the claim records the session it left as abandoned.
// The control is the same start naming a session the claim does not record, which resumes the one
// it does and abandons nothing.
func TestAStartThatLeavesTheRecordedSessionSpawnsAFreshAgent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stop  func(h *harness)
		start func(h *harness, start StartWork) Event
	}{
		{"the rule's resume of a suspended claim", func(h *harness) {
			h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "the test stops it"})
			h.wantState(StateSuspended)
		}, func(h *harness, start StartWork) Event {
			return RequestRuleResume{Claim: h.token, Reason: "the test starts it", Start: start}
		}},
		{"the workflow's retry of a retired claim", func(h *harness) {
			h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
			h.wantState(StateRetired)
		}, func(h *harness, start StartWork) Event { return RequestRetry{Claim: h.token, Start: start} }},
	} {
		for _, leave := range []struct {
			name    string
			session string
			spawns  bool
		}{
			{"it names the session the claim records", session, true},
			{"the control: it names another session", "ses-another", false},
		} {
			t.Run(tc.name+": "+leave.name, func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateIdle)
				tc.stop(h)
				spawns, resumes := len(h.calls("Spawn")), len(h.calls("Resume"))

				h.must(tc.start(h, StartWork{LeaveSession: leave.session}))

				h.wantState(StateLaunching)
				spawned, resumed := len(h.calls("Spawn"))-spawns, len(h.calls("Resume"))-resumes
				got := h.claim()
				if got.Start.LeaveSession != "" {
					t.Fatalf("the claim keeps the start %+v, want no session to leave in it: the start spent it", got.Start)
				}
				if leave.spawns {
					if spawned != 1 || resumed != 0 || got.Session != "" || got.Abandoned.Session != session {
						t.Fatalf("the start spawned %d and resumed %d, and the claim records %q and abandoned %q; want one spawn, no resume, no session and %s abandoned",
							spawned, resumed, got.Session, got.Abandoned.Session, session)
					}
					return
				}
				if spawned != 0 || resumed != 1 || got.Session != session || got.Abandoned.Session != "" {
					t.Fatalf("the start spawned %d and resumed %d, and the claim records %q and abandoned %q; want one resume of %s and nothing abandoned",
						spawned, resumed, got.Session, got.Abandoned.Session, session)
				}
			})
		}
	}
}

// A retry in a new session whose start also leaves the session its claim records asks whether the
// claim may clear that session once (mayForget), as the retry's own ask, and not again as the
// start's: the new session leaves the recorded one already, so the start has nothing left to leave
// (retry). The claim records a session another claim holds, so each ask looks its role up at the
// Envoy listener, which names no holder: the retry spawns a fresh agent and the claim records the
// session it left as abandoned.
//
// The negative control is retry keeping the start's session to leave: revive then asks mayForget
// a second time, under the start's name, and the listener is asked twice.
func TestARetryInANewSessionWhoseStartLeavesTheSessionAsksOnceWhetherItMayClearIt(t *testing.T) {
	const holder = claim.Token("legion-legion-LEGION-209-tester")
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
	h.wantState(StateRetired)
	for _, name := range RecordedHolds(session, sessionFile) {
		h.store.setHold(name, holder)
	}
	asked := 0
	h.deps.RoleHolder = func(context.Context, string) (string, string, error) {
		asked++
		return "", "", nil
	}
	h.restart()
	spawns, resumes := len(h.calls("Spawn")), len(h.calls("Resume"))

	h.must(RequestRetry{Claim: h.token, FreshSession: true, Start: StartWork{LeaveSession: session}})

	if asked != 1 {
		t.Fatalf("the listener was asked %d times, want once: the retry's new session leaves the session the start leaves", asked)
	}
	h.wantState(StateLaunching)
	spawned, resumed := len(h.calls("Spawn"))-spawns, len(h.calls("Resume"))-resumes
	if got := h.claim(); spawned != 1 || resumed != 0 || got.Session != "" || got.Abandoned.Session != session {
		t.Fatalf("the retry spawned %d and resumed %d, and the claim records %q and abandoned %q; want one spawn, no resume, no session and %s abandoned",
			spawned, resumed, got.Session, got.Abandoned.Session, session)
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
// delivers to the claim it finds launching (deliverLater), a production check look's task, or an
// operator's own task, which names no phase. By the turn the issue has left the start's work, so
// the launch goes on for the task the claim holds where its send would still deliver it
// (pendingWorkHolds): the claim is not suspended, its process starts, and the task it is sent at
// its ready is that one. A task of no phase is never put to the phase judge, and holds by it,
// whatever that judge would answer of a phase, but a look's task is held to its look as its send
// holds it (lookHolds): the launch goes on for an operator's task and for the task of a look that
// holds. The controls are the same park over a newer task its send would drop as well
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
				deps.PhaseHolds = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
					if d.Phase == phase.Testing {
						return broughtBackHolds, nil
					}
					return tc.newerHolds, nil
				}
				deps.LookHolds = func(context.Context, string, CheckLook, string) (bool, error) { return tc.fenceHolds, nil }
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
				if got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || (newer.Phase != "" && got.Pending != nil) {
					t.Fatalf("the parked start's claim after its turn = %s by %q holding %+v, want suspended by the daemon holding no task of a phase",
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
// The negative control is the read's failure handed to relaunchRefused, whose line says the
// lifecycle check of the relaunch failed.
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
// decision answers the start left and nothing more, which its timer logs whole at Debug, with no
// row's error among it (wantNoTimerFaults), and logs nothing at Error. The control is the same
// parked start whose work still holds at the grant, which starts once while the next start waits.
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

// A suspension can reach a claim while the grant of its issue pod's start judges the launch the
// gate parked: the daemon's suspension of a claim whose next start leaves its session
// (internal/daemon's suspendToLeave) arrives while the grant's read of the start's work waits on
// the issue's record (startLeftWhileParked), and waits for the grant's lock. It names the session
// it leaves (RequestSuspend.LeavesSession), so its mark stands until its own decision takes the
// lock (stopStart), and the start the granted launch registers meanwhile
// is born cancelled (startable): the runtime is asked for no process, nothing is marked as a stop
// left unconfirmed (stopUnconfirmed), the suspension's own row suspends the claim for the daemon
// with no process recorded, and the pod goes to the next start that waits, whose start line names
// the suspension as what ended its wait, with no timer fault (wantNoTimerFaults). The read is
// held until the suspension has asked the start in flight to stop (Machine.startStopAsked), the
// order of a suspension that meets the read, and it then answers that the work still holds, so
// the suspension alone ends the launch. The control is the same held read that no suspension
// meets: the grant starts once while the next start waits.
func TestASuspensionWhileAGrantJudgesItsParkedStartStartsNoProcess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		suspend bool
	}{
		{"the daemon's suspension arrives during the grant's read of the start's work", true},
		{"the control: no suspension arrives during the read", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := podHarness(t, "")
			var holding atomic.Bool
			reading, release := make(chan struct{}, 1), make(chan struct{})
			releaseRead := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseRead)
			h.deps.PhaseHolds = func(_ context.Context, c Claim, _ Delivery) (bool, error) {
				if c.Role == claim.RoleImplementer && holding.CompareAndSwap(true, false) {
					reading <- struct{}{}
					<-release
				}
				return true, nil
			}
			first, second := h.podRole(claim.RoleArchitect, StateSuspended), h.podRole(claim.RoleImplementer, StateSuspended)
			third := h.podRole(claim.RoleTester, StateSuspended)
			h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
			h.wantStarts(first.token, 1)
			h.parks(second, RequestRuleResume{Claim: second.token, Reason: "it owns its issue's phase", Start: startOfPhase}, 0)
			h.parks(third, RequestResume{Claim: third.token, By: SuspendedByOperator}, 0)

			holding.Store(true)
			h.loadEnds(first)
			testwait.Receive(t, "the grant's read of the parked start's work", reading)

			if !tc.suspend {
				releaseRead()
				h.wantGrantedStart(second, 1)
				h.wantStarts(third.token, 0)
				h.postsReturned()
				h.wantNoTimerFaults()
				return
			}
			asked := make(chan struct{})
			second.m.startStopAsked = func() { close(asked) }
			suspended := h.postAsync(second.m, leavingSuspension(second.token, second.session))
			testwait.Receive(t, "the suspension's stop of the start in flight", asked)
			releaseRead()
			err := testwait.ReceiveWithin(t, helperWait(t), "the daemon's suspension", "the decision has not ended", suspended)
			h.wantStarts(second.token, 0)
			if err != nil {
				t.Fatalf("the daemon's suspension answered %v, want it landed at once", err)
			}
			if got := h.claimOf(second.m); got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || got.Locator != nil {
				t.Fatalf("the claim after the suspension = %s by %q recording %+v, want suspended by the daemon with no process",
					got.State, got.SuspendedBy, got.Locator)
			}
			if second.m.stopUnconfirmed {
				t.Fatal("the cut grant marked a stop left unconfirmed, want none: its park stopped what the launch let go, and it asked the runtime for nothing")
			}
			h.wantGrantedStart(third, 1)
			h.wantStartLine(third.token, podIssue, &podWait{claim: second.token, waited: podLoadSettle, endedBy: "suspension"})
			h.postsReturned()
			h.wantNoTimerFaults()
		})
	}
}

// A suspension can reach a claim while the wake pacing's turn of its parked launch judges that
// launch: the daemon's suspension of a claim whose next start leaves its session
// (internal/daemon's suspendToLeave) arrives while the turn's read of the start's work waits on the
// issue's record (runWake, startLeftWhileParked), and waits for the turn's lock. It names the
// session it leaves (RequestSuspend.LeavesSession), so its mark stands until its own decision
// takes the lock (stopStart), and the start the turn's launch registers
// meanwhile is born cancelled (startable), and that try writes nothing and asks the runtime for
// nothing (launchTries): the claim keeps the generation the park wrote, in memory and in the store,
// the suspension's own row suspends it for the daemon with no process recorded, nothing is marked
// as a stop left unconfirmed (stopUnconfirmed), and the timer that ran the turn logs no fault,
// since its answer is that start's cancellation alone (fire, cutAlone). The read is held until the
// suspension has asked the start in flight to stop (Machine.startStopAsked), and it then answers
// that the work still holds, so the suspension alone ends the launch. The control is the same held
// read that no suspension meets: the turn starts the process once.
func TestASuspensionDuringAPacedWakesTurnStartsNoProcess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		suspend bool
	}{
		{"the daemon's suspension arrives during the turn's read of the start's work", true},
		{"the control: no suspension arrives during the read", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var holding atomic.Bool
			reading, release := make(chan struct{}, 1), make(chan struct{})
			releaseRead := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseRead)
			h := pacedHarness(t, wakeRate, func(d *Deps) {
				d.PhaseHolds = func(_ context.Context, c Claim, _ Delivery) (bool, error) {
					if c.Token == secondToken && holding.CompareAndSwap(true, false) {
						reading <- struct{}{}
						<-release
					}
					return true, nil
				}
			})
			second := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.must(RequestSpawn{Claim: h.token})
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase})
			if second.View().WakeWaiting == nil {
				t.Fatal("the second claim's launch is not waiting its turn")
			}
			h.wantStarts(secondToken, 0)
			parked := second.View().Claim.Generation

			holding.Store(true)
			moved := make(chan struct{})
			go func() {
				defer close(moved)
				h.clock.Advance(wakeInterval + wakePart)
			}()
			testwait.Receive(t, "the turn's read of the parked start's work", reading)

			if !tc.suspend {
				releaseRead()
				testwait.Receive(t, "the move of the clock that ran the turn", moved)
				h.settle(second)
				h.wantStarts(secondToken, 1)
				h.wantNoTimerFaults()
				return
			}
			asked := make(chan struct{})
			second.startStopAsked = func() { close(asked) }
			suspended := h.postAsync(second, leavingSuspension(secondToken, session))
			testwait.Receive(t, "the suspension's stop of the start in flight", asked)
			releaseRead()
			testwait.Receive(t, "the move of the clock that ran the turn", moved)
			err := testwait.ReceiveWithin(t, helperWait(t), "the daemon's suspension", "the decision has not ended", suspended)
			h.wantStarts(secondToken, 0)
			if lines := h.logs.lines("cancelling a start that registered while a suspension that leaves the claim's session waits for its decision"); len(lines) != 1 {
				t.Fatalf("the turn's launch logged %d starts born cancelled, want one: %v", len(lines), lines)
			}
			if err != nil {
				t.Fatalf("the daemon's suspension answered %v, want it landed at once", err)
			}
			got, stored := h.claimOf(second), h.store.load(secondToken)
			if got.Generation != parked || stored.Generation != parked {
				t.Fatalf("the claim is at generation %d in memory and %d in the store after the cut turn, want %d, the park's: the cut try wrote a try",
					got.Generation, stored.Generation, parked)
			}
			if got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || got.Locator != nil {
				t.Fatalf("the claim after the suspension = %s by %q recording %+v, want suspended by the daemon with no process",
					got.State, got.SuspendedBy, got.Locator)
			}
			if second.stopUnconfirmed {
				t.Fatal("the cut turn marked a stop left unconfirmed, want none: it let nothing go and asked the runtime for nothing")
			}
			h.wantNoTimerFaults()
		})
	}
}

// cutSpawn holds Spawn until its context ends and answers that end, joined to also where the
// test gives one: a start a suspension cut short in the runtime, whose runtime answers a failure
// of its own beside the cut.
type cutSpawn struct {
	*fake.Runtime
	entered chan struct{}
	also    error
}

func (s *cutSpawn) Spawn(ctx context.Context, _ runtime.SpawnSpec) (runtime.Locator, error) {
	s.entered <- struct{}{}
	<-ctx.Done()
	if s.also != nil {
		return runtime.Locator{}, errors.Join(ctx.Err(), s.also)
	}
	return runtime.Locator{}, ctx.Err()
}

// A timer's decision whose start a suspension cut short logs no fault only where that suspension
// leaves the claim's session and the answer is that cut alone (fire, cutForLeave, cutAlone). Here
// the paced wake's turn of a parked launch asks the runtime for its process, and a daemon's
// suspension cuts that start short in the runtime. Where the suspension leaves the session and the
// runtime answers a failure of its own beside the cut, the timer logs that answer at Error,
// whole. The control is the same leave's cut answered with the start's cancellation alone, which
// the timer writes at Debug and logs no fault for. A plain suspension's cut, answered with the
// cancellation alone, is logged at Error as a timer's cut answer always was.
func TestATimersAnswerOfACutStartThatCarriesAnotherFailureIsAFault(t *testing.T) {
	for _, tc := range []struct {
		name   string
		also   error
		leaves bool
		// fault is what the one fault at Error names, "" for a cut logged at Debug.
		fault string
	}{
		{"the runtime answers a failure of its own beside the cut", errBoom, true, errBoom.Error()},
		{"the control: the runtime answers the cut alone", nil, true, ""},
		{"a plain suspension's cut, answered alone, is a fault as it always was", nil, false, context.Canceled.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			spawn := &cutSpawn{Runtime: h.rt, entered: make(chan struct{}, 1), also: tc.also}
			h.deps.Runtime = spawn
			second := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.must(RequestSpawn{Claim: h.token})
			h.mustPostTo(second, RequestSpawn{Claim: secondToken})
			if second.View().WakeWaiting == nil {
				t.Fatal("the second claim's launch is not waiting its turn")
			}

			moved := make(chan struct{})
			go func() {
				defer close(moved)
				h.clock.Advance(wakeInterval + wakePart)
			}()
			testwait.Receive(t, "the turn's start in the runtime", spawn.entered)
			suspension := plainSuspension(secondToken)
			if tc.leaves {
				suspension = leavingSuspension(secondToken, session)
			}
			suspended := h.postAsync(second, suspension)
			testwait.Receive(t, "the move of the clock that ran the turn", moved)
			testwait.ReceiveWithin(t, helperWait(t), "the daemon's suspension", "the decision has not ended", suspended)
			h.settle(second)

			faults := h.logs.lines("supervise: timer")
			cuts := h.logs.lines("a timer's decision ended a launch a suspension that leaves its session cut short")
			if tc.fault != "" {
				if len(faults) != 1 || !strings.Contains(faults[0], "level=ERROR") || !strings.Contains(faults[0], tc.fault) || len(cuts) != 0 {
					t.Fatalf("the timer logged faults %v and cut lines %v, want one fault at Error naming %q and no cut line", faults, cuts, tc.fault)
				}
				return
			}
			if len(faults) != 0 || len(cuts) != 1 {
				t.Fatalf("the timer logged faults %v and cut lines %v, want no fault and one cut line", faults, cuts)
			}
		})
	}
}

// leavingSuspension is the daemon's suspension of token to leave session, as internal/daemon's
// suspendToLeave sends it: naming the session it leaves (RequestSuspend.LeavesSession).
func leavingSuspension(token claim.Token, session string) RequestSuspend {
	return RequestSuspend{Claim: token, By: SuspendedByDaemon, LeavesSession: session,
		Reason: fmt.Sprintf("its agent's step on %s starts in a session of its own, which leaves session %s", podIssue, session)}
}

// plainSuspension is a daemon's suspension of token that leaves no session, as the daemon's other
// suspensions, the idle release, the pause and the operator send one.
func plainSuspension(token claim.Token) RequestSuspend {
	return RequestSuspend{Claim: token, By: SuspendedByDaemon, Reason: "the tree lingers"}
}

// wantHeldOverAStart is m's claim after a suspension that met a start it let run: the start's
// process recorded, the claim still launching, and the daemon's suspension held until the agent
// is ready (holdSuspendUntilReady), with no start born cancelled.
func (h *harness) wantHeldOverAStart(m *Machine) {
	h.t.Helper()
	got := h.claimOf(m)
	if got.State != StateLaunching || got.Locator == nil || !got.SuspensionHeld || got.SuspensionHeldBy != SuspendedByDaemon {
		h.t.Fatalf("the claim after the plain suspension = %s recording %+v, holding a suspension %v by %q; want launching over its process with the daemon's suspension held",
			got.State, got.Locator, got.SuspensionHeld, got.SuspensionHeldBy)
	}
	if lines := h.logs.lines("cancelling a start that registered while a suspension"); len(lines) != 0 {
		h.t.Fatalf("the launch logged %d starts born cancelled, want none: %v", len(lines), lines)
	}
}

// A suspension that leaves no session — the daemon's other suspensions, the idle release, the
// pause, the operator's — and that reaches a claim while a parked launch is judged under the
// machine's lock keeps what it always did: it cuts short only a start already registered
// (stopStart), so the launch that registers after it asked starts its process, and the suspension
// waits for that agent to be ready (ErrSuspendHeld, holdSuspendUntilReady). The session it keeps
// is the one that start resumes, so nothing it ends comes back. The read of the start's work is
// held, as in the leave's tests (TestASuspensionWhileAGrantJudgesItsParkedStartStartsNoProcess,
// TestASuspensionDuringAPacedWakesTurnStartsNoProcess), until the suspension has asked the start in
// flight to stop (Machine.startStopAsked), at the pod's grant and at the paced wake's turn.
func TestAPlainSuspensionRacingAParkedStartWaitsForTheAgent(t *testing.T) {
	held := func(t *testing.T, suspended <-chan error) {
		t.Helper()
		if err := testwait.ReceiveWithin(t, helperWait(t), "the plain suspension", "the decision has not ended", suspended); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the plain suspension answered %v, want it held for the agent's ready (%v)", err, ErrSuspendHeld)
		}
	}
	t.Run("at the pod's grant", func(t *testing.T) {
		h := podHarness(t, "")
		var holding atomic.Bool
		reading, release := make(chan struct{}, 1), make(chan struct{})
		releaseRead := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseRead)
		h.deps.PhaseHolds = func(_ context.Context, c Claim, _ Delivery) (bool, error) {
			if c.Role == claim.RoleImplementer && holding.CompareAndSwap(true, false) {
				reading <- struct{}{}
				<-release
			}
			return true, nil
		}
		first, second := h.podRole(claim.RoleArchitect, StateSuspended), h.podRole(claim.RoleImplementer, StateSuspended)
		third := h.podRole(claim.RoleTester, StateSuspended)
		h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
		h.wantStarts(first.token, 1)
		h.parks(second, RequestRuleResume{Claim: second.token, Reason: "it owns its issue's phase", Start: startOfPhase}, 0)
		h.parks(third, RequestResume{Claim: third.token, By: SuspendedByOperator}, 0)

		holding.Store(true)
		h.loadEnds(first)
		testwait.Receive(t, "the grant's read of the parked start's work", reading)
		asked := make(chan struct{})
		second.m.startStopAsked = func() { close(asked) }
		suspended := h.postAsync(second.m, plainSuspension(second.token))
		testwait.Receive(t, "the suspension's stop of the start in flight", asked)
		releaseRead()
		held(t, suspended)
		h.wantStarts(second.token, 1)
		h.wantHeldOverAStart(second.m)
		h.wantStarts(third.token, 0)
		h.postsReturned()
		h.wantNoTimerFaults()
	})
	t.Run("at the paced wake's turn", func(t *testing.T) {
		var holding atomic.Bool
		reading, release := make(chan struct{}, 1), make(chan struct{})
		releaseRead := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseRead)
		h := pacedHarness(t, wakeRate, func(d *Deps) {
			d.PhaseHolds = func(_ context.Context, c Claim, _ Delivery) (bool, error) {
				if c.Token == secondToken && holding.CompareAndSwap(true, false) {
					reading <- struct{}{}
					<-release
				}
				return true, nil
			}
		})
		second := h.machineFor(wakeClaim(secondToken, StateQueued))
		h.must(RequestSpawn{Claim: h.token})
		h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase})
		if second.View().WakeWaiting == nil {
			t.Fatal("the second claim's launch is not waiting its turn")
		}

		holding.Store(true)
		moved := make(chan struct{})
		go func() {
			defer close(moved)
			h.clock.Advance(wakeInterval + wakePart)
		}()
		testwait.Receive(t, "the turn's read of the parked start's work", reading)
		asked := make(chan struct{})
		second.startStopAsked = func() { close(asked) }
		suspended := h.postAsync(second, plainSuspension(secondToken))
		testwait.Receive(t, "the suspension's stop of the start in flight", asked)
		releaseRead()
		testwait.Receive(t, "the move of the clock that ran the turn", moved)
		held(t, suspended)
		h.wantStarts(secondToken, 1)
		h.wantHeldOverAStart(second)
		h.wantNoTimerFaults()
	})
}

// contextStore wraps a Store so PutClaim fails with ctx.Err() when its context is already
// cancelled, as Postgres does.
type contextStore struct {
	Store
	onPut func(context.Context, Claim) error
}

func (s *contextStore) PutClaim(ctx context.Context, c Claim) error {
	if s.onPut != nil {
		if err := s.onPut(ctx, c); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.PutClaim(ctx, c)
}

// A plain suspension (LeavesSession == "") cancelling a registered relaunch of an idle claim — a
// stale-plugin relaunch whose launchNow has already letGo the claim's locator — ends as on main:
// launchTries does not return early before writeTry, so writeTry writes StateLaunching with no
// process before its store write fails on the cancelled context (or the runtime call fails), and
// the suspension's own row decides it from StateLaunching (holdSuspendUntilReady) rather than
// finding StateIdle with a nil locator (which would dereference nil in makeStop).
func TestAPlainSuspensionCancellingAnIdleRelaunchWritesLaunchingAndSuspendsWithoutNilLocator(t *testing.T) {
	t.Run("plain suspension cancels the relaunch before writeTry completes", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.m.deps.PluginContract = h.claim().PluginContract + 1
		h.m.deps.PluginRelaunchable = true
		// Wrap the store so PutClaim respects ctx.Err(), as Postgres does.
		h.m.deps.Store = &contextStore{Store: h.store}

		// Cancel the relaunch's context before launchTries reaches writeTry (as when a shutdown
		// or cancellation meets the relaunch after letGo, before writeTry): on main, launchTries
		// reaches writeTry, sets m.claim.State = StateLaunching with Locator == nil, and persist
		// fails on ctx.Canceled. At 95b448686bc9, launchTries returned early before writeTry,
		// leaving the claim in StateIdle with a nil locator so a plain suspension's suspend row
		// panicked in makeStop.
		relaunchCtx, cancel := context.WithCancel(h.ctx)
		cancel()
		err := h.m.Handle(relaunchCtx, StalePlugin{Claim: h.token, Trigger: "sweep"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled idle relaunch = %v, want context.Canceled", err)
		}
		got := h.claim()
		if got.State != StateLaunching || got.Locator != nil {
			t.Fatalf("after the cancelled idle relaunch the claim is %s with locator %+v; want %s with no locator so a plain suspension never meets StateIdle with a nil locator",
				got.State, got.Locator, StateLaunching)
		}
		// Mark a start as stopped by a plain suspension, as if a plain suspension cancelled it,
		// and deliver the plain suspension: it must suspend the claim cleanly from StateLaunching
		// without panicking in makeStop.
		h.m.startMu.Lock()
		h.m.startStopped = true
		h.m.startMu.Unlock()
		if err := h.handle(plainSuspension(h.token)); err != nil {
			t.Fatalf("the plain suspension after the cancelled idle relaunch = %v, want nil", err)
		}
		if after := h.claim(); after.State != StateSuspended || after.SuspendedBy != SuspendedByDaemon || after.Locator != nil {
			t.Fatalf("after the plain suspension the claim is %s by %q with locator %+v; want suspended by the daemon with no locator",
				after.State, after.SuspendedBy, after.Locator)
		}
	})

	t.Run("plain suspension cancels a registered idle relaunch in flight", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.m.deps.PluginContract = h.claim().PluginContract + 1
		h.m.deps.PluginRelaunchable = true

		// Hold the first try's Resume until a plain suspension cancels it in flight; the try must
		// run m.start and mark stopUnconfirmed = true as on main, and the suspension's row must
		// suspend the claim cleanly from StateLaunching.
		entered := make(chan struct{}, 1)
		h.rt.OnResume = func(ctx context.Context) error {
			entered <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		relaunching := h.postAsync(h.m, StalePlugin{Claim: h.token, Trigger: "sweep"})
		testwait.Receive(t, "the idle relaunch entering Resume", entered)
		suspended := h.postAsync(h.m, plainSuspension(h.token))
		if err := testwait.ReceiveWithin(t, helperWait(t), "the cancelled idle relaunch", "the relaunch has not ended", relaunching); !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled idle relaunch = %v, want context.Canceled", err)
		}
		if err := testwait.ReceiveWithin(t, helperWait(t), "the plain suspension", "the suspension has not ended", suspended); err != nil {
			t.Fatalf("the plain suspension = %v, want nil", err)
		}
		if after := h.claim(); after.State != StateSuspended || after.SuspendedBy != SuspendedByDaemon || after.Locator != nil {
			t.Fatalf("after the plain suspension the claim is %s by %q with locator %+v; want suspended by the daemon with no locator",
				after.State, after.SuspendedBy, after.Locator)
		}
		if !h.m.stopUnconfirmed {
			t.Fatal("stopUnconfirmed = false after a plain suspension cancelled an in-flight relaunch, want true as on main")
		}
	})
}

// A leaving suspension (RequestSuspend.LeavesSession) rechecks under the decision's lock that the
// claim still records the session being left: where the claim has moved to another session (or no
// session) before the suspension's decision takes the lock, the suspension decides nothing, stops
// no process, and leaves no mark standing.
func TestALeavingSuspensionDecidesNothingWhenTheClaimNoLongerRecordsThatSession(t *testing.T) {
	h := newHarness(t)
	h.reach(StateIdle)
	mark := h.m.MarkLeave()
	if got := h.m.LeaveMarks(); got != 1 {
		t.Fatalf("LeaveMarks after MarkLeave = %d, want 1", got)
	}
	req := leavingSuspension(h.token, "ses-already-left")
	req.LeaveMark = mark
	if err := h.handle(req); err != nil {
		t.Fatalf("the leaving suspension for another session = %v, want nil", err)
	}
	if got := h.m.LeaveMarks(); got != 0 {
		t.Fatalf("LeaveMarks after Handle = %d, want 0", got)
	}
	got := h.claim()
	if got.State != StateIdle || got.Locator == nil {
		t.Fatalf("the claim after a leaving suspension for another session = %s with locator %+v, want still %s with its process",
			got.State, got.Locator, StateIdle)
	}
	h.wantCalls("Suspend", 0)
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

// A workflow start's launch whose first try fails is tried again after the backoff its charge asks
// (launchTries, backOff), and a try under a Sandbox can take minutes, so the next try judges the
// start's work again: where the issue left it during the failed try, the claim is suspended for
// the daemon with no second try made, and the request answers ErrStartLeft with no row's error
// beside it, so the start's runner finishes its row without delivering its task. It holds for the
// three requests of a workflow start alike: a spawn of a queued claim, whose row allows that end
// (onSpawn's suspended), a resume by rule, which ends suspended as it began, and a retry of a failed
// claim, whose row allows that end too (onRetry's suspended). The control is each request whose
// work still holds, which tries again and starts the process.
//
// The negative controls are the next try judged by nothing (the l.charged judge of launchTries
// deleted), which launches a second time, and the spawn's or the retry's row without suspended
// among its ends, which joins the row's own error to the request's answer.
func TestAStartsNextTryAfterAFailedTryJudgesItsWorkAgain(t *testing.T) {
	for _, request := range []struct {
		name  string
		claim func() Claim
		ev    Event
	}{
		{"a spawn", queuedClaim, RequestSpawn{Claim: testToken, Start: startOfPhase}},
		{"a resume by rule", func() Claim {
			c := queuedClaim()
			c.State, c.Generation, c.Session, c.SessionFile, c.SuspendedBy = StateSuspended, 1, session, sessionFile, SuspendedByDaemon
			return c
		}, RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase", Start: startOfPhase}},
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
				phaseHoldsAnswering(&holds, nil)(&h.deps)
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
				if !errors.Is(err, ErrStartLeft) || errors.Is(err, errOutsideRow) || got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon {
					t.Fatalf("%s = %v and the claim is %s by %q, want ErrStartLeft with no row's error and the claim suspended by the daemon", request.name, err, got.State, got.SuspendedBy)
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
	left := fmt.Errorf("start of %s for phase testing of run 1: %w", testToken, ErrStartLeft)
	outside := fmt.Errorf("supervise: row %q moved %s from %s to %s, %w", "launch", testToken, StateQueued, StateSuspended, errOutsideRow)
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

// The boot launches again a launch the previous daemon left, which it released to queued
// (Claim.ReleasedLaunch), and judges its start where the restart's wait ends (startLeftWhileParked),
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
			h.deps.PhaseHolds = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				switch {
				case readFails && d.Phase == tc.failing:
					return false, errors.New("read LEGION-209: connection refused")
				case d.Phase == startOfPhase.Phase:
					return tc.task == nil, nil
				}
				return true, nil
			}
			released := queuedClaim()
			released.Generation, released.Start, released.Pending = 1, startOfPhase, tc.task
			if err := h.store.PutClaim(h.ctx, released); err != nil {
				t.Fatal(err)
			}
			if tc.task != nil {
				if err := h.store.PutDelivery(h.ctx, testToken, *tc.task); err != nil {
					t.Fatal(err)
				}
			}
			h.start(released)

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
