package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
	t.Parallel()
	for _, answer := range []string{"absent", "alive", "uncertain", "replaced", "legacy_absent", "legacy_unread", "adopt"} {
		t.Run(answer, func(t *testing.T) {
			legacy := answer == "legacy_absent" || answer == "legacy_unread"
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
			const task = "build"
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
			saved := supervise.Claim{Token: token, Project: r.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
				Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1, NativeTaskStartBinding: launch.BindingID}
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
			launchCtx, crash := context.WithCancel(ctx)
			defer crash()
			pods, err := sandbox.New(launchCtx, sandboxRESTConfig(url), opts)
			if err != nil {
				t.Fatal(err)
			}
			starts := make(chan shimwire.LauncherStart, 2)
			peerDone := make(chan error, 1)
			cluster.onPodReady = func(name, uid string, roles map[string]string) {
				if token := roles[string(claim.RoleImplementer)]; token != "" {
					go func() { peerDone <- readImplementerOrder(launchCtx, pods, name, uid, token, starts) }()
				}
			}
			cluster.run(t)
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
					if legacy {
						err = st.BindTaskProcess(ctx, launch, loc.Sandbox.Generation)
					} else {
						err = st.BindPreparedTaskPod(ctx, launch, loc)
					}
					if err != nil {
						return err
					}
					original = loc
					crash()
					testwait.Receive(t, "the original launcher connection to close at the crash", peerDone)
					return launchCtx.Err()
				},
			}
			_, err = pods.Spawn(launchCtx, spec)
			if err == nil || !errors.Is(err, context.Canceled) || original.Sandbox == nil || original.Sandbox.PodUID == "" || len(starts) != 0 {
				t.Fatalf("want a crash after binding the original pod and before Start, got location %+v, Start frames %d, error %v", original, len(starts), err)
			}
			before, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
			if err != nil || before.ProcessGeneration != saved.Generation || before.ProcessLocator != nil || before.BindingID != launch.BindingID {
				t.Fatalf("the crash left launch %+v, error %v, want the bound and unlocated generation", before, err)
			}
			if legacy && before.PreparedPod != nil {
				t.Fatalf("a binding from before the upgrade has a prepared pod: %+v", before.PreparedPod)
			}
			if !legacy && (before.PreparedPod == nil || before.PreparedPod.Sandbox == nil ||
				*before.PreparedPod.Sandbox != *original.Sandbox) {
				t.Fatalf("the bound launch recorded prepared pod %+v, want %+v", before.PreparedPod, original.Sandbox)
			}
			var refusals int
			if err := st.Pool().QueryRow(ctx, `select count(*) from processed_events
				where source = 'task-start-refusal' and event_id = $1`, launch.BindingID+":1").Scan(&refusals); err != nil || refusals != 0 {
				t.Fatalf("the crash left %d refusal receipts, error %v, want none", refusals, err)
			}
			if original.Sandbox.Name != podName {
				t.Fatalf("the prepared pod is %s, want %s", original.Sandbox.Name, podName)
			}
			cluster.mu.Lock()
			cluster.onPodReady = nil
			var replacementUID string
			switch answer {
			case "absent", "legacy_absent":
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
			connect := func(name, uid string, roles map[string]string) {
				if key := roles[string(claim.RoleImplementer)]; key != "" {
					go func() { _ = readImplementerOrder(ctx, restarted, name, uid, key, starts) }()
				}
			}
			if answer == "alive" {
				cluster.mu.Lock()
				roles := cluster.launcherTokensLocked(podName)
				cluster.mu.Unlock()
				connect(podName, original.Sandbox.PodUID, roles)
				testwait.Eventually(t, "the original launcher to report an empty run", func() bool {
					_, found, err := restarted.FindTaskProcess(ctx, token, saved.Generation)
					return err == nil && !found
				})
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
			boot := supervision{supervisor: r.sup, runtime: restarted, log: quietLogger()}
			_, recoveryErr := boot.recoverUnfinishedTaskProcess(ctx, m, true)
			after, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
			if err != nil || after.BindingID != before.BindingID {
				t.Fatalf("recovery changed the reservation: before %+v, after %+v, error %v", before, after, err)
			}
			switch answer {
			case "alive", "uncertain", "legacy_unread":
				if recoveryErr == nil || after.ProcessGeneration != before.ProcessGeneration ||
					m.View().Claim.State != supervise.StateLaunching || len(starts) != 0 {
					t.Fatalf("%s original pod: generation %d, state %s, Start frames %d, recovery error %v; want the original generation held",
						answer, after.ProcessGeneration, m.View().Claim.State, len(starts), recoveryErr)
				}
			default:
				if after.ProcessGeneration != 0 || after.PreparedPod != nil || recoveryErr != nil ||
					m.View().Claim.State != supervise.StateQueued {
					t.Fatalf("%s original pod: generation %d, state %s, recovery error %v; want same binding available for retry",
						answer, after.ProcessGeneration, m.View().Claim.State, recoveryErr)
				}
			}
			if answer == "absent" {
				cluster.mu.Lock()
				replacement := cluster.putLocked("sandboxes", podName, suspended("replacement-sandbox"))
				cluster.reportSuspendedLocked(podName, replacement)
				cluster.onPodReady = connect
				cluster.mu.Unlock()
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
				for range 2 {
					if err := workflow.launchSelectedTask(ctx, snapshot, slot); err != nil {
						t.Fatalf("retry the recovered launch: %v", err)
					}
				}
				retried, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
				if err != nil || retried.BindingID != launch.BindingID || retried.ProcessGeneration != saved.Generation+1 ||
					retried.ProcessLocator == nil || retried.ProcessLocator.Sandbox == nil ||
					retried.ProcessLocator.Sandbox.PodUID == original.Sandbox.PodUID || len(starts) != 1 {
					t.Fatalf("after two reads the same launch = %+v with %d Start frames, error %v; want one Start in a new pod",
						retried, len(starts), err)
				}
				if start := <-starts; start.Generation != saved.Generation+1 {
					t.Fatalf("the only Start is generation %d, want %d", start.Generation, saved.Generation+1)
				}
			}
			cluster.requireServed(t)
		})
	}
}

func TestSandboxRetriesAnUnansweredStartAfterItsPodDisappears(t *testing.T) {
	t.Parallel()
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
	cluster.onPodReady = func(name, uid string, roles map[string]string) {
		if key := roles[string(claim.RoleImplementer)]; key != "" {
			go func() { _ = serveImplementerOrders(ctx, pods, name, uid, key, starts, 1) }()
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
	firstErr := testwait.Receive(t, "the Sandbox's unanswered Start to return", settled)
	if firstErr == nil || errors.Is(firstErr, runtime.ErrNoProcessStarted) || errors.Is(firstErr, runtime.ErrTaskPreparation) {
		t.Fatalf("the first launch returned %v, want the ambiguous error after Start is sent", firstErr)
	}
	firstStart := testwait.Receive(t, "the Start whose reply was lost", starts)
	before := p.launch()
	if before.PreparedPod == nil || before.PreparedPod.Sandbox == nil || before.ProcessLocator != nil ||
		before.ProcessGeneration != firstStart.Generation || firstStart.Generation != 1 {
		t.Fatalf("unanswered Start of generation %d left launch %+v, want the original pod bound without a process locator",
			firstStart.Generation, before)
	}
	p.nextPacedRead(p.dispatch.asked())
	held := p.launch()
	if held.BindingID != before.BindingID || held.ProcessGeneration != before.ProcessGeneration || len(starts) != 0 {
		t.Fatalf("a retry while the original pod was alive left launch %+v and sent %d more Start frames", held, len(starts))
	}
	testwait.Eventually(t, "the held launch to owe another paced read", p.w.taskIssues.owesRetry)

	cluster.mu.Lock()
	cluster.deleteLocked("pods", podName)
	cluster.deleteLocked("sandboxes", podName)
	replacement := cluster.putLocked("sandboxes", podName, suspendedTaskSandbox(podName, "replacement-sandbox", p.issue))
	cluster.reportSuspendedLocked(podName, replacement)
	cluster.mu.Unlock()

	p.nextPacedRead(p.dispatch.asked())
	after := p.launch()
	if after.BindingID != before.BindingID || after.ProcessGeneration != firstStart.Generation+1 ||
		after.ProcessLocator == nil || after.ProcessLocator.Sandbox == nil ||
		after.ProcessLocator.Sandbox.PodUID == before.PreparedPod.Sandbox.PodUID || len(starts) != 1 {
		t.Fatalf("after the original pod disappeared, launch = %+v and new Start frames = %d, want the same binding and one new process",
			after, len(starts))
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
	return serveImplementerOrders(ctx, pods, pod, uid, key, starts, 0)
}

func serveImplementerOrders(ctx context.Context, pods *sandbox.Runtime, pod, uid, key string, starts chan<- shimwire.LauncherStart, loseReply uint64) error {
	hello := shimwire.LauncherHello{Sandbox: pod, PodUID: uid, Role: "implementer", Token: key, LauncherID: "spec-order-test",
		AgentPrograms: []string{shimwire.AgentProgramClaudeCode}}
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
	if err := write.WriteFrame(shimwire.LauncherState{}); err != nil {
		return err
	}
	read := shimwire.NewReader(peer)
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
			starts <- command
			if command.Generation == loseReply {
				return nil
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
			if err := write.WriteFrame(shimwire.LauncherStopResult{ID: command.ID, OK: true}); err != nil {
				return err
			}
		}
	}
}
