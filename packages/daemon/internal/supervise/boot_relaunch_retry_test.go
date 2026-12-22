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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
