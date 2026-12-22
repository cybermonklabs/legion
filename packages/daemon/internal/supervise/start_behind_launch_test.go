package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// parkedWork is the work of the workflow start whose launch these tests leave unfinished: the
// implementer's step of plan task a, at entry 1 of implementing in run 1.
var parkedWork = StartWork{Phase: phase.Implementing, Generation: 1, PlanTask: "a",
	Fence: StartFence{Role: claim.RoleImplementer, Entry: 1}}

// parkedTask is the task the start of parkedWork, outbox row 7, gave its claim.
var parkedTask = RequestDeliver{Claim: secondToken, ID: "outbox:7", Row: 7, Task: "Implement task a.",
	Phase: phase.Implementing, Generation: 1, Entry: 1, Role: claim.RoleImplementer, PlanTask: "a"}

// laterTask is the task of the start of plan task b at entry 2, outbox row 8, which supersedes
// parkedTask on any claim that records the start (Delivery.SupersededByPlanTask).
var laterTask = RequestDeliver{Claim: secondToken, ID: "outbox:8", Row: 8, Task: "Implement task b.",
	Phase: phase.Implementing, Generation: 1, Entry: 2, Role: claim.RoleImplementer, PlanTask: "b"}

// workWith is parkedWork changed by edit.
func workWith(edit func(*StartWork)) StartWork {
	w := parkedWork
	edit(&w)
	return w
}

// wantBehind fails unless StartedBy answered err for a start that waits behind the launch of
// row 7 (ErrStartBehindLaunch, a wait) and changed nothing of the claim m holds or the store holds:
// the start row recorded is 7, the task held is parkedTask, and the launch keeps its own origin and
// work.
func wantBehind(t *testing.T, h *harness, m *Machine, err error) {
	t.Helper()
	if !errors.Is(err, ErrStartBehindLaunch) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the start answered %v, want a wait behind the unfinished launch (%v)", err, ErrStartBehindLaunch)
	}
	for whose, c := range map[string]Claim{"the claim": h.claimOf(m), "the store": h.store.load(m.Claim().Token)} {
		if c.LastStartRow != 7 || c.LaunchFrom != WorkflowLaunch(7) || c.Start.PlanTask != "a" || c.Start.Fence.Entry != 1 {
			t.Fatalf("%s records start row %d and the launch %+v of %+v after the start that waits, want row 7 and row 7's own launch of task a at entry 1",
				whose, c.LastStartRow, c.LaunchFrom, c.Start)
		}
	}
	if p := h.claimOf(m).Pending; p == nil || p.ID != parkedTask.ID {
		t.Fatalf("the claim holds %+v after the start that waits, want %s still held", p, parkedTask.ID)
	}
}

// A workflow start that reaches a claim whose launch is another start's, unfinished over no
// process and judged at other work, waits before anything of it is recorded (StartedBy,
// startWaitsBehindLaunch): the launch gate judges that launch at its own work alone, so a refusal of
// it at its turn would end the claim's session and retire the task the later start had queued, and
// the later start would make no launch of its own. Recording the row first would let an end of the
// parked launch's work fence the later row with it (endsItsStart). Here the pacing parks the
// launch of row 7, task a at entry 1, and a second start, row 8, is recorded against the claim.
//
// It waits where its work differs in plan task, entry, role (one phase entry of two roles is two
// works) or run generation. It does not wait where it is the parked start's own row run again,
// another row of the same work (a fence that names no role is the claim's own role), a work-free
// start that brings a reported join worker back, or a start that owns no work; nor does any start
// over a parked launch whose stored start owns no work, which the claim's task keeps alive. A start
// that names an entry and no phase, as a root architect's does, owns no work either: the launch gate
// judges such a launch at no work of its own (admitTry), so it neither waits nor holds a start back.
//
// The negative control is startWaitsBehindLaunch answering false: every case that waits then
// records row 8 and installs task b over task a (releaseHeld), and fails wantBehind. The second is
// StartWork.ownsWork counting an entry alone as work: the two cases of an entry with no phase then
// wait, and fail.
func TestAStartOfOtherWorkWaitsBehindAnotherStartsUnfinishedLaunch(t *testing.T) {
	t.Parallel()
	taskB := workWith(func(w *StartWork) { w.PlanTask, w.Fence.Entry = "b", 2 })
	for _, tc := range []struct {
		name   string
		parked StartWork
		start  StartRow
		waits  bool
	}{
		{name: "a start of another plan task at a later entry waits",
			parked: parkedWork, start: StartRow{ID: 8, Work: taskB}, waits: true},
		{name: "a start of the same plan task at another entry waits",
			parked: parkedWork, start: StartRow{ID: 8, Work: workWith(func(w *StartWork) { w.Fence.Entry = 2 })}, waits: true},
		{name: "a start of the same entry for another role waits",
			parked: parkedWork, start: StartRow{ID: 8, Work: workWith(func(w *StartWork) { w.Fence.Role = claim.RoleTester })}, waits: true},
		{name: "a start of the same entry in another run waits",
			parked: parkedWork, start: StartRow{ID: 8, Work: workWith(func(w *StartWork) { w.Generation = 2 })}, waits: true},
		{name: "a run again of the parked start's own row does not wait",
			parked: parkedWork, start: StartRow{ID: 7, Work: taskB}},
		{name: "another row of the same work does not wait",
			parked: parkedWork, start: StartRow{ID: 8, Work: parkedWork}},
		{name: "another row of the same work naming no role, the claim's own, does not wait",
			parked: parkedWork, start: StartRow{ID: 8, Work: workWith(func(w *StartWork) { w.Fence.Role = "" })}},
		{name: "a work-free start that brings a reported join worker back does not wait",
			parked: parkedWork, start: StartRow{ID: 8, Work: workWith(func(w *StartWork) { w.PlanTask, w.Fence.Entry, w.Fence.ReportedJoin = "b", 2, true })}},
		{name: "a start that owns no work does not wait",
			parked: parkedWork, start: StartRow{ID: 8}},
		{name: "a start over a parked launch whose start owns no work does not wait",
			parked: StartWork{Generation: 1}, start: StartRow{ID: 8, Work: taskB}},
		{name: "a start that names an entry and no phase does not wait",
			parked: parkedWork, start: StartRow{ID: 8, Work: StartWork{Generation: 1, Fence: StartFence{Entry: 2}}}},
		{name: "a start over a parked launch whose start names an entry and no phase does not wait",
			parked: StartWork{Generation: 1, Fence: StartFence{Entry: 3}}, start: StartRow{ID: 8, Work: taskB}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := pacedHarness(t, wakeRate)
			second := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			if err := second.StartedBy(h.ctx, StartRow{ID: 7, Work: tc.parked}); err != nil {
				t.Fatalf("record start row 7: %v", err)
			}
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: tc.parked, From: WorkflowLaunch(7)})
			h.mustPostTo(second, parkedTask)
			if c := h.claimOf(second); c.State != StateLaunching || c.Locator != nil || c.LaunchFrom != WorkflowLaunch(7) ||
				c.Start.PlanTask != tc.parked.PlanTask || c.Pending == nil || c.Pending.ID != parkedTask.ID {
				t.Fatalf("setup: the claim is %s over %+v, launch %+v of %+v, holding %+v; want row 7's launch parked over no process holding %s",
					c.State, c.Locator, c.LaunchFrom, c.Start, c.Pending, parkedTask.ID)
			}
			h.wantStarts(secondToken, 0)

			// The start that waits gives its own task, which must not be installed; a start that does
			// not wait is asked to record its row alone.
			start := tc.start
			if tc.waits {
				later := laterTask
				start.Task = &later
			}
			err := second.StartedBy(h.ctx, start)
			if tc.waits {
				wantBehind(t, h, second, err)
				return
			}
			if err != nil {
				t.Fatalf("the start answered %v, want it recorded", err)
			}
			if got, want := h.store.load(secondToken).LastStartRow, max(int64(7), tc.start.ID); got != want {
				t.Fatalf("the store records start row %d, want %d", got, want)
			}
		})
	}
}

// A re-admission's start the claim has not taken takes over a launch held for the claim's failed
// launches (retryHeldLaunch), whatever work that launch was raised for, so it waits behind nothing
// (startWaitsBehindLaunch). A start of other work that carries no re-admission, or one the claim
// took already, waits behind the held launch as behind any other: a retry of a held launch
// leaves the hold as it stands, and that launch is still judged at its own work.
//
// The negative control is the re-admission's exception dropped from startWaitsBehindLaunch: the
// re-admission's start then waits, and the first case fails.
func TestAReadmissionsStartTakesOverAHeldLaunchAndOtherStartsWaitBehindIt(t *testing.T) {
	t.Parallel()
	readmitted := Readmission{Issue: "LEGION-209", Seq: 12}
	taskB := workWith(func(w *StartWork) { w.PlanTask, w.Fence.Entry = "b", 2 })
	for _, tc := range []struct {
		name        string
		took        bool
		readmission Readmission
		waits       bool
	}{
		{name: "a re-admission the claim has not taken does not wait", readmission: readmitted},
		{name: "a start that carries no re-admission waits", waits: true},
		{name: "a re-admission the claim took already waits", took: true, readmission: readmitted, waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := failedWithinTheHour(failureLimit)
			if tc.took {
				c.Readmissions = Readmissions{}.With(readmitted)
			}
			h := windowHarnessOf(t, c, true)
			h.must(RequestRetry{Claim: h.token, Start: parkedWork, From: WorkflowLaunch(7)})
			if held := h.m.View().WakeWaiting; held == nil || held.Kind != WakeLaunchHeld {
				t.Fatalf("setup: the claim's view names wake %+v, want its launch held for its failed launches", held)
			}
			if c := h.claim(); c.LaunchFrom != WorkflowLaunch(7) || c.Start.PlanTask != "a" || c.Locator != nil {
				t.Fatalf("setup: the held launch is %+v of %+v over %+v, want row 7's of task a over no process", c.LaunchFrom, c.Start, c.Locator)
			}
			if err := h.m.StartedBy(h.ctx, StartRow{ID: 7}); err != nil {
				t.Fatalf("setup: record start row 7: %v", err)
			}

			err := h.m.StartedBy(h.ctx, StartRow{ID: 8, Work: taskB, Readmission: tc.readmission})
			if tc.waits {
				if !errors.Is(err, ErrStartBehindLaunch) {
					t.Fatalf("the start answered %v, want a wait behind the held launch (%v)", err, ErrStartBehindLaunch)
				}
				if got := h.store.load(h.token).LastStartRow; got != 7 {
					t.Fatalf("the store records start row %d after the start that waits, want 7", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("the re-admission's start answered %v, want it recorded", err)
			}
			if got := h.store.load(h.token).LastStartRow; got != 8 {
				t.Fatalf("the store records start row %d after the re-admission's start, want 8", got)
			}
		})
	}
}

// A start's launch whose work the issue left while the pacing parked it ends with no process
// started (startLeft). The agent the start's admission recorded as its session's goes with its
// work where the claim holds no session: the launch began none, so a later start of another step's
// agent would otherwise find the claim recorded as that agent's and wait for a start that never
// comes (internal/daemon's startOnAnotherAgentsSession). A claim that holds a session keeps its
// agent: that session is real, and the next start of its agent resumes it.
//
// The negative control is startLeft leaving the agent: the claim that holds no session then records
// the refused start's agent, and the first case fails.
func TestAParkedStartWhoseWorkLeftTakesBackTheAgentOfASessionItNeverBegan(t *testing.T) {
	t.Parallel()
	const agent plan.AgentID = "step:1:b"
	for _, tc := range []struct {
		name   string
		queued func() Claim
		want   plan.AgentID
	}{
		{name: "a claim that holds no session records no agent", queued: func() Claim {
			return wakeClaim(secondToken, StateQueued)
		}},
		{name: "the control: a claim that holds its agent's session keeps that agent", queued: func() Claim {
			c := endedClaim(secondToken)
			c.SessionAgent = agent
			return c
		}, want: agent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holds := true
			h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
			queued := tc.queued()
			second := h.machineFor(queued)
			h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
			start := parkedWork
			start.Agent = agent
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: start, From: WorkflowLaunch(7)})
			if c := h.claimOf(second); c.State != StateLaunching || c.Locator != nil || c.SessionAgent != agent {
				t.Fatalf("setup: the claim is %s over %+v recording agent %q, want parked over no process recording %s",
					c.State, c.Locator, c.SessionAgent, agent)
			}
			h.wantStarts(secondToken, 0)

			holds = false
			h.clock.Advance(wakeInterval + wakePart)
			h.settle(second)
			h.wantStarts(secondToken, 0)
			for whose, c := range map[string]Claim{"the claim": h.claimOf(second), "the store": h.store.load(secondToken)} {
				if c.State != StateQueued || c.Session != queued.Session || c.SessionAgent != tc.want {
					t.Fatalf("%s is %s in session %q recording agent %q after the refused launch, want queued in session %q recording %q",
						whose, c.State, c.Session, c.SessionAgent, queued.Session, tc.want)
				}
			}
		})
	}
}
