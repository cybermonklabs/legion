package daemon

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	taskLeftKey     = "build"
	taskLeftAttempt = "9c1e4f27-58d3-4a6b-8e02-b7d4a3c6f190"
	taskLeftRepo    = "acme/widgets"
)

// taskLeftDispatch is Dispatch's task side for one task of leftRoot: it grants the task and confirms its
// launch in the issue's own workspace.
type taskLeftDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	mu        sync.Mutex
	team      string
	placement report.Placement
}

func (d *taskLeftDispatch) TakeTask(_ context.Context, issue, task string, input dispatch.TaskTake) (dispatch.TaskGrant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != leftRoot || task != taskLeftKey || input.TeamRun == "" || input.RequestID == "" {
		return dispatch.TaskGrant{}, fmt.Errorf("unexpected task take: issue=%s task=%s input=%+v", issue, task, input)
	}
	d.team = input.TeamRun
	return dispatch.TaskGrant{Task: task, Attempt: taskLeftAttempt, TeamRun: d.team}, nil
}

func (d *taskLeftDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != leftRoot || attempt != taskLeftAttempt || number != 1 || binding.TeamRun != d.team || binding.BindingID == "" {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of launch %d: binding=%+v", number, binding)
	}
	placement := d.placement
	return report.Confirmation{Placement: &placement}, nil
}

// taskLeftSpecs names the task placement's repository as the repository of the process it starts, as
// the daemon's launch spec does.
type taskLeftSpecs struct {
	supervise.Specs
	repository ghrepo.Repository
}

func (s taskLeftSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.Specs.SpawnSpec(ctx, c)
	spec.Repository = s.repository
	return spec, err
}

// taskLeftWorker gives the implementer of leftRoot its work as the daemon's task workflow does: the daemon
// takes the task in Dispatch, admits the implementer's claim for the task's first launch and starts its
// process, and once the worker is ready on session it delivers the task through that launch. The worker
// then takes a turn on it.
func (r *leftRig) taskLeftWorker(session string) claim.Token {
	r.t.Helper()
	r.implementingRecord()
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = r.st.HasTaskClaim, r.st.TaskProcessHeld
	r.sup.deps.Specs = taskLeftSpecs{Specs: r.sup.deps.Specs, repository: ghrepo.MustParse(taskLeftRepo)}
	client := &taskLeftDispatch{placement: report.Placement{Workspace: "issue", PlaceKey: leftRoot, Repository: taskLeftRepo}}
	w := &workflowRuntime{pool: r.pool, records: r.records, bootStore: r.st, dispatch: client, dispatchProject: "LEGION",
		projectID: "legion", outbox: r.runner, log: quietLogger()}
	snapshot := dispatch.WorkflowSnapshot{Issue: leftRoot, Project: "LEGION", Open: true}
	reconcile := func(stage string, slot dispatch.WorkflowTaskSlot) {
		r.t.Helper()
		if err := w.launchSelectedTask(r.ctx, snapshot, slot); err != nil {
			r.t.Fatalf("%s: %v", stage, err)
		}
		r.settle()
	}
	token := r.token(leftRoot, claim.RoleImplementer)
	reconcile("take the implementer's task in Dispatch", dispatch.WorkflowTaskSlot{Key: taskLeftKey, Ready: true, ReadinessRevision: 1})
	team, err := r.st.TaskTeamRun(r.ctx, leftRoot)
	if err != nil || team == "" || team != client.team {
		r.t.Fatalf("the team run of %s's task custody = %q (%v), want the run Dispatch granted, %q", leftRoot, team, err, client.team)
	}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: taskLeftAttempt, TaskKey: taskLeftKey, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: taskLeftKey, Role: string(claim.RoleImplementer), Agent: string(claim.RoleImplementer),
			Repository: taskLeftRepo}}}
	slot := dispatch.WorkflowTaskSlot{Key: taskLeftKey, TeamRun: team, Attempt: taskLeftAttempt, LaunchReady: true, ReadinessRevision: 2}
	reconcile("start the implementer's first launch", slot)
	launch, found, err := r.st.LatestTaskLaunch(r.ctx, leftRoot, taskLeftKey, taskLeftAttempt)
	if err != nil || !found || launch.Launch != 1 || launch.Claim != token || launch.ProcessGeneration == 0 {
		r.t.Fatalf("the implementer's task launch = %+v (found %t, %v), want launch 1 of %s bound to a process", launch, found, err, token)
	}
	if held, err := r.st.HasTaskClaim(r.ctx, token); err != nil || !held {
		r.t.Fatalf("the store holds %s as a task claim: %t (%v), want the claim a task launch holds", token, held, err)
	}
	r.bringUp(token, session)
	placement := client.placement
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement}}
	reconcile("deliver the implementer's task through its launch", slot)
	if got := r.machine(token).Claim(); got.Pending == nil || got.Pending.TaskLaunch == nil || *got.Pending.TaskLaunch != launch.TaskLaunch {
		r.t.Fatalf("%s ready on %s is %s and holds %+v, want the task of its launch %+v", token, session, got.State, got.Pending, launch.TaskLaunch)
	}
	r.takeTask(token)
	return token
}

// A worker the task workflow launched that leaves its session behind for a fresh one has the left
// session's Dispatch claim released, as any other claim does: a claim left held keeps its issue from
// every team (spec R30, R72). The release still leaves a claim a person took.
func TestATaskWorkersLeftSessionHasItsDispatchClaimReleased(t *testing.T) {
	t.Parallel()
	leave := func(r *leftRig, session string) {
		r.t.Helper()
		token := r.taskLeftWorker(session)
		r.dispatch.takes(leftRoot, session)
		r.controllerFreshSession(leftRoot, claim.RoleImplementer)
		r.wantLeftBehind(token, session)
		if r.queuedFor(session) == nil {
			r.t.Fatalf("the task worker's fresh session queued no claim release naming %s; queued %+v", session, r.queuedReleases())
		}
		r.dispatch.ends(session)
	}

	t.Run("the left session's claim is released", func(t *testing.T) {
		t.Parallel()
		r := newLeftRig(t)
		leave(r, "ses-task-left")
		r.releases()
		r.wantReleasedBy(leftRoot, "session:ses-task-left", "ses-task-left")
		if r.queuedFor("ses-task-left") != nil {
			t.Fatalf("the release of ses-task-left is still queued after it took the claim, want it ended")
		}
	})

	t.Run("a person's claim stays", func(t *testing.T) {
		t.Parallel()
		r := newLeftRig(t)
		leave(r, "ses-task-held")
		r.dispatch.forces(leftRoot, "alice")
		r.dispatch.forbid()
		r.releases()
		if got := r.dispatch.holder(leftRoot); got != "user:alice" {
			t.Fatalf("Dispatch shows %s claimed by %q after the left session's release ran, want alice's claim kept", leftRoot, got)
		}
		if r.queuedFor("ses-task-held") != nil {
			t.Fatalf("the release of ses-task-held is still queued after its run, want it ended")
		}
	})
}
