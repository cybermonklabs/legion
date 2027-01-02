package supervise

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRetiringAStoppedPhasesTaskLeavesNothingOfItToSend(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	h := newHarnessOf(t, restored)
	h.start(restored)

	for _, other := range []struct {
		name       string
		phase      phase.Phase
		generation uint64
		entry      int64
	}{
		{name: "another phase", phase: phase.Reviewing, generation: restored.Generation, entry: 3},
		{name: "another run", phase: phase.Implementing, generation: restored.Generation + 1, entry: 3},
		{name: "a later entry than the stop names", phase: phase.Implementing, generation: restored.Generation, entry: 2},
	} {
	}

	h.conns.Register(testToken, h.conn)
	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})

}

func TestAHeldTaskEndsTheHoldItTookThoughATakeBackTookItBack(t *testing.T) {
	restored := fixture(StateReady)
	h := newHarnessOf(t, restored)
	var held, ended []string
	h.start(restored)
	h.conns.Register(testToken, h.conn)
	h.must(RequestReady{Claim: testToken, Generation: restored.Generation, Session: session})
	if len(held) == 0 {
		t.Fatal("the ready claim's task was never asked whether it waits for its pod")
	}

	h.m.mu.Lock()
	h.m.mu.Unlock()
	if len(ended) != 1 || !slices.Contains(held, ended[0]) {
		t.Fatalf("the retirement ended the holds %q, want one, of a source the task was held under (%q)", ended, held)
	}
}

func TestRetiringAStoppedPhasesTaskHoldsToTheBusyLateAndRelaunchRules(t *testing.T) {
	t.Parallel()
	const run, stoppedEntry = 5, 3
	retire := func(h *harness) {
		h.t.Helper()
	}

	t.Run("a task on its way waits for its send", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

		retire(h)
	})

	t.Run("an acknowledged prompt whose turn has not started", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)

		retire(h)

		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.must(StreamTurnEnd{Claim: testToken})
	})

	t.Run("a task a busy answer holds", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.conn.SetStreaming(true)
		h.conn.FailPrompt(busyRefusal())
		h.wantState(StateWorking)

		retire(h)
		h.wantState(StateWorking)
		h.must(StreamTurnStart{Claim: testToken})
		h.conn.FailPrompt(nil)
		h.conn.SetStreaming(false)
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
	})

	t.Run("a relaunch's record that still tells", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: testToken})
		h.reportActivity("subagent")
		h.observe(runtime.Gone)
		h.wantState(StateLaunching)
		h.connect()
		h.register()
		h.conns.Remove(testToken)
		h.ready()
		ended := h.claim().EndedWork
		if !ended.Tells() || !ended.TaskTurn {
			t.Fatalf("the death recorded %+v, want an untold record of the task's turn", ended)
		}

		retire(h)

		h.connect()
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})

	})
}

func waitingParentClaim(role claim.Role) Claim {
	c := queuedClaim()
	c.Token, c.Role = claim.Token("legion-legion-legion-209-"+string(role)), role
	return c
}

func childrenWaitHarness(t *testing.T, c Claim, waits, stands *atomic.Bool, paced bool) *harness {
	t.Helper()
	h := newBareHarness(t)
	if paced {
		h.pace = pacedDeps(wakeRate)
		h.pace(&h.deps)
	}
	h.deps.WaitsOnChildren = func(context.Context, Claim) (bool, error) { return waits.Load(), nil }
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func TestTheEndOfAProcessQueuesAClaimItsIssuesWaitStopped(t *testing.T) {
	t.Parallel()
	ends := []struct {
		name    string
		paced   bool
		decided func(t *testing.T, h *harness)
		end     func(h *harness)
	}{
		{name: "a death", end: func(h *harness) { h.observe(runtime.Gone) }},
		{name: "an end from outside the pod", end: func(h *harness) { h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs) }},
		{name: "a displacement", end: func(h *harness) { h.observeDisplaced(runtime.Gone) }},
		{name: "the boot's replay of a death decided before the wait", paced: true,
			decided: func(t *testing.T, h *harness) {
				queueAhead(h, 1)
				h.observe(runtime.Gone)
				h.wantWaitingWake(WakeLaunch)
				h.restart()
				if c := h.claim(); !c.DeathCharged || c.Locator == nil {
					t.Fatalf("the restored claim reads deathCharged %v over the process %+v, want the death decided over its process", c.DeathCharged, c.Locator)
				}
			},
			end: func(h *harness) { h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation}) }},
		{name: "the wake's turn of a death's relaunch parked before the wait", paced: true,
			decided: func(t *testing.T, h *harness) {
				queueAhead(h, 1)
				h.observe(runtime.Gone)
				h.wantWaitingWake(WakeLaunch)
			},
			end: func(h *harness) { h.advanceToTurn(h.m) }},
		{name: "the wake's turn of an end from outside the pod parked before the wait", paced: true,
			decided: func(t *testing.T, h *harness) {
				queueAhead(h, 1)
				h.observePodEnd(runtime.Gone, runtime.PodEndNotOurs)
				if h.m.View().WakeWaiting == nil {
					t.Fatal("the end from outside the pod parked no relaunch behind the wake ahead of it")
				}
			},
			end: func(h *harness) { h.advanceToTurn(h.m) }},
		{name: "the wake's turn of a displacement parked before the wait", paced: true,
			decided: func(t *testing.T, h *harness) {
				queueAhead(h, 1)
				h.observeDisplaced(runtime.Gone)
				if h.m.View().WakeWaiting == nil {
					t.Fatal("the displacement parked no replacement behind the wake ahead of it")
				}
			},
			end: func(h *harness) { h.advanceToTurn(h.m) }},
	}
	for _, end := range ends {
		for _, tc := range []struct {
			name          string
			role          claim.Role
			waiting       bool
			working, left bool
			ended         bool
			work          phase.Phase
		}{
			{name: "a waiting issue's architect", role: claim.RoleArchitect, waiting: true},
			{name: "a waiting issue's implementer", role: claim.RoleImplementer, waiting: true, ended: true, work: phase.Implementing},
			{name: "a waiting issue's planner", role: claim.RolePlanner, waiting: true, ended: true, work: phase.Planning},
			{name: "the architect of an issue that does not wait", role: claim.RoleArchitect},
			{name: "the implementer of an issue that does not wait", role: claim.RoleImplementer},
			{name: "the planner of an issue that does not wait", role: claim.RolePlanner},
			{name: "a waiting issue's implementer in a turn on work its issue left", role: claim.RoleImplementer,
				waiting: true, working: true, left: true, ended: true, work: phase.Implementing},
			{name: "the control: a waiting issue's implementer in a turn on work its issue still holds", role: claim.RoleImplementer,
				waiting: true, working: true},
		} {
			t.Run(end.name+"/"+tc.name, func(t *testing.T) {
				var waits, stands atomic.Bool
				stands.Store(true)
				h := childrenWaitHarness(t, waitingParentClaim(tc.role), &waits, &stands, end.paced)
				if tc.working {
					h.reach(StateReady)
					h.must(StreamTurnStart{Claim: h.token})
					h.wantState(StateWorking)
				} else {
					h.reach(StateIdle)
				}
				if end.decided != nil {
					end.decided(t, h)
				}
				waits.Store(tc.waiting)
				stands.Store(!tc.left)
				starts, budgets := h.starts(h.token), h.budgets()

				end.end(h)

				if !tc.ended {
					h.wantStarts(h.token, starts+1)
					h.wantState(StateLaunching)
					return
				}
				h.wantStarts(h.token, starts)
				c := h.claim()
				if c.State != StateQueued || c.Session != session || c.Locator != nil {
					t.Fatalf("the claim after the end is %s over the session %q, recording the process %+v; want it queued, its session %q kept and no process recorded",
						c.State, c.Session, c.Locator, session)
				}
				if c.Budgets != budgets || c.DeathCharged {
					t.Fatalf("the claim's budgets after the end are %+v and deathCharged %v, want %+v and false: the end charges and decides nothing",
						c.Budgets, c.DeathCharged, budgets)
				}
				if stored := h.store.load(h.token); stored.State != StateQueued || stored.Session != session || stored.Budgets != budgets || stored.DeathCharged {
					t.Fatalf("the stored claim is %s over the session %q with budgets %+v and deathCharged %v, want it queued over %q with %+v and false",
						stored.State, stored.Session, stored.Budgets, stored.DeathCharged, session, budgets)
				}
				if w := h.m.View().WakeWaiting; w != nil {
					t.Fatalf("the machine's waiting wake after the end is %+v, want none: nothing relaunches the queued claim", w)
				}

				h.must(RequestStop{Claim: h.token, By: AskedByOperator, Asked: true})
				if c := h.claim(); c.State != StateQueued || c.Session != session {
					t.Fatalf("after the operator's stop the claim is %s over the session %q, want it queued over %q", c.State, c.Session, session)
				}
				h.wantStarts(h.token, starts)

				waits.Store(false)
				stands.Store(true)
				h.must(RequestRetry{Claim: h.token, Start: StartWork{Phase: tc.work, Generation: 1}})
				if end.paced && h.m.View().WakeWaiting != nil {
					h.advanceToTurn(h.m)
				}
				h.wantStarts(h.token, starts+1)
				var resumes []fake.Call
				for _, call := range h.calls("Resume") {
					if call.Spec.Claim == h.token {
						resumes = append(resumes, call)
					}
				}
				if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != sessionFile {
					t.Fatalf("the claim's Resume calls after the next start are %+v, want one resuming its kept session file %q", resumes, sessionFile)
				}

				h.must(RequestStop{Claim: h.token, By: AskedByOperator, Asked: true})
				if stored := h.store.load(h.token); stored.State != StateQueued || stored.Session != session {
					t.Fatalf("the stored claim after the stop of its relaunch is %s over the session %q, want it queued over %q",
						stored.State, stored.Session, session)
				}
			})
		}
	}
}
