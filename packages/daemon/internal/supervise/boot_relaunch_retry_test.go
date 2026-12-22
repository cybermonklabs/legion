package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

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
