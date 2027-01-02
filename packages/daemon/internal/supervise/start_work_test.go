package supervise

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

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
				deps.RetroWakeHolds = func(context.Context, Claim, Delivery) (bool, error) { return tc.fenceHolds, nil }
				deps.RetroAfterCloseHolds = func(context.Context, Claim, Delivery) (bool, error) { return tc.fenceHolds, nil }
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

func TestARetainedRetroWakeCanResumeTheOriginalOwnerUntilItsFirstWorkingTurn(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := rootClaim()
	c.State, c.Session = StateQueued, session
	h.token = c.Token
	h.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return true, nil }
	now := h.deps.Clock.Now()
	start := StartWork{Generation: 1, ResumeSession: session, RetroCloseAt: now,
		RetroWakeBinding: "4f5d8c1e-0000-4000-8000-000000000001", RetroWakeCopyUntil: now.Add(time.Hour)}
	h.deps.RetroWakeHolds = func(_ context.Context, c Claim, d Delivery) (bool, error) {
		return c.Session == session && d.RetroWakeBinding == start.RetroWakeBinding &&
			d.RetroCloseAt != nil && d.RetroCloseAt.Equal(start.RetroCloseAt) && d.RetroWakeCopyUntil.Equal(start.RetroWakeCopyUntil), nil
	}
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(h.store.load(c.Token))
	h.must(RequestRetry{Claim: c.Token, Row: 1, Start: start})
	h.wantStarts(c.Token, 1)
	h.restart()
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: c.Token, NoWork: true})
	if got := h.store.load(c.Token); got.Session != start.ResumeSession || got.Start != start {
		t.Fatalf("a restart and a turn without work lost the original wake: session %q, start %+v", got.Session, got.Start)
	}
	h.must(StreamTurnEnd{Claim: c.Token})
	h.must(StreamTurnStart{Claim: c.Token})
	if got := h.store.load(c.Token); got.Start != (StartWork{}) {
		t.Fatalf("a working turn did not consume the original wake: %+v", got.Start)
	}
	h.wantStarts(c.Token, 1)
}

func TestANewRunsTaskOutlivesTheWokenProcessThatTookIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		wake  bool
		phase phase.Phase
	}{
		{name: "ordinary start", phase: phase.Planning},
		{name: "retrospective wake", wake: true, phase: phase.Planning},
		{name: "ordinary start of a reopened root"},
		{name: "retrospective wake of a reopened root", wake: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			c := rootClaim()
			c.Session, c.SessionFile, c.Generation = session, sessionFile, 1
			h.token = c.Token
			wakeStands := true
			h.deps.StepStands = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
				return d.Generation == 2 || wakeStands, nil
			}
			h.deps.RetroWakeHolds = func(context.Context, Claim, Delivery) (bool, error) { return wakeStands, nil }
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(h.store.load(c.Token))
			start := StartWork{Phase: phase.Testing, Generation: 1}
			if tc.wake {
				closeAt := h.clock.Now()
				start = StartWork{Generation: 1, ResumeSession: session, RetroCloseAt: closeAt,
					RetroWakeBinding: "4f5d8c1e-0000-4000-8000-000000000001", RetroWakeCopyUntil: closeAt.Add(time.Hour)}
				h.must(RequestDeliver{Claim: c.Token, ID: RetroWakeTaskID("outbox:1"), Task: "A kept finding waits.", Generation: 1,
					RetroCloseAt: &closeAt, RetroWakeBinding: start.RetroWakeBinding, RetroWakeCopyUntil: start.RetroWakeCopyUntil})
			}
			h.must(RequestRetry{Claim: c.Token, Row: 1, Start: start})
			h.wantStarts(c.Token, 1)
			wakeStands = false
			h.connect()
			h.register()
			h.ready()
			if held := h.claim().Pending; held != nil {
				t.Fatalf("after ready the claim holds %s, want the old wake dropped", held.ID)
			}
			h.must(RequestDeliver{Claim: c.Token, ID: "outbox:42", Row: 42, Task: "Plan the next change.", Phase: tc.phase, Generation: 2})
			if got := len(h.prompts()); got != 1 {
				t.Fatalf("the live process received %d prompts, want the new run's task alone", got)
			}
			err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
			h.advance(sessionStoreRetry)
			for range 3 {
				h.advance(testTimeouts().Probe)
			}
			if got := h.claim(); h.starts(c.Token) != 2 || got.Pending == nil || got.Pending.ID != "outbox:42" {
				t.Fatalf("starts = %d, want 2 with outbox:42 held: state %s, pending %+v (%v)", h.starts(c.Token), got.State, got.Pending, err)
			}
		})
	}
}

func TestAReadmittedTaskStartsWithoutThePriorRetroWakeAuthority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recovery bool
		replace  bool
		gone     bool
	}{
		{name: "a recovery without a session", recovery: true},
		{name: "a confirmed task of another role", replace: true},
		{name: "a task whose old session file disappeared", gone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := rootClaim()
			c.Generation = 2
			if !tc.recovery {
				c.Session, c.SessionFile = session, sessionFile
			}
			c.Start = StartWork{Generation: 1, ResumeSession: session,
				RetroWakeBinding: "4f5d8c1e-0000-4000-8000-000000000001"}
			h := newHarnessOf(t, c)
			role := claim.RoleArchitect
			if tc.replace {
				role = claim.RoleTester
				if err := h.m.EndIncompatibleTaskSession(h.ctx, h.claim(), EndsWithIssue, role, "the new task has another role"); err != nil {
					t.Fatal(err)
				}
				h.restart()
				if stored := h.claim(); stored.Session != "" || stored.Start.ResumeSession != "" {
					t.Fatalf("the retained wake still names %q after replacing session %q", stored.Start.ResumeSession, session)
				}
			}
			if tc.gone {
				h.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
			}
			var err error
			if tc.recovery {
				err = h.m.StartTaskProcessWithRecoveryNotice(h.ctx, role, "", false, EndsWithIssue,
					func(Claim) bool { return true }, func(context.Context, string) error { return nil }, nil)
			} else {
				err = h.m.StartTaskProcessInRole(h.ctx, role, "", false, EndsWithIssue, nil)
			}
			if err != nil {
				t.Fatalf("the new task refused to start: %v", err)
			}
			if tc.gone {
				h.wantCalls("Resume", 1)
			}
			spec := h.wantCalls("Spawn", 1)[0].Spec
			if spec.Role != role || spec.ResumeSession != "" || spec.ResumeSessionFile != "" {
				t.Fatalf("the new task started as role %s with session %q and file %q, want a fresh process of role %s",
					spec.Role, spec.ResumeSession, spec.ResumeSessionFile, role)
			}
		})
	}
}

func TestARetainedRetroRetryLeavesTheReadmittedTasksDelivery(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := rootClaim()
	h.token = c.Token
	h.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return true, nil }
	h.deps.RetroWakeHolds = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
	now := h.deps.Clock.Now()
	c.State, c.Generation, c.Session = StateLaunching, 2, session
	c.Start = StartWork{Generation: 1, ResumeSession: session,
		RetroWakeBinding: "4f5d8c1e-0000-4000-8000-000000000001", RetroCloseAt: now, RetroWakeCopyUntil: now.Add(time.Hour)}
	next := Delivery{ID: "outbox:42", Task: "Take the readmitted task.", Phase: phase.Implementing, Generation: 2, QueuedAt: now,
		TaskLaunch: &claim.TaskLaunch{Issue: c.Issue, Task: "acceptance:owner", Attempt: "new-attempt", Launch: 1}}
	if _, err := h.store.PutClaimAndDelivery(h.ctx, c, next); err != nil {
		t.Fatal(err)
	}
	h.start(h.store.load(c.Token))
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
		t.Fatalf("release the processless start = %t, %v", released, err)
	}
	if err := h.handle(RequestSpawn{Claim: c.Token, Unfinished: true, UnfinishedGeneration: &c.Generation}); err != nil && !errors.Is(err, ErrStartLeft) {
		t.Fatal(err)
	}
	h.restart()
	got := h.claim()
	if got.State != StateQueued || got.Session != c.Session || got.Pending == nil || got.Pending.ID != next.ID || h.m.BootRelaunchOwed() {
		t.Fatalf("after ending the old retry, claim is %s in session %q, delivery=%+v, boot retry owed=%t; want the readmitted task queued",
			got.State, got.Session, got.Pending, h.m.BootRelaunchOwed())
	}
	h.wantStarts(c.Token, 0)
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
			released.State, released.Generation, released.Start = StateLaunching, 1, startOfPhase
			released.Start.Obligation = tc.identity
			if _, err := h.store.PutClaim(h.ctx, released); err != nil {
				t.Fatal(err)
			}
			h.start(released)
			h.restart()
			if queued, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !queued {
				t.Fatalf("requeue the unfinished start: queued = %t, error = %v", queued, err)
			}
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
