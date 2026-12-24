package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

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

// A fresh session asked in the window after a refused claim write is done when asked: the agent is
// stopped, its session left behind, and the claim admitted and written launching with no process,
// all at once, so a restart would relaunch it. The new agent's launch is made at the window's end,
// once, when the machine makes claim writes again.
func TestAFreshSessionInTheWindowLaunchesAtItsEnd(t *testing.T) {
	t.Parallel()
	h, s := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	until := h.clock.Now().Add(testProbe)
	s.refuseCalls("PutClaim")
	c := h.claim()
	if err := h.m.EntryGiven(h.ctx, c.Role, c.GivenEntry+1); !errors.Is(err, s.err) {
		t.Fatalf("the write that opens the window answered %v, want the store's refusal", err)
	}
	h.settle(h.m)
	s.refuseWhere(nil)
	stops, starts := len(h.calls("Stop")), h.starts(testToken)

	if err := h.handle(RequestFreshSession{Claim: testToken, By: AskedByOperator}); err != nil {
		t.Fatalf("the fresh session inside the window answered %v, want it taken", err)
	}
	got, stored := h.claim(), h.store.load(testToken)
	if got.State != StateLaunching || got.Locator != nil || got.Session != "" || len(h.calls("Stop")) != stops+1 {
		t.Fatalf("after the fresh session inside the window the claim is %s with process %+v and session %q, %d stops; want it launching with no process and no session, its agent stopped once",
			got.State, got.Locator, got.Session, len(h.calls("Stop"))-stops)
	}
	if stored.State != StateLaunching || stored.Locator != nil || stored.Session != "" {
		t.Fatalf("after the fresh session inside the window the row is %s with process %+v and session %q; want it written launching with no process and no session",
			stored.State, stored.Locator, stored.Session)
	}
	h.advance(until.Sub(h.clock.Now()) - time.Second)
	if n := h.starts(testToken) - starts; n != 0 {
		t.Fatalf("%d processes started inside the window, want none", n)
	}
	h.advance(time.Second)
	if n := h.starts(testToken) - starts; n != 1 {
		t.Fatalf("at the window's end the fresh session started %d processes, want its one launch", n)
	}
	h.advance(testProbe)
	if n := h.starts(testToken) - starts; n != 1 {
		t.Fatalf("a probe interval after the window %d processes started, want the one launch alone", n)
	}
}
