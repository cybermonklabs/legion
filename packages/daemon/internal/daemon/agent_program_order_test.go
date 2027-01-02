package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTheDaemonsBuiltinImplementerSpecMakesAValidAgentOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	composer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.Specs = specs{stateDir: t.TempDir(), project: rig.project, prompts: composer, commandPrompts: composer,
		appOwners: noAppOwners, agentRole: func(role claim.Role) bool { return role == claim.RoleImplementer },
		backendFor: func(claim.Role) runtime.Backend { return runtime.BackendClaude },
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		}}
	token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	_, err = st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	startCtx := withTaskLaunch(ctx, taskLaunchSpec{Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"},
		Placement: report.Placement{Repository: "acme/widgets"}})
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: token, Project: rig.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(startCtx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	calls := rig.rt.CallsOf("Spawn")
	if len(calls) != 1 {
		t.Fatalf("the daemon made %d spawn calls, want one", len(calls))
	}
	spec := calls[0].Spec
	if spec.AgentProgram != shimwire.AgentProgramClaudeCode || spec.RoleType != "" {
		t.Fatalf("the built-in implementer's actual spec = %+v, want the agent program and the unfilled Dispatch role type", spec)
	}
	cluster := newIssueSandboxAPI()
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return true },
		&endRecorder{}, time.Now, quietLogger())
	opts := issueSandboxOptions(t, st, quietLogger())
	opts.AgentRuns = runs
	pods, err := sandbox.New(ctx, sandboxRESTConfig(cluster.serve(t)), opts)
	if err != nil {
		t.Fatal(err)
	}
	starts := make(chan shimwire.LauncherStart, 1)
	peerErrors := make(chan error, 1)
	cluster.onPodReady = func(pod, uid string, roles map[string]string) {
		if key := roles[string(claim.RoleImplementer)]; key != "" {
			go func() { peerErrors <- readImplementerOrder(ctx, pods, pod, uid, key, starts) }()
		}
	}
	cluster.run(t)
	if _, err := pods.Spawn(startCtx, spec); err != nil {
		select {
		case peerErr := <-peerErrors:
			t.Fatalf("the generated spec's sandbox launch: %v; launcher: %v", err, peerErr)
		default:
			t.Fatal(err)
		}
	}
	start := testwait.Receive(t, "the daemon's built-in implementer order", starts)
	if err := start.Validate(); err != nil {
		t.Fatalf("the generated spec's order was refused: %v", err)
	}
	if start.Agent == nil || start.Agent.RoleType != "implementer" {
		t.Fatalf("the generated spec's agent order = %+v, want implementer", start.Agent)
	}
	cluster.requireServed(t)
}

func TestSandboxTaskRecoversAfterDaemonDiesBetweenBindingAndStart(t *testing.T) {
	if os.Getenv("LEGION_TEST_SANDBOX_CHILD") == "1" {
		_, _ = bufio.NewReader(os.Stdin).ReadByte()
		return
	}
	t.Parallel()
	for _, answer := range []string{"absent", "alive", "replaced_launcher", "issued_child", "issued_exit", "queued_exit", "queued_exit_pod_gone", "queued_exit_scope_draining", "uncertain", "replaced", "legacy_absent", "legacy_unread", "legacy_live_pod", "terminated_container", "stale_container_termination", "other_container_terminated", "shared_pid_container_terminated", "terminal_pod", "stale_terminal_container", "restarted_container", "rollback", "rollback_live_pod", "rollback_ended_pod", "adopt"} {
		t.Run(answer, func(t *testing.T) {
			rollbackLive := answer == "rollback_live_pod"
			rollbackEnded := answer == "rollback_ended_pod"
			legacyLive := answer == "legacy_live_pod"
			legacy := answer == "legacy_absent" || answer == "legacy_unread" || legacyLive
			draining := answer == "queued_exit_scope_draining"
			queuedExit := answer == "queued_exit" || answer == "queued_exit_pod_gone" || draining
			exited := answer == "issued_exit" || queuedExit || rollbackEnded
			containerRestarted := answer == "restarted_container"
			issued := answer == "issued_child" || exited || legacyLive || containerRestarted || rollbackLive
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
			const task = "build"
			assignedWorktree := claim.TaskBranch(custodyTestIssue, "retained-task-copy")
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			key := claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: custodyTestAttempt, Launch: 1}
			launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, token)
			if err != nil {
				t.Fatal(err)
			}
			if answer == "alive" {
				launch.SandboxWorktree = assignedWorktree
			}
			saved := supervise.Claim{Token: token, Project: r.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
				Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1, NativeTaskStartBinding: launch.BindingID}
			if answer == "rollback" {
				saved.Generation++
				saved.NativeTaskStartBinding = ""
			}
			if _, err := st.PutClaim(ctx, saved); err != nil {
				t.Fatal(err)
			}

			podName := sandbox.SandboxName(token)
			suspended := func(uid string) map[string]any {
				return suspendedTaskSandbox(podName, uid, saved.Issue)
			}
			cluster := newIssueSandboxAPI(suspended("original-sandbox"))
			cluster.reportSuspensions()
			url := cluster.serve(t)
			opts := issueSandboxOptions(t, st, quietLogger())
			opts.BootTimeout = 10 * time.Second
			if issued {
				opts.BootTimeout, opts.TerminationGrace = 5*time.Second, 100*time.Millisecond
			}
			launchCtx, crash := context.WithCancel(ctx)
			defer crash()
			launchersClosed := make(chan struct{})
			closeLaunchers := sync.OnceFunc(func() { close(launchersClosed) })
			oldOpts := opts
			oldOpts.LaunchersClosed = launchersClosed
			pods, err := sandbox.New(launchCtx, sandboxRESTConfig(url), oldOpts)
			if err != nil {
				t.Fatal(err)
			}
			starts := make(chan shimwire.LauncherStart, 4)
			var processes, childPID atomic.Int32
			startChild := func(end bool) error {
				pid, err := startSandboxFixtureProcess(t, end)
				if err == nil {
					processes.Add(1)
					childPID.Store(int32(pid))
				}
				return err
			}
			oldPeer := implementerOrderPeer{taskWorktrees: answer == "alive"}
			if issued {
				oldPeer.loseReply = saved.Generation
				oldPeer.onStart = func() error {
					if err := startChild(exited || containerRestarted); err != nil {
						return err
					}
					closeLaunchers()
					return nil
				}
			}
			peerDone := make(chan error, 1)
			cluster.onPodReady = func(name, uid string, roles map[string]string) {
				if token := roles[string(claim.RoleImplementer)]; token != "" {
					go func() { peerDone <- serveImplementerOrders(launchCtx, pods, name, uid, token, starts, oldPeer) }()
				}
			}
			stopController := cluster.loop(t, cluster.reconcile)
			prompt := filepath.Join(t.TempDir(), "role.md")
			if err := os.WriteFile(prompt, []byte("Run the task from its selected slot.\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var original runtime.Locator
			spec := runtime.SpawnSpec{
				Claim: token, Project: r.project, Tree: saved.Tree, Issue: saved.Issue, Role: saved.Role,
				Generation: saved.Generation, BootToken: "boot-implementer", WaitForPodRound: true,
				Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}}, PhaseCommits: builtinCommits(saved.Role),
				Repository: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main",
				PrepareTaskPodStart: func(ctx context.Context, loc runtime.Locator) error {
					var err error
					switch {
					case answer == "rollback":
						older, pod := loc, *loc.Sandbox
						pod.Generation--
						pod.PodUID = "previous-pod"
						older.Sandbox = &pod
						older.Incarnation = runtime.SandboxIncarnation(pod.PodUID, pod.Generation)
						older.PreparedOn = nil
						if _, err := st.Pool().Exec(ctx, `update task_agent_launches set process_generation = $2, prepared_pod = $3
							where binding_id = $1::uuid`, launch.BindingID, pod.Generation, older); err != nil {
							return err
						}
						_, err = st.Pool().Exec(ctx, `update task_agent_launches set process_generation = $2
							where binding_id = $1::uuid`, launch.BindingID, loc.Sandbox.Generation)
					case legacy:
						err = st.BindTaskProcess(ctx, launch, loc.Sandbox.Generation)
					default:
						err = st.BindPreparedTaskPod(ctx, launch, loc)
					}
					if err != nil {
						return err
					}
					original = loc
					if issued {
						return nil
					}
					crash()
					testwait.Receive(t, "the original launcher connection to close at the crash", peerDone)
					return launchCtx.Err()
				},
			}
			if answer == "alive" {
				spec.TaskWorktree = &runtime.TaskWorktree{Name: assignedWorktree, Revision: pacedLaunchHead}
			}
			_, err = pods.Spawn(launchCtx, spec)
			if original.Sandbox == nil || original.Sandbox.PodUID == "" || err == nil {
				t.Fatalf("want a crash with a bound pod, got location %+v, error %v", original, err)
			}
			if issued {
				crash()
				if peerErr := testwait.Receive(t, "the launcher to lose its start answer", peerDone); peerErr != nil ||
					errors.Is(err, runtime.ErrNoProcessStarted) || len(starts) != 1 || processes.Load() != 1 {
					t.Fatalf("want one child after a lost Start answer, frames %d, children %d, error %v, launcher error %v",
						len(starts), processes.Load(), err, peerErr)
				}
				if containerRestarted {
					if first := <-starts; first.Generation != saved.Generation {
						t.Fatalf("the original Start named generation %d, want %d", first.Generation, saved.Generation)
					}
				}
			} else if !errors.Is(err, context.Canceled) || len(starts) != 0 || processes.Load() != 0 {
				t.Fatalf("want a crash before Start, frames %d, children %d, error %v", len(starts), processes.Load(), err)
			}
			before, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
			if err != nil || before.ProcessGeneration != saved.Generation || before.ProcessLocator != nil || before.BindingID != launch.BindingID {
				t.Fatalf("the crash left launch %+v, error %v, want the bound and unlocated generation", before, err)
			}
			if legacy && before.PreparedPod != nil {
				t.Fatalf("a binding from before the upgrade has a prepared pod: %+v", before.PreparedPod)
			}
			if answer == "rollback" && (before.PreparedPod == nil || before.PreparedPod.Sandbox == nil ||
				before.PreparedPod.Sandbox.Generation+1 != before.ProcessGeneration) {
				t.Fatalf("the released writer left launch %+v, want prepared evidence from its prior generation", before)
			}
			if !legacy && answer != "rollback" && (before.PreparedPod == nil || before.PreparedPod.Sandbox == nil ||
				*before.PreparedPod.Sandbox != *original.Sandbox) {
				t.Fatalf("the bound launch recorded prepared pod %+v, want %+v", before.PreparedPod, original.Sandbox)
			}
			var refusals int
			if err := st.Pool().QueryRow(ctx, `select count(*) from processed_events
				where source = 'task-start-refusal' and event_id = $1`, fmt.Sprintf("%s:%d", launch.BindingID, saved.Generation)).Scan(&refusals); err != nil || refusals != 0 {
				t.Fatalf("the crash left %d refusal receipts, error %v, want none", refusals, err)
			}
			if original.Sandbox.Name != podName {
				t.Fatalf("the prepared pod is %s, want %s", original.Sandbox.Name, podName)
			}
			if rollbackLive || rollbackEnded {
				releaseTaskBindingAsV51(t, st, saved, before)
				saved, _, err = st.ReadClaim(ctx, token)
				if err != nil || saved.State != supervise.StateQueued || saved.Generation != original.Sandbox.Generation {
					t.Fatalf("the rollback left claim %+v, error %v", saved, err)
				}
				row, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
				if err != nil || row.ProcessGeneration != 0 || row.PreparedPod == nil ||
					row.PreparedPod.Incarnation != original.Incarnation || row.BindingID != before.BindingID {
					t.Fatalf("the rollback left launch %+v, error %v", row, err)
				}
			}
			if rollbackLive {
				stopController()
			}
			cluster.mu.Lock()
			cluster.onPodReady = nil
			var replacementUID string
			switch answer {
			case "restarted_container":
				pod := cluster.objects["pods"][podName]
				status := pod["status"].(map[string]any)
				startedAt := time.Now().UTC().Format(time.RFC3339Nano)
				status["containerStatuses"] = []any{map[string]any{
					"name": original.Sandbox.Container, "restartCount": 1,
					"state":     map[string]any{"running": map[string]any{"startedAt": startedAt}},
					"lastState": map[string]any{"terminated": map[string]any{"exitCode": 137, "finishedAt": startedAt}},
				}}
				cluster.putLocked("pods", podName, pod)
			case "terminated_container", "stale_container_termination", "other_container_terminated", "shared_pid_container_terminated", "terminal_pod", "stale_terminal_container":
				pod := cluster.objects["pods"][podName]
				status := pod["status"].(map[string]any)
				container := original.Sandbox.Container
				if answer == "other_container_terminated" {
					container = "sidecar"
				}
				if answer == "shared_pid_container_terminated" {
					pod["spec"].(map[string]any)["shareProcessNamespace"] = true
				}
				finishedAt := time.Now().UTC()
				if answer == "stale_container_termination" || answer == "stale_terminal_container" {
					finishedAt = finishedAt.Add(-time.Hour)
				}
				if answer == "terminal_pod" || answer == "stale_terminal_container" {
					status["phase"] = "Failed"
				}
				status["containerStatuses"] = []any{map[string]any{
					"name": container, "state": map[string]any{"terminated": map[string]any{
						"exitCode": 137, "finishedAt": finishedAt.Format(time.RFC3339Nano),
					}},
				}}
				cluster.putLocked("pods", podName, pod)
			case "rollback_live_pod", "rollback_ended_pod":
				cluster.deleteLocked("sandboxes", podName)
				if rollbackEnded {
					cluster.deleteLocked("pods", podName)
				}
			case "absent", "legacy_absent", "rollback":
				cluster.deleteLocked("pods", podName)
				cluster.deleteLocked("sandboxes", podName)
			case "replaced":
				cluster.deleteLocked("pods", podName)
				replacementUID = cluster.createPodLocked(podName, cluster.objects["sandboxes"][podName])
			case "uncertain":
				cluster.deleteLocked("sandboxes", podName)
				cluster.unreadPods = map[string]bool{podName: true}
			case "legacy_unread":
				cluster.unread = map[string]bool{podName: true}
			}
			cluster.mu.Unlock()
			if answer == "replaced" && (replacementUID == "" || replacementUID == original.Sandbox.PodUID) {
				t.Fatalf("the same-name replacement UID is %q, original %q", replacementUID, original.Sandbox.PodUID)
			}

			restarted, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
			if err != nil {
				t.Fatal(err)
			}
			if answer == "uncertain" {
				_, found, err := restarted.FindTaskProcess(ctx, token, saved.Generation)
				if found || err != nil {
					t.Fatalf("finder with no Sandbox: found %t, error %v, want a clean miss before the forbidden pod GET", found, err)
				}
			}
			newPeer := implementerOrderPeer{onStart: func() error { return startChild(exited && !rollbackEnded) }, taskWorktrees: oldPeer.taskWorktrees}
			writers := make(chan *shimwire.Writer, 1)
			switch answer {
			case "replaced_launcher", "restarted_container":
				newPeer.launcherID = "another-launcher"
			case "issued_child", "legacy_live_pod":
				newPeer.state.Child = &shimwire.LauncherChild{Generation: saved.Generation, PID: int(childPID.Load())}
			case "issued_exit", "queued_exit", "queued_exit_pod_gone":
				newPeer.state.LastExit = &shimwire.LauncherExit{Generation: saved.Generation, ScopeEnded: true}
			case "queued_exit_scope_draining":
				newPeer.state.Child = &shimwire.LauncherChild{Generation: saved.Generation, PID: int(childPID.Load())}
				newPeer.state.LastExit = &shimwire.LauncherExit{Generation: saved.Generation}
				newPeer.onConnect = func(writer *shimwire.Writer) { writers <- writer }
			}
			connect := func(name, uid string, roles map[string]string) {
				if key := roles[string(claim.RoleImplementer)]; key != "" {
					go func() { _ = serveImplementerOrders(ctx, restarted, name, uid, key, starts, newPeer) }()
				}
			}
			if answer == "alive" || answer == "replaced_launcher" || issued && !rollbackLive && !rollbackEnded {
				cluster.mu.Lock()
				roles := cluster.launcherTokensLocked(podName)
				cluster.mu.Unlock()
				connect(podName, original.Sandbox.PodUID, roles)
				testwait.Eventually(t, "the live pod's reconnected launcher to report its run", func() bool {
					_, found, err := restarted.FindTaskProcess(ctx, token, saved.Generation)
					return err == nil && found == (issued && !containerRestarted)
				})
				if legacyLive {
					stopController()
					cluster.mu.Lock()
					cluster.deleteLocked("sandboxes", podName)
					pod := cluster.objects["pods"][podName]
					cluster.mu.Unlock()
					if pod == nil || pod["metadata"].(map[string]any)["uid"] != original.Sandbox.PodUID {
						t.Fatalf("the original pod %s disappeared with the Sandbox", original.Sandbox.PodUID)
					}
				}
			}
			r.sup.deps.Runtime = restarted
			r.sup.deps.Specs = recoveredTaskSpecs(t, r.project, spec.Repository)
			if _, err := r.sup.restore(ctx, []supervise.Claim{saved}); err != nil {
				t.Fatal(err)
			}
			m, found := r.sup.Machine(token)
			if !found {
				t.Fatal("the boot lost the task claim")
			}
			if rollbackLive || rollbackEnded {
				slot := dispatch.WorkflowTaskSlot{Key: task, Role: "implementer", TeamRun: take.TeamRun,
					Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 1}
				attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TeamRun: take.TeamRun, TaskKey: task, Current: true,
					Definition: dispatch.WorkflowTask{ID: task, Agent: "implementer", Role: "implementer", Type: "production",
						Repository: spec.Repository.String()}}
				snapshot := dispatch.WorkflowSnapshot{Issue: saved.Issue, Project: "LEGION", Open: true, Labeled: true,
					Status: "in_progress", Revision: 1, Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: []dispatch.WorkflowAttempt{attempt}}
				board := &pacedLaunchDispatch{snapshot: &snapshot, refuse: func(report.Binding) error { return nil }}
				workflow := &workflowRuntime{pool: st.Pool(), bootStore: st, outbox: &outbox{supervisor: r.sup}, dispatch: board,
					dispatchProject: "LEGION", projectID: r.project, log: quietLogger()}
				if rollbackEnded {
					cluster.mu.Lock()
					replacement := cluster.putLocked("sandboxes", podName, suspended("replacement-sandbox"))
					cluster.reportSuspendedLocked(podName, replacement)
					cluster.onPodReady = connect
					cluster.mu.Unlock()
				}
				for range 2 {
					err := workflow.launchSelectedTask(ctx, snapshot, slot)
					if rollbackLive && err == nil || rollbackEnded && err != nil {
						t.Fatalf("the forward daemon returned %v at claim generation %d with %d Start frames and %d processes",
							err, m.View().Claim.Generation, len(starts), processes.Load())
					}
				}
				row, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
				if err != nil || row.BindingID != before.BindingID {
					t.Fatalf("the forward daemon changed the launch: %+v, error %v", row, err)
				}
				cluster.mu.Lock()
				var podNames []string
				for name, object := range cluster.objects["pods"] {
					labels, _ := object["metadata"].(map[string]any)["labels"].(map[string]any)
					if labels["legion.dev/cache"] != "true" {
						podNames = append(podNames, name)
					}
				}
				pod := cluster.objects["pods"][podName]
				cluster.mu.Unlock()
				if len(podNames) != 1 || pod == nil {
					t.Fatalf("the forward daemon left pods %v, want one named %s", podNames, podName)
				}
				podUID := pod["metadata"].(map[string]any)["uid"]
				if rollbackLive {
					c := m.View().Claim
					if c.State != supervise.StateQueued || c.Generation != saved.Generation || row.PreparedPod == nil ||
						row.PreparedPod.Incarnation != original.Incarnation || podUID != original.Sandbox.PodUID ||
						row.ProcessGeneration != saved.Generation || row.ProcessLocator != nil || len(starts) != 1 || processes.Load() != 1 {
						t.Fatalf("live pod %v, claim %s/%d, launch %+v, Start frames %d, processes %d", podUID,
							c.State, c.Generation, row, len(starts), processes.Load())
					}
				} else if row.PreparedPod != nil || row.ProcessLocator == nil ||
					podUID == original.Sandbox.PodUID || row.ProcessLocator.Sandbox.PodUID != podUID ||
					row.ProcessGeneration != saved.Generation+1 || len(starts) != 2 || processes.Load() != 2 {
					t.Fatalf("after the original pod ended, pod %v, launch %+v, Start frames %d, processes %d", podUID,
						row, len(starts), processes.Load())
				}
				t.Logf("forward launch holds one pod, %d Start frames and %d processes started in total", len(starts), processes.Load())
				cluster.requireServed(t)
				return
			}
			if answer == "adopt" {
				bindings := map[string]*runtime.Locator{before.BindingID: nil}
				if err := m.AdoptTaskProcess(supervise.WithTaskProcessAdoption(ctx, bindings), saved.Generation, original); !errors.Is(err, store.ErrTaskCustodyChanged) {
					t.Fatalf("adopt with stale prepared pod evidence: %v, want custody changed", err)
				}
				if m.View().Claim.Locator != nil {
					t.Fatal("the rejected adoption published a process")
				}
				bindings[before.BindingID] = before.PreparedPod
				if err := m.AdoptTaskProcess(supervise.WithTaskProcessAdoption(ctx, bindings), saved.Generation, original); err != nil {
					t.Fatal(err)
				}
				after, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
				if err != nil || after.PreparedPod != nil || after.ProcessLocator == nil || after.ProcessLocator.Incarnation != original.Incarnation {
					t.Fatalf("adopt with exact evidence: launch %+v, error %v", after, err)
				}
				cluster.requireServed(t)
				return
			}
			if queuedExit {
				if err := m.Handle(ctx, supervise.RequestEnd{Claim: token, Reason: "end the task before its process is recovered"}); err != nil {
					t.Fatal(err)
				}
				if c := m.View().Claim; c.State != supervise.StateQueued || c.Locator != nil || c.Generation != saved.Generation {
					t.Fatalf("ending the unlocated claim = %+v, want the same generation queued", c)
				}
			}
			boot := supervision{supervisor: r.sup, runtime: restarted, log: quietLogger()}
			if answer == "queued_exit_pod_gone" {
				boot.runtime = sandboxAfterTaskFind{Runtime: restarted, afterFind: func(loc runtime.Locator, found bool, err error) {
					if err != nil || !found || loc.Incarnation != original.Incarnation {
						t.Fatalf("finder before deleting the pod: location %+v, found %t, error %v", loc, found, err)
					}
					cluster.mu.Lock()
					defer cluster.mu.Unlock()
					cluster.deleteLocked("pods", podName)
				}}
			}
			if draining {
				writer := testwait.Receive(t, "the launcher to report its exit before cleanup finishes", writers)
				testwait.Eventually(t, "the process probe to see the exit before scope cleanup", func() bool {
					obs, err := restarted.Probe(ctx, original)
					return err == nil && obs.Kind == runtime.Gone && !obs.Displaced
				})
				_, recoveryErr := boot.recoverUnfinishedTaskProcess(ctx, m, true)
				held, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
				if err != nil || held.EndedAt != nil || held.ProcessLocator != nil || held.PreparedPod == nil ||
					held.BindingID != before.BindingID || held.ProcessGeneration != saved.Generation ||
					m.View().Claim.State != supervise.StateQueued || len(starts) != 1 || processes.Load() != 1 {
					t.Fatalf("recovery changed the launch before cleanup finished: launch %+v, read error %v, recovery error %v",
						held, err, recoveryErr)
				}
				if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{
					Generation: saved.Generation, ScopeEnded: true,
				}}); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the same launcher to report the scope drained", func() bool {
					ended, err := restarted.NativeTaskScopeEnd(ctx, original, saved.Generation, nil)
					return err == nil && ended
				})
			}
			_, recoveryErr := boot.recoverUnfinishedTaskProcess(ctx, m, true)
			after, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
			if err != nil || after.BindingID != before.BindingID {
				t.Fatalf("recovery changed the reservation: before %+v, after %+v, error %v", before, after, err)
			}
			switch answer {
			case "legacy_live_pod":
				if after.ProcessGeneration != before.ProcessGeneration || after.EndedAt != nil ||
					m.View().Claim.State != supervise.StateLaunching || len(starts) != 1 || processes.Load() != 1 {
					t.Fatalf("missing Sandbox over the live pod released generation %d, state %s, Start frames %d, recovery error %v",
						after.ProcessGeneration, m.View().Claim.State, len(starts), recoveryErr)
				}
			case "replaced_launcher", "uncertain", "legacy_unread", "stale_container_termination", "other_container_terminated", "shared_pid_container_terminated", "stale_terminal_container":
				if recoveryErr == nil || after.ProcessGeneration != before.ProcessGeneration ||
					m.View().Claim.State != supervise.StateLaunching || len(starts) != 0 {
					t.Fatalf("%s original pod: generation %d, state %s, Start frames %d, recovery error %v; want the original generation held",
						answer, after.ProcessGeneration, m.View().Claim.State, len(starts), recoveryErr)
				}
			case "queued_exit", "queued_exit_pod_gone", "queued_exit_scope_draining":
				if recoveryErr != nil || after.EndedAt == nil || after.ProcessLocator == nil || after.ProcessGeneration != saved.Generation ||
					after.ProcessLocator.Incarnation != original.Incarnation || m.View().Claim.State != supervise.StateQueued ||
					m.View().Claim.Locator != nil || len(starts) != 1 || processes.Load() != 1 {
					t.Fatalf("queued exit left launch %+v, state %s, Start frames %d, worker processes %d, error %v",
						after, m.View().Claim.State, len(starts), processes.Load(), recoveryErr)
				}
				if _, err := boot.recoverUnfinishedTaskProcess(ctx, m, true); err != nil {
					t.Fatal(err)
				}
				closed, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
				if err != nil || closed.EndedAt == nil || !closed.EndedAt.Equal(*after.EndedAt) ||
					len(starts) != 1 || processes.Load() != 1 {
					t.Fatalf("repeated recovery changed the end: launch %+v, error %v", closed, err)
				}
			case "issued_child", "issued_exit":
				if recoveryErr != nil || after.ProcessGeneration != saved.Generation || after.PreparedPod != nil ||
					after.ProcessLocator == nil || after.ProcessLocator.Incarnation != original.Incarnation || len(starts) != 1 {
					t.Fatalf("issued generation was not adopted: launch %+v, Start frames %d, error %v", after, len(starts), recoveryErr)
				}
			default:
				if after.ProcessGeneration != 0 || after.PreparedPod != nil || recoveryErr != nil ||
					m.View().Claim.State != supervise.StateQueued {
					t.Fatalf("%s original pod: generation %d, state %s, recovery error %v; want same binding available for retry",
						answer, after.ProcessGeneration, m.View().Claim.State, recoveryErr)
				}
			}
			if answer == "alive" && after.SandboxWorktree != assignedWorktree {
				t.Fatalf("the released generation left worktree %q, want %q", after.SandboxWorktree, assignedWorktree)
			}
			if answer == "issued_exit" {
				observed := testwait.Until(t, "the normal process probe to see the reconnected launcher's exit", func() (runtime.Observation, bool) {
					seen, err := restarted.Probe(ctx, *after.ProcessLocator)
					return seen, err == nil && seen.Kind == runtime.Gone
				})
				var ended time.Time
				for range 2 {
					if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: observed}); err != nil {
						t.Fatal(err)
					}
					if err := st.RecordTaskProcessExit(ctx, after); err != nil {
						t.Fatal(err)
					}
					closed, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
					if err != nil || closed.EndedAt == nil || closed.BindingID != before.BindingID || closed.ProcessGeneration != saved.Generation ||
						(!ended.IsZero() && !closed.EndedAt.Equal(ended)) {
						t.Fatalf("repeated exit changed the recorded end: launch %+v, prior end %v, error %v", closed, ended, err)
					}
					ended = *closed.EndedAt
				}
				if len(starts) != 1 || processes.Load() != 1 {
					t.Fatalf("the ended generation sent %d Start frames and ran %d times, want one each", len(starts), processes.Load())
				}
			}
			if answer == "absent" {
				cluster.mu.Lock()
				replacement := cluster.putLocked("sandboxes", podName, suspended("replacement-sandbox"))
				cluster.reportSuspendedLocked(podName, replacement)
				cluster.onPodReady = connect
				cluster.mu.Unlock()
			}
			if answer == "absent" || answer == "alive" || answer == "issued_child" || containerRestarted {
				slot := dispatch.WorkflowTaskSlot{Key: task, Role: "implementer", TeamRun: take.TeamRun,
					Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 1}
				attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TeamRun: take.TeamRun, TaskKey: task, Current: true,
					Definition: dispatch.WorkflowTask{ID: task, Agent: "implementer", Role: "implementer", Type: "production",
						Repository: spec.Repository.String()}}
				snapshot := dispatch.WorkflowSnapshot{Issue: saved.Issue, Project: "LEGION", Open: true, Labeled: true,
					Status: "in_progress", Revision: 1, Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: []dispatch.WorkflowAttempt{attempt}}
				board := &pacedLaunchDispatch{snapshot: &snapshot, refuse: func(report.Binding) error { return nil }}
				var client dispatch.Client = board
				if answer == "alive" {
					client = &nativeTaskPlacementClient{Client: board, TaskWorkflowClient: board,
						placements: map[string]report.Placement{attempt.ID: {
							Workspace: "worktree", PlaceKey: saved.Issue + "/build", Repository: spec.Repository.String(), Revision: pacedLaunchHead,
						}}}
				}
				workflow := &workflowRuntime{pool: st.Pool(), bootStore: st, outbox: &outbox{supervisor: r.sup}, dispatch: client,
					dispatchProject: "LEGION", projectID: r.project, log: quietLogger()}
				for range 2 {
					if err := workflow.launchSelectedTask(ctx, snapshot, slot); err != nil {
						t.Fatalf("retry the recovered launch: %v", err)
					}
				}
				retried, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
				wantPod, wantGeneration := original.Sandbox.PodUID, saved.Generation+1
				wantProcesses := int32(1)
				if containerRestarted {
					wantProcesses = 2
				}
				if answer == "issued_child" {
					wantGeneration = saved.Generation
				}
				if answer == "absent" && retried.ProcessLocator != nil && retried.ProcessLocator.Sandbox != nil {
					wantPod = retried.ProcessLocator.Sandbox.PodUID
					if wantPod == original.Sandbox.PodUID {
						t.Fatal("the successor reused the absent pod's UID")
					}
				}
				if err != nil || retried.BindingID != launch.BindingID || retried.ProcessGeneration != wantGeneration ||
					retried.ProcessLocator == nil || retried.ProcessLocator.Sandbox == nil ||
					retried.ProcessLocator.Sandbox.PodUID != wantPod || len(starts) != 1 || processes.Load() != wantProcesses {
					t.Fatalf("after two reads launch = %+v, pending Start frames %d, worker processes %d, error %v; want one pending Start at generation %d on pod %s and %d workers overall",
						retried, len(starts), processes.Load(), err, wantGeneration, wantPod, wantProcesses)
				}
				start := <-starts
				if start.Generation != wantGeneration {
					t.Fatalf("the only Start is generation %d, want %d", start.Generation, wantGeneration)
				}
				if answer == "alive" && (retried.SandboxWorktree != assignedWorktree ||
					shimwire.EnvValue(start.Env, workspace.TaskWorktreeNameVariable) != assignedWorktree ||
					shimwire.EnvValue(start.Env, workspace.TaskWorktreeHeadVariable) != pacedLaunchHead) {
					t.Fatalf("the same binding retried with saved worktree %q and Start worktree %q at %q, want %q at %q",
						retried.SandboxWorktree, shimwire.EnvValue(start.Env, workspace.TaskWorktreeNameVariable),
						shimwire.EnvValue(start.Env, workspace.TaskWorktreeHeadVariable), assignedWorktree, pacedLaunchHead)
				}
			}
			cluster.requireServed(t)
		})
	}
}

func TestAReassignedTaskWaitsForThePodOfARollbackClearedLaunch(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"open launch", "previously marked ended"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const task, oldPodName = "build", "legion-warm-former"
			st := taskCustodyTestStore(t)
			rig := newIssueRig(t)
			if _, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			former := mustClaimToken(t, custodyTestIssue, claim.RoleTester)
			next := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
			key := claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: custodyTestAttempt, Launch: 1}
			row, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, former)
			if err != nil {
				t.Fatal(err)
			}
			c := supervise.Claim{Token: former, Project: rig.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
				Role: claim.RoleTester, State: supervise.StateLaunching, Generation: 1, NativeTaskStartBinding: row.BindingID}
			if _, err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			podName := sandbox.SandboxName(next)
			cluster := newIssueSandboxAPI(suspendedTaskSandbox(podName, "next-sandbox", c.Issue))
			cluster.keptOrphanPod = oldPodName
			oldSandbox := issueSandbox(oldPodName, "removed-sandbox", c.Tree, c.Issue)
			oldSandbox["spec"].(map[string]any)["podTemplate"] = map[string]any{"spec": map[string]any{
				"containers": []any{map[string]any{"name": runtime.IssuePodContainer, "image": "worker"}},
			}}
			uid := cluster.createPodLocked(oldPodName, oldSandbox)
			preparedAt := time.Now().UTC()
			loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: former,
				Incarnation: runtime.SandboxIncarnation(uid, c.Generation),
				Sandbox: &runtime.SandboxLocator{Namespace: sandboxNamespace, Name: oldPodName, PodUID: uid,
					Container: runtime.IssuePodContainer, Generation: c.Generation},
				PreparedOn: &runtime.LauncherConnection{LauncherID: "former-launcher", ConnectionID: "old-connection", PreparedAt: preparedAt}}
			if err := st.BindPreparedTaskPod(ctx, row, loc); err != nil {
				t.Fatal(err)
			}
			row, err = st.ReadTaskLaunch(ctx, key, take.TeamRun)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := startSandboxFixtureProcess(t, false)
			if err != nil {
				t.Fatal(err)
			}
			releaseTaskBindingAsV51(t, st, c, row)
			row, err = st.ReadTaskLaunch(ctx, key, take.TeamRun)
			if err != nil || row.ProcessGeneration != 0 || row.ProcessLocator != nil || row.PreparedPod == nil ||
				row.PreparedPod.Incarnation != loc.Incarnation {
				t.Fatalf("rollback left launch %+v, error %v", row, err)
			}
			if name == "previously marked ended" {
				if err := st.EndUnstartedTaskLaunch(ctx, row); err != nil {
					t.Fatal(err)
				}
			}
			cluster.reportSuspensions()
			url := cluster.serve(t)
			opts := issueSandboxOptions(t, st, quietLogger())
			opts.BootTimeout = 5 * time.Second
			pods, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
			if err != nil {
				t.Fatal(err)
			}
			starts := make(chan shimwire.LauncherStart, 3)
			var processes atomic.Int32
			cluster.onPodReady = func(name, uid string, roles map[string]string) {
				if token := roles[string(claim.RoleImplementer)]; token != "" {
					go func() {
						_ = serveImplementerOrders(ctx, pods, name, uid, token, starts, implementerOrderPeer{
							onStart: func() error {
								if _, err := startSandboxFixtureProcess(t, false); err != nil {
									return err
								}
								processes.Add(1)
								return nil
							},
						})
					}()
				}
			}
			cluster.run(t)
			repo := ghrepo.MustParse("acme/widgets")
			rig.sup.store, rig.sup.deps.Store = st, st
			rig.sup.deps.Runtime, rig.sup.deps.Specs = pods, recoveredTaskSpecs(t, rig.project, repo)
			slot := dispatch.WorkflowTaskSlot{Key: task, Role: "implementer", TeamRun: take.TeamRun,
				Attempt: formerAgentNextAttempt, LaunchReady: true, ReadinessRevision: 1}
			attempt := dispatch.WorkflowAttempt{ID: slot.Attempt, TeamRun: take.TeamRun, TaskKey: task, Current: true,
				Previous: custodyTestAttempt, Definition: dispatch.WorkflowTask{ID: task,
					Agent: "implementer", Role: "implementer", Type: "production", Repository: repo.String()}}
			snapshot := dispatch.WorkflowSnapshot{Issue: c.Issue, Project: "LEGION", Open: true, Labeled: true,
				Status: "in_progress", Revision: 1, Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: []dispatch.WorkflowAttempt{attempt}}
			board := &pacedLaunchDispatch{snapshot: &snapshot, refuse: func(report.Binding) error { return nil }}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, outbox: &outbox{supervisor: rig.sup},
				dispatch: board, dispatchProject: "LEGION", projectID: rig.project, log: quietLogger()}
			for range 2 {
				err := w.launchSelectedTask(ctx, snapshot, slot)
				if !errors.Is(err, wait.ErrWaiting) || len(starts) != 0 || processes.Load() != 0 || cluster.podUIDOf(oldPodName) != uid {
					t.Fatalf("live former Pod %s: reassignment returned %v, sent %d Start frames, started %d replacements",
						cluster.podUIDOf(oldPodName), err, len(starts), processes.Load())
				}
			}
			held, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
			if err != nil || (held.EndedAt != nil) != (name == "previously marked ended") {
				t.Fatalf("waiting on the former Pod changed its launch %+v, error %v", held, err)
			}
			if held.EndedAt != nil {
				if waiting, err := w.closedTaskGrantWait(ctx, snapshot, slot); err != nil || waiting == "" {
					t.Fatalf("closed task with a live former Pod: wait %q, error %v", waiting, err)
				}
			}
			if _, err := w.endTaskGrant(ctx, c.Issue, task, take.TeamRun); err == nil {
				t.Fatal("releasing the task accepted the still-live former Pod")
			}
			process, err := os.FindProcess(pid)
			if err != nil {
				t.Fatal(err)
			}
			if err := process.Kill(); err != nil {
				t.Fatal(err)
			}
			cluster.mu.Lock()
			old := kubeClone(cluster.objects["pods"][oldPodName])
			old["status"].(map[string]any)["containerStatuses"] = []any{map[string]any{
				"name": runtime.IssuePodContainer, "state": map[string]any{"terminated": map[string]any{
					"exitCode": 137, "finishedAt": time.Now().UTC().Format(time.RFC3339Nano),
				}},
			}}
			cluster.putLocked("pods", oldPodName, old)
			cluster.mu.Unlock()
			if held.EndedAt != nil {
				if waiting, err := w.closedTaskGrantWait(ctx, snapshot, slot); err != nil || waiting != "" {
					t.Fatalf("closed task after the former container ended: wait %q, error %v", waiting, err)
				}
			}
			for range 2 {
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatalf("reassign after the former container ended: %v", err)
				}
			}
			successor, found, err := st.LatestTaskLaunch(ctx, c.Issue, task, slot.Attempt)
			if err != nil || !found || successor.Claim != next || successor.ProcessLocator == nil ||
				len(starts) != 1 || processes.Load() != 1 {
				t.Fatalf("reassignment left launch %+v, found %t, error %v, Start frames %d, processes %d",
					successor, found, err, len(starts), processes.Load())
			}
			if frame := <-starts; frame.Generation != successor.ProcessGeneration {
				t.Fatalf("the only replacement Start had generation %d, want %d", frame.Generation, successor.ProcessGeneration)
			}
			t.Logf("two reads sent no replacement Start while the former Pod lived; its container end allowed one Start and one process")
			cluster.requireServed(t)
		})
	}
}

func releaseTaskBindingAsV51(t *testing.T, st *store.Store, c supervise.Claim, launch store.SavedTaskLaunch) {
	t.Helper()
	if c.State == supervise.StateExhausted {
		return
	}
	c.State, c.NativeTaskStartBinding = supervise.StateQueued, ""
	if _, err := st.PutClaim(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(t.Context(), `update task_agent_launches set process_generation = 0
		where binding_id = $1::uuid`, launch.BindingID); err != nil {
		t.Fatal(err)
	}
}

type sandboxAfterTaskFind struct {
	*sandbox.Runtime
	afterFind func(runtime.Locator, bool, error)
}

func (s sandboxAfterTaskFind) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	loc, found, err := s.Runtime.FindTaskProcess(ctx, token, generation)
	s.afterFind(loc, found, err)
	return loc, found, err
}

func (s sandboxAfterTaskFind) Probe(_ context.Context, loc runtime.Locator) (runtime.Observation, error) {
	return runtime.Observation{Kind: runtime.NotRecordedProcess, Locator: loc}, nil
}

func TestSandboxRetriesAnUnansweredStartAfterItsPodDisappears(t *testing.T) {
	t.Parallel()
	runSandboxPacedStart(t, "disconnected")
}

func TestSandboxRetriesAnOldLaunchersRefusalOnTheSamePod(t *testing.T) {
	t.Parallel()
	runSandboxPacedStart(t, "refused")
}

func TestSandboxRetriesAStartThatTimedOutBeforeTheLauncherRefusedIt(t *testing.T) {
	t.Parallel()
	runSandboxPacedStart(t, "timed_out")
}

func TestSandboxRetriesAnAmbiguousRefusalAfterTheLauncherProvesItsScopeEnded(t *testing.T) {
	t.Parallel()
	runSandboxPacedStart(t, "scope_ended")
}

func TestSandboxHoldsAnAmbiguousRefusalWhileTheLauncherCannotProveItsScopeEnded(t *testing.T) {
	t.Parallel()
	runSandboxPacedStart(t, "scope_unproved")
}

func TestSandboxRetriesAWorkerWhoseExecFailedOnTheSamePod(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := ghrepo.MustParse("acme/widgets")
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{
		ID: "build", Agent: "implementer", Role: "implementer", Type: "production", Repository: repo.String(),
	}, nil)
	if _, err := p.st.OpenTreeLifecycle(ctx, p.project, p.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	worker := mustClaimToken(t, p.issue, claim.RoleImplementer)
	podName := sandbox.SandboxName(worker)
	cluster := newIssueSandboxAPI(suspendedTaskSandbox(podName, "original-sandbox", p.issue))
	cluster.reportSuspensions()
	private := t.TempDir()
	gh := t.TempDir()
	executable := filepath.Join(t.TempDir(), "worker")
	opts := issueSandboxOptions(t, p.st, quietLogger())
	opts.Tools.Legion, opts.BootTimeout = executable, 10*time.Second
	pods, err := sandbox.New(ctx, sandboxRESTConfig(cluster.serve(t)), opts)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(string) (claim.Token, uint64, bool, bool, error) {
		return "", 0, false, false, nil
	}, stream.Options{RPCTimeout: 10 * time.Second, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetLauncherResolver(pods.LauncherResolver())
	life, stop := context.WithCancel(ctx)
	defer stop()
	launchers := make(chan chan error, 2)
	launcherLog := &syncBuffer{}
	cluster.onPodReady = func(name, uid string, roles map[string]string) {
		if key := roles[string(claim.RoleImplementer)]; key != "" {
			done := make(chan error, 1)
			launchers <- done
			go func() {
				done <- launcher.Run(life, launcher.Config{Connect: listener.Addr(), Token: key, Sandbox: name,
					Role: string(claim.RoleImplementer), PodUID: uid, PrivateDir: private, StateHome: private,
					GHDir: gh, Stdout: launcherLog, Stderr: launcherLog, StopGrace: time.Second})
			}()
		}
	}
	cluster.run(t)
	p.sup.deps.Runtime = pods
	specs := recoveredTaskSpecs(t, p.project, repo)
	specs.backendFor = func(claim.Role) runtime.Backend { return runtime.BackendOmp }
	p.sup.deps.Specs = specs
	hint := intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision, Reload: true}
	settled := make(chan error, 1)
	if !p.w.taskIssues.offer(ctx, hint, func(err error) {
		p.w.taskIssues.retryAfter(ctx, hint)(err)
		settled <- err
	}) {
		t.Fatal("the issue queue declined the first task read")
	}
	done := testwait.Receive(t, "the original pod to start its launcher", launchers)
	t.Cleanup(func() {
		stop()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("source launcher: %v", err)
		}
		if t.Failed() {
			t.Logf("workflow log:\n%s\nlauncher log:\n%s", p.logs.String(), launcherLog.String())
		}
	})
	testwait.Receive(t, "the first task read to run", p.applied)
	firstErr := testwait.Receive(t, "the failed exec to return", settled)
	if firstErr == nil || !strings.Contains(firstErr.Error(), "start child:") || !strings.Contains(firstErr.Error(), executable) {
		t.Fatalf("first Start = %v, want failure at exec of %s", firstErr, executable)
	}
	before := p.launch()
	if before.ProcessGeneration != 1 || before.ProcessLocator != nil || before.PreparedPod == nil || before.PreparedPod.Sandbox == nil {
		t.Fatalf("failed exec left launch %+v, want the original pod binding without a worker", before)
	}
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nexec /bin/sleep 120\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	p.nextPacedRead(p.dispatch.asked())
	after := p.launch()
	if after.BindingID != before.BindingID || after.ProcessGeneration != 2 || after.ProcessLocator == nil ||
		after.ProcessLocator.Sandbox == nil || after.ProcessLocator.Sandbox.PodUID != before.PreparedPod.Sandbox.PodUID ||
		!errors.Is(firstErr, runtime.ErrNoProcessStarted) || len(launchers) != 0 {
		t.Fatalf("first paced read left launch %+v after an exec failure %v, want generation 2 on the original launcher", after, firstErr)
	}
	found, running, err := pods.FindTaskProcess(ctx, worker, 2)
	if err != nil || !running || found.Incarnation != after.ProcessLocator.Incarnation {
		t.Fatalf("the original launcher reports location %+v, found %t, error %v, want the successor process", found, running, err)
	}
	cluster.requireServed(t)
}

func TestATaskAgentWhoseContainerRestartedStartsAgainInTheSamePod(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := ghrepo.MustParse("acme/widgets")
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{
		ID: "build", Agent: "implementer", Role: "implementer", Type: "production", Repository: repo.String(),
	}, nil)
	p.w.dispatch = retiringLaunchDispatch{pacedLaunchDispatch: p.dispatch}
	if _, err := p.st.OpenTreeLifecycle(ctx, p.project, p.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	worker := mustClaimToken(t, p.issue, claim.RoleImplementer)
	podName := sandbox.SandboxName(worker)
	cluster := newIssueSandboxAPI(suspendedTaskSandbox(podName, "original-sandbox", p.issue))
	cluster.reportSuspensions()
	pods, err := sandbox.New(ctx, sandboxRESTConfig(cluster.serve(t)), issueSandboxOptions(t, p.st, quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	starts := make(chan shimwire.LauncherStart, 3)
	running, killContainer := context.WithCancel(ctx)
	defer killContainer()
	restarted := make(chan struct{})
	cluster.onPodReady = func(name, uid string, roles map[string]string) {
		key := roles[string(claim.RoleImplementer)]
		if key == "" {
			return
		}
		go func() {
			_ = serveImplementerOrders(running, pods, name, uid, key, starts, implementerOrderPeer{launcherID: "first-container"})
			<-restarted
			_ = serveImplementerOrders(ctx, pods, name, uid, key, starts, implementerOrderPeer{launcherID: "second-container"})
		}()
	}
	cluster.run(t)
	p.sup.deps.Runtime, p.sup.deps.Specs = pods, recoveredTaskSpecs(t, p.project, repo)
	p.sup.deps.TaskClaim, p.sup.deps.TaskProcessHeld = p.st.HasTaskClaim, p.st.TaskProcessHeld
	p.sup.deps.CheckProcessStart, p.sup.deps.LaunchStarted = p.w.checkProcessStart, p.w.launchStarted
	p.deliverSettled()
	if got := testwait.Receive(t, "the first Start", starts); got.Generation != 1 {
		t.Fatalf("the first Start names generation %d, want 1", got.Generation)
	}
	before := p.launch()
	machine, found := p.sup.Machine(worker)
	if !found || before.ProcessGeneration != 1 || before.ProcessLocator == nil || before.ProcessLocator.Sandbox == nil {
		t.Fatalf("the first task read left launch %+v, machine found %t, want a process of generation 1", before, found)
	}
	p.conns.Register(worker, fake.NewConn())
	session := uuid.NewString()
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: worker, Generation: 1, Session: session, PluginContract: api.DaemonAPIVersion(),
			SessionFile: "/legion/scratch/state/implementer/claude/projects/-workspaces/" + session + ".jsonl"},
		supervise.RequestReady{Claim: worker, Generation: 1, Session: session},
	} {
		if err := machine.Handle(ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}

	killContainer()
	cluster.mu.Lock()
	pod := kubeClone(cluster.objects["pods"][podName])
	restartedAt := time.Now().UTC().Format(time.RFC3339Nano)
	pod["status"].(map[string]any)["containerStatuses"] = []any{map[string]any{
		"name": before.ProcessLocator.Sandbox.Container, "restartCount": 1,
		"state":     map[string]any{"running": map[string]any{"startedAt": restartedAt}},
		"lastState": map[string]any{"terminated": map[string]any{"exitCode": 255, "finishedAt": restartedAt}},
	}}
	cluster.putLocked("pods", podName, pod)
	cluster.mu.Unlock()
	close(restarted)
	testwait.Eventually(t, "the launcher of the new container to report that it runs nothing", func() bool {
		_, found, err := pods.FindTaskProcess(ctx, worker, 1)
		return !found && err == nil
	})
	if err := machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *before.ProcessLocator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	machine.Wait()

	p.deliverSettled()
	after := p.launch()
	if len(starts) != 1 || after.ProcessGeneration != 2 || after.ProcessLocator == nil ||
		after.ProcessLocator.Sandbox.PodUID != before.ProcessLocator.Sandbox.PodUID {
		t.Fatalf("after the container restarted, the task has launch %+v and %d new Start frames, want generation 2 in the pod %s\n%s",
			after, len(starts), before.ProcessLocator.Sandbox.PodUID, p.logs.String())
	}
	cluster.requireServed(t)
}

func runSandboxPacedStart(t *testing.T, outcome string) {
	t.Helper()
	refused, timedOut := outcome == "refused", outcome == "timed_out"
	scopeEnded, scopeUnproved := outcome == "scope_ended", outcome == "scope_unproved"
	ambiguous := scopeEnded || scopeUnproved
	ctx := t.Context()
	repo := ghrepo.MustParse("acme/widgets")
	definition := dispatch.WorkflowTask{ID: "build", Agent: "implementer", Role: "implementer", Type: "production",
		Repository: repo.String()}
	p := newPacedLaunchRig(t, definition, nil)
	if _, err := p.st.OpenTreeLifecycle(ctx, p.project, p.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	worker := mustClaimToken(t, p.issue, claim.RoleImplementer)
	podName := sandbox.SandboxName(worker)
	cluster := newIssueSandboxAPI(suspendedTaskSandbox(podName, "original-sandbox", p.issue))
	cluster.reportSuspensions()
	opts := issueSandboxOptions(t, p.st, quietLogger())
	opts.BootTimeout, opts.TerminationGrace = 3*time.Second, 100*time.Millisecond
	pods, err := sandbox.New(ctx, sandboxRESTConfig(cluster.serve(t)), opts)
	if err != nil {
		t.Fatal(err)
	}
	starts := make(chan shimwire.LauncherStart, 3)
	peer := implementerOrderPeer{loseReply: 1}
	if refused {
		peer = implementerOrderPeer{refuse: 1}
	}
	stopped := make(chan uint64, 1)
	if timedOut {
		peer = implementerOrderPeer{refuseOnStop: 1, stopped: stopped}
	}
	if ambiguous {
		peer = implementerOrderPeer{refuse: 1, refusal: shimwire.StartMayHaveRun}
	}
	reconnected := make(chan struct{}, 1)
	proofs := make(chan uint64, 3)
	cluster.onPodReady = func(name, uid string, roles map[string]string) {
		if key := roles[string(claim.RoleImplementer)]; key != "" {
			go func() {
				_ = serveImplementerOrders(ctx, pods, name, uid, key, starts, peer)
				if (timedOut || ambiguous || refused) && ctx.Err() == nil {
					_ = serveImplementerOrders(ctx, pods, name, uid, key, starts, implementerOrderPeer{
						unprovedScope: scopeUnproved, proofs: proofs,
						onConnect: func(*shimwire.Writer) { reconnected <- struct{}{} },
					})
				}
			}()
		}
	}
	cluster.run(t)
	p.sup.deps.Runtime = pods
	p.sup.deps.Specs = recoveredTaskSpecs(t, p.project, repo)
	hint := intake.IssueHint{Issue: p.issue, Revision: pacedLaunchRevision, Reload: true}
	settled := make(chan error, 1)
	if !p.w.taskIssues.offer(ctx, hint, func(err error) {
		p.w.taskIssues.retryAfter(ctx, hint)(err)
		settled <- err
	}) {
		t.Fatal("the issue queue declined the first task read")
	}
	testwait.Receive(t, "the first task read to run", p.applied)
	firstErr := testwait.Receive(t, "the first Sandbox Start to return", settled)
	if firstErr == nil || errors.Is(firstErr, runtime.ErrNoProcessStarted) || errors.Is(firstErr, runtime.ErrTaskPreparation) {
		t.Fatalf("first Start returned %v, want a failure without a no-process refusal proof", firstErr)
	}
	if timedOut {
		if !errors.Is(firstErr, context.DeadlineExceeded) {
			t.Fatalf("the Start returned %v, want its deadline to elapse before the refusal", firstErr)
		}
		if got := testwait.Receive(t, "the launcher to answer the old Start when its Stop arrives", stopped); got != 1 {
			t.Fatalf("Stop named generation %d, want 1", got)
		}
		testwait.Eventually(t, "an accepted launcher to account for the old generation", func() bool {
			_, found, err := pods.FindTaskProcess(ctx, worker, 1)
			return !found && err == nil
		})
	}
	firstStart := testwait.Receive(t, "the first Start", starts)
	before := p.launch()
	if before.PreparedPod == nil || before.PreparedPod.Sandbox == nil || before.ProcessLocator != nil ||
		before.ProcessGeneration != firstStart.Generation || firstStart.Generation != 1 {
		t.Fatalf("unanswered Start of generation %d left launch %+v, want the original pod bound without a process locator",
			firstStart.Generation, before)
	}
	if ambiguous || refused {
		select {
		case <-reconnected:
		case <-time.After(10 * time.Second):
			t.Fatal("the daemon left the ambiguous refusal on the connection that received Start")
		}
		testwait.Eventually(t, "the reconnected launcher to report its empty account", func() bool {
			_, found, err := pods.FindTaskProcess(ctx, worker, 1)
			return !found && err == nil
		})
	}
	p.nextPacedRead(p.dispatch.asked())
	podUID := before.PreparedPod.Sandbox.PodUID
	if !refused && !timedOut && !scopeEnded {
		held := p.launch()
		if held.BindingID != before.BindingID || held.ProcessGeneration != before.ProcessGeneration || len(starts) != 0 {
			t.Fatalf("a retry while the original pod was alive left launch %+v and sent %d more Start frames", held, len(starts))
		}
		testwait.Eventually(t, "the held launch to owe another paced read", p.w.taskIssues.owesRetry)
		if scopeUnproved {
			p.nextPacedRead(p.dispatch.asked())
			if held := p.launch(); held.BindingID != before.BindingID || held.ProcessGeneration != firstStart.Generation || len(starts) != 0 {
				t.Fatalf("a second failed scope proof changed the launch to %+v or sent another Start", held)
			}
			for range 2 {
				if got := testwait.Receive(t, "a fresh scope proof of the refused launch", proofs); got != firstStart.Generation {
					t.Fatalf("scope proof named generation %d, want %d", got, firstStart.Generation)
				}
			}
			cluster.requireServed(t)
			return
		}

		cluster.mu.Lock()
		cluster.deleteLocked("pods", podName)
		cluster.deleteLocked("sandboxes", podName)
		replacement := cluster.putLocked("sandboxes", podName, suspendedTaskSandbox(podName, "replacement-sandbox", p.issue))
		cluster.reportSuspendedLocked(podName, replacement)
		cluster.mu.Unlock()

		p.nextPacedRead(p.dispatch.asked())
	}
	after := p.launch()
	if after.BindingID != before.BindingID || after.ProcessGeneration != firstStart.Generation+1 ||
		after.ProcessLocator == nil || after.ProcessLocator.Sandbox == nil ||
		(after.ProcessLocator.Sandbox.PodUID == podUID) != (refused || timedOut || scopeEnded) || len(starts) != 1 {
		t.Fatalf("after the paced retry, launch = %+v and new Start frames = %d, want the same binding and one new process, reuse pod %t",
			after, len(starts), refused || timedOut || scopeEnded)
	}
	if scopeEnded || refused {
		if got := testwait.Receive(t, "scope-end proof of the refused launch", proofs); got != firstStart.Generation {
			t.Fatalf("scope proof named generation %d, want %d", got, firstStart.Generation)
		}
	}
	next := <-starts
	c, found, err := p.st.ReadClaim(ctx, worker)
	if next.Generation != after.ProcessGeneration || err != nil || !found || c.Generation != next.Generation || c.Budgets.LaunchFailures != 1 {
		t.Fatalf("the durable claim after retry = %+v, found %t, error %v, successor generation %d; want one charged failure",
			c, found, err, next.Generation)
	}
	p.deliverSettled()
	if len(starts) != 0 {
		t.Fatalf("reconciling after the timed retry sent %d more Start frames", len(starts))
	}
	cluster.requireServed(t)
}

func TestOldLauncherCheckoutRefusalWaitsForScopeProofAcrossDaemonRestart(t *testing.T) {
	t.Parallel()
	for _, scopeEnded := range []bool{false, true} {
		name := "without proof"
		if scopeEnded {
			name = "with proof"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkOldLauncherCheckoutRefusal(t, scopeEnded, false)
		})
	}
	t.Run("authorized retry after last charge", func(t *testing.T) {
		t.Parallel()
		checkOldLauncherCheckoutRefusal(t, true, true)
	})
}

func checkOldLauncherCheckoutRefusal(t *testing.T, scopeEnded, lastCharge bool) {
	t.Helper()
	ctx := t.Context()
	const missingHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const presentHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	repo := ghrepo.MustParse("acme/widgets")
	definition := dispatch.WorkflowTask{ID: "build", Agent: "implementer", Role: "implementer",
		Type: "production", Repository: repo.String(), PullRequest: 41}
	p := newPacedLaunchRig(t, definition, func(snapshot *dispatch.WorkflowSnapshot) {
		snapshot.PullRequests = []dispatch.WorkflowPull{{
			Repository: repo.String(), Number: 41, State: "open", Head: missingHead, Merge: missingHead,
		}}
	})
	if _, err := p.st.OpenTreeLifecycle(ctx, p.project, p.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	board := &oldLauncherCheckoutDispatch{pacedLaunchDispatch: p.dispatch}
	board.change(func() { board.worktree = true })
	attach := func(rig *issueRig, pods *sandbox.Runtime) *workflowRuntime {
		rig.sup.store, rig.sup.deps.Store = p.st, p.st
		rig.sup.deps.Runtime, rig.sup.deps.Specs = pods, recoveredTaskSpecs(t, p.project, repo)
		if lastCharge {
			rig.sup.deps.Limits.LaunchFailures = 1
		}
		return &workflowRuntime{pool: p.st.Pool(), bootStore: p.st, dispatch: board, dispatchProject: "LEGION",
			projectID: p.project, outbox: &outbox{supervisor: rig.sup}, log: quietLogger()}
	}
	run := func(w *workflowRuntime) error {
		snapshot, err := board.WorkflowSnapshot(ctx, p.issue)
		if err != nil {
			return err
		}
		return w.launchSelectedTask(ctx, snapshot, snapshot.Tasks[0])
	}
	worker := mustClaimToken(t, p.issue, claim.RoleImplementer)
	podName := sandbox.SandboxName(worker)
	cluster := newIssueSandboxAPI(suspendedTaskSandbox(podName, "original-sandbox", p.issue))
	cluster.reportSuspensions()
	url := cluster.serve(t)
	opts := issueSandboxOptions(t, p.st, quietLogger())
	opts.BootTimeout, opts.TerminationGrace = 5*time.Second, 100*time.Millisecond
	oldCtx, stopOld := context.WithCancel(ctx)
	defer stopOld()
	pods, err := sandbox.New(oldCtx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	starts := make(chan shimwire.LauncherStart, 3)
	cluster.onPodReady = func(name, uid string, roles map[string]string) {
		if key := roles[string(claim.RoleImplementer)]; key != "" {
			go func() {
				_ = serveImplementerOrders(oldCtx, pods, name, uid, key, starts, implementerOrderPeer{
					refuse: 1, checkoutUnavailable: true, taskWorktrees: true,
				})
			}()
		}
	}
	cluster.run(t)
	if err := run(attach(p.issueRig, pods)); err == nil || errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("the old launcher's checkout refusal returned %v, want a failed Start without absence proof", err)
	}
	first := testwait.Receive(t, "the refused Start", starts)
	before := p.launch()
	if head := shimwire.EnvValue(first.Env, workspace.TaskWorktreeHeadVariable); head != missingHead ||
		first.Generation != 1 || before.ProcessGeneration != 1 || before.PreparedPod == nil ||
		before.EndedAt != nil || before.ProcessLocator != nil || len(board.ended) != 0 {
		t.Fatalf("first Start had head %q and left launch %+v, retirements %v", head, before, board.ended)
	}
	saved, found, err := p.st.ReadClaim(ctx, worker)
	if err != nil || !found || saved.Budgets.LaunchFailures != 1 {
		t.Fatalf("the refusal charged %d launch failures, found claim %t, error %v, want one charge", saved.Budgets.LaunchFailures, found, err)
	}
	stopOld()
	if lastCharge {
		refusal := func() uint64 {
			var generation uint64
			if err := p.st.Pool().QueryRow(ctx, `select checkout_refusal_generation from task_agent_launches
				where binding_id = $1::uuid`, before.BindingID).Scan(&generation); err != nil {
				t.Fatal(err)
			}
			return generation
		}
		if saved.State != supervise.StateExhausted || refusal() != first.Generation {
			t.Fatalf("the last charge left claim %+v and refusal generation %d", saved, refusal())
		}
		releaseTaskBindingAsV51(t, p.st, saved, before)
		saved, found, err = p.st.ReadClaim(ctx, worker)
		if err != nil || !found || saved.State != supervise.StateExhausted || saved.Budgets.LaunchFailures != 1 ||
			refusal() != first.Generation {
			t.Fatalf("reopening left claim %+v with refusal generation %d, found %t, error %v", saved, refusal(), found, err)
		}
		t.Logf("the last charge remained recorded for generation %d on the exhausted claim", first.Generation)
	}
	board.change(func() {
		pull := &board.snapshot.PullRequests[0]
		pull.Head, pull.Merge = presentHead, presentHead
	})
	restarted, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	cluster.mu.Lock()
	cluster.onPodReady = nil
	key := cluster.launcherTokensLocked(podName)[string(claim.RoleImplementer)]
	cluster.mu.Unlock()
	proofs := make(chan uint64, 2)
	var processes atomic.Int32
	var onStart func() error
	if lastCharge {
		onStart = func() error {
			if _, err := startSandboxFixtureProcess(t, false); err != nil {
				return err
			}
			processes.Add(1)
			return nil
		}
	}
	go func() {
		_ = serveImplementerOrders(ctx, restarted, podName, before.PreparedPod.Sandbox.PodUID, key, starts, implementerOrderPeer{
			unprovedScope: !scopeEnded, proofs: proofs, taskWorktrees: true, onStart: onStart,
		})
	}()
	testwait.Eventually(t, "the launcher to reconnect to the restarted daemon with an empty account", func() bool {
		_, found, err := restarted.FindTaskProcess(ctx, worker, first.Generation)
		return !found && err == nil
	})
	rig := newIssueRig(t)
	forward := attach(rig, restarted)
	wantFailures := 1
	if lastCharge {
		m, unpin, found, err := rig.sup.MachineOf(ctx, worker)
		if err != nil || !found {
			t.Fatalf("restore the failed claim for retry: found %t, error %v", found, err)
		}
		defer unpin()
		retry := supervise.TaskRetry{Generation: saved.Generation, StoppedRow: saved.StoppedStartRow,
			Stopped: saved.StopHolds(), By: supervise.AskedByOperator}
		if saved.Pending != nil {
			retry.Launch, retry.Binding = saved.Pending.TaskLaunch, saved.Pending.ID
		}
		if err := m.PrepareTaskRetry(ctx, retry); err != nil {
			t.Fatal(err)
		}
		if c := m.View().Claim; c.State != supervise.StateQueued || c.Budgets.LaunchFailures != 0 {
			t.Fatalf("authorized retry left the claim %+v", c)
		}
		wantFailures = 0
	}
	retryErr := run(forward)
	if generation := testwait.Receive(t, "the restarted daemon to ask for scope proof", proofs); generation != first.Generation {
		t.Fatalf("scope proof named generation %d, want %d", generation, first.Generation)
	}
	after := p.launch()
	current, found, err := p.st.ReadClaim(ctx, worker)
	if err != nil || !found || current.Budgets.LaunchFailures != wantFailures {
		t.Fatalf("recovery left %d launch charges, found claim %t, error %v, want %d", current.Budgets.LaunchFailures, found, err, wantFailures)
	}
	if !scopeEnded {
		if retryErr == nil || after.BindingID != before.BindingID || after.ProcessGeneration != first.Generation ||
			after.EndedAt != nil || after.PreparedPod == nil || after.ProcessLocator != nil || len(starts) != 0 || len(board.ended) != 0 {
			t.Fatalf("without proof, recovery returned %v and left launch %+v, sent %d Starts and retired %v",
				retryErr, after, len(starts), board.ended)
		}
		cluster.requireServed(t)
		return
	}
	if retryErr != nil || len(starts) != 1 {
		t.Fatalf("after proof, recovery returned %v and sent %d Starts, want one successor", retryErr, len(starts))
	}
	next := <-starts
	if head := shimwire.EnvValue(next.Env, workspace.TaskWorktreeHeadVariable); head != presentHead ||
		next.Generation != first.Generation+1 || after.Launch != before.Launch+1 || after.BindingID == before.BindingID ||
		after.ProcessGeneration != next.Generation || after.ProcessLocator == nil ||
		len(board.ended) != 1 || board.ended[0] != before.TaskLaunchProof {
		t.Fatalf("after proof, generation %d started at %q under launch %+v, retirements %v; want one retirement of the old binding and one successor at %s",
			next.Generation, head, after, board.ended, presentHead)
	}
	if lastCharge {
		if err := run(forward); err != nil || len(starts) != 0 || processes.Load() != 1 {
			t.Fatalf("authorized retry left %d additional Start frames and %d successor processes, error %v", len(starts), processes.Load(), err)
		}
		t.Logf("authorized retry sent one Start and created one process at generation %d", next.Generation)
	}
	cluster.requireServed(t)
}

type oldLauncherCheckoutDispatch struct {
	*pacedLaunchDispatch
	dispatch.RunReports
	ended []claim.TaskLaunchProof
}

func (d *oldLauncherCheckoutDispatch) EndTaskCheckoutMismatch(_ context.Context, launch claim.TaskLaunch, proof claim.TaskLaunchProof) (report.Retirement, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	a := &d.snapshot.Attempts[0]
	if launch.Issue != d.snapshot.Issue || launch.Task != a.TaskKey || launch.Attempt != a.ID || proof.TeamRun != a.TeamRun ||
		len(a.Launches) != 1 || a.Launches[0].Number != launch.Launch || a.Launches[0].BindingID != proof.BindingID {
		return report.Retirement{}, fmt.Errorf("unexpected checkout mismatch for %+v with proof %+v", launch, proof)
	}
	a.Launches[0].Retired = true
	d.ended = append(d.ended, proof)
	return report.Retirement{}, nil
}

func suspendedTaskSandbox(name, uid, issue string) map[string]any {
	object := issueSandbox(name, uid, issue, issue)
	object["spec"].(map[string]any)["operatingMode"] = "Suspended"
	return object
}

func recoveredTaskSpecs(t *testing.T, project string, repo ghrepo.Repository) specs {
	t.Helper()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return specs{stateDir: t.TempDir(), project: project, prompts: composer, appOwners: noAppOwners,
		backendFor: func(claim.Role) runtime.Backend { return runtime.BackendClaude },
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		}}
}

func readImplementerOrder(ctx context.Context, pods *sandbox.Runtime, pod, uid, key string, starts chan<- shimwire.LauncherStart) error {
	return serveImplementerOrders(ctx, pods, pod, uid, key, starts, implementerOrderPeer{programs: bothAgentPrograms})
}

var bothAgentPrograms = []string{shimwire.AgentProgramClaudeCode, shimwire.AgentProgramOhMyPi}

func serveImplementerLauncher(ctx context.Context, pods *sandbox.Runtime, pod, uid, key string,
	answer func(shimwire.LauncherStart, *shimwire.Writer) error,
) error {
	return serveImplementerOrders(ctx, pods, pod, uid, key, nil, implementerOrderPeer{programs: bothAgentPrograms, answer: answer})
}

type implementerOrderPeer struct {
	launcherID          string
	state               shimwire.LauncherState
	loseReply           uint64
	refuse              uint64
	refusal             shimwire.StartDisposition
	checkoutUnavailable bool
	refuseOnStop        uint64
	stopped             chan<- uint64
	unprovedScope       bool
	proofs              chan<- uint64
	onStart             func() error
	onConnect           func(*shimwire.Writer)
	taskWorktrees       bool
	programs            []string
	answer              func(shimwire.LauncherStart, *shimwire.Writer) error
	role                claim.Role
}

func serveImplementerOrders(ctx context.Context, pods *sandbox.Runtime, pod, uid, key string, starts chan<- shimwire.LauncherStart, options implementerOrderPeer) error {
	if options.launcherID == "" {
		options.launcherID = "spec-order-test"
	}
	if len(options.programs) == 0 {
		options.programs = []string{shimwire.AgentProgramClaudeCode}
	}
	if options.role == "" {
		options.role = claim.RoleImplementer
	}
	hello := shimwire.LauncherHello{Sandbox: pod, PodUID: uid, Role: string(options.role), Token: key, LauncherID: options.launcherID,
		AgentPrograms: options.programs, SendsReports: true, DispatchTaskStart: true, TaskWorktrees: options.taskWorktrees}
	var handler interface {
		ServeLauncher(net.Conn, *bufio.Reader, *shimwire.Writer)
	}
	var reason string
	for handler == nil {
		handler, _, reason = pods.LauncherResolver()(hello)
		if handler != nil {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("launcher hello refused: %s: %w", reason, ctx.Err())
		case <-time.After(testwait.Poll):
		}
	}
	server, peer := net.Pipe()
	defer server.Close()
	defer peer.Close()
	stop := context.AfterFunc(ctx, func() { _ = peer.Close() })
	defer stop()
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	write := shimwire.NewWriter(peer)
	if err := write.WriteFrame(options.state); err != nil {
		return err
	}
	if options.onConnect != nil {
		options.onConnect(write)
	}
	read := shimwire.NewReader(peer)
	var waiting *shimwire.LauncherStart
	for {
		line, err := read.ReadLine()
		if err != nil {
			return err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return err
		}
		switch command := frame.(type) {
		case shimwire.LauncherStart:
			if err := command.Validate(); err != nil {
				return err
			}
			if options.answer != nil {
				if err := options.answer(command, write); err != nil {
					return err
				}
				continue
			}
			starts <- command
			if options.onStart != nil {
				if err := options.onStart(); err != nil {
					return err
				}
			}
			if command.Generation == options.loseReply {
				return nil
			}
			if command.Generation == options.refuseOnStop {
				waiting = &command
				continue
			}
			if command.Generation == options.refuse {
				if err := write.WriteFrame(shimwire.LauncherStartResult{ID: command.ID, Error: "could not finish Start",
					Disposition: options.refusal, CheckoutUnavailable: options.checkoutUnavailable}); err != nil {
					return err
				}
				continue
			}
			if err := write.WriteFrame(shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation}); err != nil {
				return err
			}
		case shimwire.LauncherRefreshGitHub:
			if err := write.WriteFrame(shimwire.LauncherRefreshGitHubResult{ID: command.ID, OK: true}); err != nil {
				return err
			}
		case shimwire.LauncherLeakCheck:
			if err := write.WriteFrame(shimwire.LauncherLeakCheckResult{ID: command.ID, Index: command.Index, OK: true, Installed: true}); err != nil {
				return err
			}
		case shimwire.LauncherStop:
			if waiting != nil && waiting.Generation == command.Generation {
				refusal := shimwire.LauncherStartResult{ID: waiting.ID, Error: "the report of the run before has no answer yet",
					WaitsFor: "the report of the run before", Disposition: shimwire.StartNotStarted}
				if err := write.WriteFrame(refusal); err != nil {
					return err
				}
				waiting = nil
				options.stopped <- command.Generation
			}
			if command.ProveScope && options.proofs != nil {
				options.proofs <- command.Generation
			}
			if err := write.WriteFrame(shimwire.LauncherStopResult{ID: command.ID, OK: !options.unprovedScope,
				ScopeEnded: command.ProveScope && !options.unprovedScope}); err != nil {
				return err
			}
		}
	}
}

func startSandboxFixtureProcess(t *testing.T, end bool) (int, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestSandboxTaskRecoversAfterDaemonDiesBetweenBindingAndStart$")
	cmd.Env = []string{"LEGION_TEST_SANDBOX_CHILD=1"}
	in, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		return 0, err
	}
	if end {
		_ = in.Close()
		return cmd.Process.Pid, cmd.Wait()
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
	return cmd.Process.Pid, nil
}

const agentPods = `project: LEGION
state_dir: /var/lib/legion
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
bind: 10.0.0.5
daemon_url: http://10.0.0.5:13370
envoy_url: http://envoy-listener.internal.example:9020
nats_urls: [nats://nats.internal.example:4222]
operator_token_file: /var/run/legion/OPERATOR_TOKEN
dispatch_url: https://dispatch.internal.example
dispatch_token_broker: true
projects: {LEGION: {}}
github_apps:
  implement: { app_id: "1", private_key_command: "exit 1" }
  review: { app_id: "2", private_key_command: "exit 1" }
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/example/worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    storage_class: standard
    issue_volume: 1Gi
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    agent_secrets:
      url: https://secrets.internal.example
      token_file: /var/run/legion/agent-secrets-token/token
      exchange_audience: legion-broker-exchange
`

func TestTheConfigurationOrdersTheProgramOfTheImplementersBackend(t *testing.T) {
	t.Parallel()
	for backend, want := range map[string]struct{ program, model string }{
		"claude": {program: shimwire.AgentProgramClaudeCode},
		"omp":    {program: shimwire.AgentProgramOhMyPi, model: runtime.OhMyPiDefaultModel},
	} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			yaml := agentPods + "acp_roles: [implementer]\nworker_backends: {implementer: " + backend + "}\n"
			start := orderOfARole(t, yaml, claim.RoleImplementer, "")
			order := start.Agent
			if order == nil || order.Program != want.program || order.Role != "implementer" || order.RoleType != "implementer" ||
				order.Conversation != "" || order.Model != want.model {
				t.Fatalf("the order is %+v, want a new conversation of %+v for the implementer", order, want)
			}
			if text := start.Files[runtime.SystemPromptFile]; !strings.Contains(text, "`dispatch task start`") || strings.Contains(text, "handoff_complete") {
				t.Error("the role text does not tell the agent to get its task with a command")
			}
			const conversation = "01a2c97f-6971-7421-a771-a933065b12fb"
			if next := orderOfARole(t, yaml, claim.RoleImplementer, conversation).Agent; next == nil || next.Conversation != conversation {
				t.Errorf("the order of a restart is %+v, want it to go on with the conversation %s", next, conversation)
			}
		})
	}
}

// A project whose every role runs on Oh My Pi gives each role by command an order of its own: its text, the
// settings files that role_config_files gives it and no other role's, and the conversation that it has.
func TestTheConfigurationOrdersOhMyPiForEachRole(t *testing.T) {
	t.Parallel()
	title := func(role claim.Role) string {
		return "\n# " + strings.ToUpper(string(role[:1])) + string(role[1:]) + "\n"
	}
	settings := func(role claim.Role) string { return "/var/run/operator/" + string(role) + ".yml" }
	yaml := agentPods + `    pod:
      volumes: [{name: operator, config_map: {name: operator}}]
      volume_mounts: [{volume: operator, mount_path: /var/run/operator}]
acp_roles: [` + runtime.JoinRoles(claim.Roles) + "]\nrole_config_files:\n"
	for _, role := range claim.Roles {
		yaml += fmt.Sprintf("  %s: [%s]\n", role, settings(role))
	}
	for _, role := range claim.Roles {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			start := orderOfARole(t, yaml, role, "")
			order := start.Agent
			if order == nil || order.Program != shimwire.AgentProgramOhMyPi || order.Role != string(role) || order.RoleType != string(role) ||
				order.Conversation != "" || order.Model != runtime.OhMyPiDefaultModel {
				t.Fatalf("the order is %+v, want a new conversation of Oh My Pi for the %s", order, role)
			}
			if got := shimwire.EnvValue(start.Env, "LEGION_ROLE"); got != string(role) {
				t.Errorf("Oh My Pi is told that it is the %q, want the %s: it gets its skills by that name", got, role)
			}
			text := "\n" + start.Files[runtime.SystemPromptFile]
			if !strings.Contains(text, "`dispatch task start`") || strings.Contains(text, "handoff_complete") {
				t.Error("the role text does not tell the agent to get its task with a command")
			}
			for _, other := range claim.Roles {
				if strings.Contains(text, title(other)) != (other == role) {
					t.Errorf("the text of the %s has the part of the %s: %t", role, other, other != role)
				}
			}
			want := filepath.Join(filepath.Dir(order.RoleTextFile), runtime.OMPWorkerSettingsFile) + ":" + settings(role)
			if got := shimwire.EnvValue(start.Env, "PI_CONFIG_FILES"); got != want {
				t.Errorf("the %s reads the settings files %q, want %q", role, got, want)
			}
			const conversation = "01a2c97f-6971-7421-a771-a933065b12fb"
			if next := orderOfARole(t, yaml, role, conversation).Agent; next == nil || next.Conversation != conversation {
				t.Errorf("the order of a restart is %+v, want it to go on with the conversation %s", next, conversation)
			}
		})
	}
}

func orderOfARole(t *testing.T, file string, role claim.Role, conversation string) shimwire.LauncherStart {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legion.yml")
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	var p plan
	if err := prepareAgentRuns(ctx, cfg, &p, st, nil, quietLogger()); err != nil {
		t.Fatal(err)
	}
	composer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.Specs = specs{stateDir: t.TempDir(), project: rig.project, prompts: composer, commandPrompts: composer,
		appOwners: noAppOwners, agentRole: cfg.ACPRole, backendFor: cfg.BackendFor, modelKeyCommand: cfg.ModelKeyCommand,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		}}
	token := mustClaimToken(t, custodyTestIssue, role)
	if _, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	way := nextAgentWay(p.agentProgramOf, rig.rt, token, role)
	startCtx := withTaskLaunch(ctx, taskLaunchSpec{Definition: dispatch.WorkflowTask{ID: "build", Role: string(role)},
		Placement: report.Placement{Repository: "acme/widgets"}, Way: &way})
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: token, Project: rig.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, Role: role, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(startCtx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	calls := rig.rt.CallsOf("Spawn")
	if len(calls) != 1 {
		t.Fatalf("the daemon made %d spawn calls, want one", len(calls))
	}
	spec := calls[0].Spec
	if conversation != "" {
		spec.ResumeSession, spec.Generation = conversation, spec.Generation+1
	}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return true },
		&endRecorder{}, time.Now, quietLogger())
	opts, err := rigSandboxOptions(cfg, *cfg.Runtime.Kubernetes, rig.project, func(string) (string, bool) { return "", false }, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	rest := issueSandboxOptions(t, st, quietLogger())
	opts.Store, opts.StreamURL, opts.Conns, opts.AgentRuns = st, rest.StreamURL, rest.Conns, runs
	opts.Tokens, opts.GitHubBundles, opts.ControllerCredential, opts.GitHubDirs = rest.Tokens, rest.GitHubBundles, rest.ControllerCredential, rest.GitHubDirs
	opts.CacheRepositories = rest.CacheRepositories
	cluster := newIssueSandboxAPI()
	pods, err := sandbox.New(ctx, sandboxRESTConfig(cluster.serve(t)), opts)
	if err != nil {
		t.Fatal(err)
	}
	starts := make(chan shimwire.LauncherStart, 1)
	peerErrors := make(chan error, 1)
	cluster.onPodReady = func(pod, uid string, roles map[string]string) {
		if key := roles[string(role)]; key != "" {
			go func() {
				peerErrors <- serveImplementerOrders(ctx, pods, pod, uid, key, starts, implementerOrderPeer{programs: bothAgentPrograms, role: role})
			}()
		}
	}
	cluster.run(t)
	start := pods.Spawn
	if conversation != "" {
		start = func(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
			return pods.Resume(ctx, nil, spec)
		}
	}
	if _, err := start(startCtx, spec); err != nil {
		select {
		case peerErr := <-peerErrors:
			t.Fatalf("the generated spec's sandbox launch: %v; launcher: %v", err, peerErr)
		default:
			t.Fatal(err)
		}
	}
	cluster.requireServed(t)
	return testwait.Receive(t, "the order of the configured "+string(role), starts)
}
