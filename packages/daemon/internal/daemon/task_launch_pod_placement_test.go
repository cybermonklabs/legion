package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A plan asks for a task in a pod of its own only where the runtime gives one. A runtime that runs the
// tasks of an issue in the issue's pod refuses that launch and tells the architect why; it does not start
// the task in the issue's shared working copy, also when the role runs the agent program.
func TestAPodPlacementTheRuntimeCannotGiveIsRefusedToTheArchitect(t *testing.T) {
	t.Parallel()
	const attempt = "00000000-0000-4000-8000-000000000001"
	for _, tc := range []struct {
		name         string
		workspace    string
		agentProgram bool
	}{
		{name: "a pod placement", workspace: "pod"},
		{name: "a pod placement whose role runs the agent program", workspace: "pod", agentProgram: true},
		{name: "control: a shared placement starts in the issue's pod", workspace: "issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Limits.LaunchFailures = 1
			stateDir := t.TempDir()
			composer, err := prompts.NewFor(stateDir, prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: tc.agentProgram})
			if err != nil {
				t.Fatal(err)
			}
			factory := specs{stateDir: stateDir, project: r.project, runtimeName: "kubernetes", prompts: composer,
				repository: func(context.Context, string) (launchRepository, error) {
					return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
				}}
			programRole := func(claim.Role) bool { return false }
			if tc.agentProgram {
				programRole = func(role claim.Role) bool { return role == claim.RoleImplementer }
				factory.commandPrompts, factory.agentRole, factory.appOwners = composer, programRole, noAppOwners
				factory.backendFor = func(claim.Role) runtime.Backend { return runtime.BackendClaude }
			}
			r.sup.deps.Specs = factory
			w := &workflowRuntime{bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(),
				dispatch: placementDispatch{workspace: tc.workspace}, dispatchProject: "LEGION", projectID: r.project,
				outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger(), agentProgramOf: agentPrograms(programRole, onClaudeCode)}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "probe", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
				t.Fatal(err)
			}
			definition := dispatch.WorkflowTask{ID: "probe", Role: "implementer"}
			if tc.workspace != "issue" {
				definition.Workspace = &tc.workspace
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: "probe", TeamRun: take.TeamRun, Current: true, Definition: definition}}}
			slot := dispatch.WorkflowTaskSlot{Key: "probe", TeamRun: take.TeamRun, Attempt: attempt, LaunchReady: true, ReadinessRevision: 6}

			launchErr := w.launchSelectedTask(ctx, snapshot, slot)
			spawned := r.rt.CallsOf("Spawn")
			if tc.workspace == "issue" {
				if launchErr != nil || len(spawned) != 1 {
					t.Fatalf("the shared task started %d processes, error %v; want one", len(spawned), launchErr)
				}
				return
			}
			if len(spawned) != 0 {
				spec := spawned[0].Spec
				t.Fatalf("the pod task started %d processes (launch error %v), the first with agent program %q, its own worktree %v and its own pod %q;"+
					" want none, since this runtime gives no task a pod of its own",
					len(spawned), launchErr, spec.AgentProgram, spec.TaskWorktree, spec.TaskPodUID)
			}
			launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "probe", attempt)
			if err != nil || !found {
				t.Fatalf("read the refused launch: found %t, %v", found, err)
			}
			failed, found, err := st.ReadClaim(ctx, launch.Claim)
			if err != nil || !found || failed.State != supervise.StateExhausted || failed.FailureCause != supervise.CauseLaunchRefused ||
				!strings.Contains(failed.Failure, "pod") {
				t.Fatalf("the refused launch left claim %+v (found %t, %v), launch error %v; want it exhausted as launch_refused naming the pod",
					failed, found, err, launchErr)
			}

			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatalf("observe the refused launch: %v", err)
			}
			var payload []byte
			if err := st.Pool().QueryRow(ctx, `select min(payload::text) from outbox
				where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'
				having count(*) = 1`, custodyTestIssue).Scan(&payload); err != nil {
				t.Fatalf("expected one failed-launch notice for the architect: %v", err)
			}
			var notice record.Notice
			if err := json.Unmarshal(payload, &notice); err != nil {
				t.Fatal(err)
			}
			if notice.Role != claim.RoleImplementer || notice.Reason != "Task probe, attempt "+attempt+", launch 1." || notice.Failure == nil ||
				notice.Failure.Cause != string(supervise.CauseLaunchRefused) || !strings.Contains(notice.Failure.Detail, "pod") {
				t.Fatalf("the architect's notice is %+v with failure %+v, want launch 1 of task probe refused for its pod", notice, notice.Failure)
			}
			if spawned := r.rt.CallsOf("Spawn"); len(spawned) != 0 {
				t.Fatalf("the observation started %d processes, want none", len(spawned))
			}
		})
	}
}

// placementDispatch confirms each launch in the workspace the plan asks for, and saves its task text.
type placementDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	workspace string
}

func (placementDispatch) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (d placementDispatch) ConfirmTaskLaunch(_ context.Context, issue, _ string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	place := issue
	if d.workspace != "issue" {
		place += "/probe"
	}
	confirmed := report.Confirmation{Placement: &report.Placement{Workspace: d.workspace, PlaceKey: place, Repository: binding.Repository}}
	if binding.TaskText != nil {
		saved := time.Now().UTC()
		confirmed.TaskText = &report.SavedTaskText{Text: binding.TaskText.Text, BoundAt: &saved}
	}
	return confirmed, nil
}
