package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A task worker runs launch 1 of its task with the task delivered. Then either an operator stops
// it the way `legion claims stop` does (RequestStop by the operator, asked), or, in the control, its
// process dies on its own. The next task roster pass (launchSelectedTask, which the boot's first
// roster pass and a pause's resume both run) reconciles the task, with Dispatch answering the
// retirement of launch 1 with no receipt (nativeStopRosterDispatch.RetireReportLaunch).
func TestNativeStopTheTaskRosterPassStartsNoNativelyStoppedTaskWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stop  bool
		retry bool
	}{
		{name: "the operator's native stop", stop: true},
		{name: "lift: the native stop lifted as a new attempt lifts it (Machine.LiftStop), then a roster pass", stop: true, retry: true},
		{name: "control: the worker's process died on its own", stop: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			clock := &heldClock{}
			r.rt.Now = clock.Now
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = &secondDeathSpecs{Specs: specs{project: r.project, stateDir: t.TempDir(), prompts: composer}}

			workspace := "worktree"
			placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
				Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
			client := &nativeStopRosterDispatch{secondDeathDispatch: &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
				outbox: &outbox{supervisor: r.sup}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
			slot := dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5}
			reconcile := func(stage string) {
				t.Helper()
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatalf("%s: %v", stage, err)
				}
			}
			latest := func() store.SavedTaskLaunch {
				t.Helper()
				l, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
				if err != nil || !found {
					t.Fatalf("read the task's latest launch: found=%t err=%v", found, err)
				}
				return l
			}
			starts := func() int {
				return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
			}

			reconcile("take the selected task")
			team, err := st.TaskTeamRun(ctx, custodyTestIssue)
			if err != nil || team == "" || team != client.team {
				t.Fatalf("selected task team = %q, Dispatch team = %q, err = %v", team, client.team, err)
			}
			snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: team, Current: true,
				Definition: dispatch.WorkflowTask{ID: secondDeathTask, Role: "implementer", Workspace: &workspace,
					Repository: secondDeathRepo, PullRequest: secondDeathPull}}}
			slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}

			reconcile("start the first confirmed process")
			first := latest()
			if first.Launch != 1 || first.ProcessGeneration == 0 || first.ProcessLocator == nil || starts() != 1 {
				t.Fatalf("first launch=%+v starts=%d, want one bound process", first, starts())
			}
			m, unpin, found, err := r.sup.MachineOf(ctx, first.Claim)
			if err != nil || !found {
				t.Fatalf("load the first launch's machine: found=%t err=%v", found, err)
			}
			defer unpin()
			persisted := func() supervise.Claim {
				t.Helper()
				c, found, err := st.ReadClaim(ctx, first.Claim)
				if err != nil || !found {
					t.Fatalf("read the durable claim: found=%t err=%v", found, err)
				}
				return c
			}
			r.conns.Register(first.Claim, fake.NewConn())
			r.sayReady(first.Claim, m)
			snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement}}
			reconcile("bind and deliver the first process's ordinary native task")
			m.Wait()
			active := persisted().Pending
			if active == nil || active.TaskLaunch == nil || *active.TaskLaunch != first.TaskLaunch || active.ID != first.BindingID || active.Relaunch() {
				t.Fatalf("first process pending=%+v, want its bound native task", active)
			}

			clock.advance(time.Second)
			if tc.stop {
				if err := m.Handle(ctx, supervise.RequestStop{Claim: first.Claim, By: supervise.AskedByOperator, Asked: true}); err != nil {
					t.Fatalf("the operator's stop of %s: %v", first.Claim, err)
				}
				c := persisted()
				if c.State != supervise.StateQueued || c.Locator != nil || c.ProjectReleaseStopped || !c.EndKeptTask ||
					c.Pending == nil || c.Pending.ID != active.ID {
					t.Fatalf("the premise: after the native stop the worker is %s, process %+v, release-stopped %t, kept task %t, pending %+v; "+
						"want it queued, no process, not release-stopped, its task %s kept", c.State, c.Locator, c.ProjectReleaseStopped,
						c.EndKeptTask, c.Pending, active.ID)
				}
			} else {
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *first.ProcessLocator,
					Kind: runtime.Gone, At: clock.Now()}}); err != nil {
					t.Fatalf("observe the first process gone: %v", err)
				}
				if c := persisted(); c.State != supervise.StateQueued || c.ProcessEndedAt().IsZero() {
					t.Fatalf("the premise: after its process died the worker is %s with end %+v, want it queued with the observed end",
						c.State, c.ProcessEnded)
				}
			}
			startsBefore := starts()

			passErr := w.launchSelectedTask(ctx, snapshot, slot)
			after := latest()
			c := persisted()
			t.Logf("%s: the roster pass returned %v; latest launch %d (ended %v, generation %d); retired %v; starts %d -> %d; claim %s, pending %+v",
				tc.name, passErr, after.Launch, after.EndedAt, after.ProcessGeneration, client.retired, startsBefore, starts(), c.State, c.Pending)

			if !tc.stop {
				if passErr != nil || after.Launch != 2 || after.ProcessLocator == nil || starts() != startsBefore+1 || !slices.Equal(client.retired, []uint64{1}) {
					t.Fatalf("control: after the death the roster pass returned %v, latest launch %d, starts %d -> %d, retired %v; "+
						"want launch 1 retired and launch 2 started: the check cannot see a relaunch", passErr, after.Launch, startsBefore, starts(), client.retired)
				}
				return
			}
			if after.Launch != 1 || starts() != startsBefore || c.State != supervise.StateQueued {
				t.Fatalf("after the native stop the roster pass reserved launch %d and made %d runtime launches (retired %v, pass error %v); the claim is %s; "+
					"want no launch 2 reserved, no runtime launch and the claim left queued: a native stop is not undone by the task roster pass",
					after.Launch, starts()-startsBefore, client.retired, passErr, c.State)
			}
			if !tc.retry {
				return
			}
			// The lift a new task attempt makes (Machine.LiftStop, which runSelectedTask calls at the attempt's first
			// launch). An asked retry of a task worker goes through admission, which this rig does not stand up.
			if err := m.LiftStop(ctx); err != nil {
				t.Fatalf("lift the stop of %s: %v", first.Claim, err)
			}
			if c := persisted(); c.StopHolds() {
				t.Fatalf("after the lift the claim's stop still holds (stopped row %d, last start row %d), want it lifted",
					c.StoppedStartRow, c.LastStartRow)
			}
			liftErr := w.launchSelectedTask(ctx, snapshot, slot)
			m.Wait()
			lifted := latest()
			t.Logf("%s: after the lift and a roster pass (error %v): latest launch %d, starts %d -> %d, claim %s",
				tc.name, liftErr, lifted.Launch, startsBefore, starts(), persisted().State)
			if liftErr != nil || lifted.Launch != 2 || starts() != startsBefore+1 {
				t.Fatalf("after the lift and a roster pass (error %v) the latest launch is %d and the worker made %d runtime launches, "+
					"want launch 2 and exactly one launch: a lifted stop lets the roster start the worker once", liftErr, lifted.Launch, starts()-startsBefore)
			}
		})
	}
}

// nativeStopRosterDispatch is secondDeathDispatch with a retirement that answers every launch with
// no receipt and checks no claim-side process end, so the roster pass, not this fake, decides what
// follows the retirement.
type nativeStopRosterDispatch struct {
	*secondDeathDispatch
}

func (d *nativeStopRosterDispatch) RetireReportLaunch(_ context.Context, _, _ string, number uint64) (report.Retirement, error) {
	d.retired = append(d.retired, number)
	return report.Retirement{}, nil
}
