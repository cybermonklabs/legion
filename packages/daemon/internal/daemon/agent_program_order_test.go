package daemon

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
			go func() { peerErrors <- readAgentOrder(ctx, pods, pod, uid, key, claim.RoleImplementer, starts) }()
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

func readAgentOrder(ctx context.Context, pods *sandbox.Runtime, pod, uid, key string, role claim.Role, starts chan<- shimwire.LauncherStart) error {
	return serveAgentLauncher(ctx, pods, pod, uid, key, role, func(start shimwire.LauncherStart, write *shimwire.Writer) error {
		starts <- start
		return write.WriteFrame(shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation})
	})
}

// serveAgentLauncher stands for the launcher of a role in a pod. answer answers each valid start.
func serveAgentLauncher(ctx context.Context, pods *sandbox.Runtime, pod, uid, key string, role claim.Role,
	answer func(shimwire.LauncherStart, *shimwire.Writer) error,
) error {
	hello := shimwire.LauncherHello{Sandbox: pod, PodUID: uid, Role: string(role), Token: key, LauncherID: "spec-order-test",
		AgentPrograms: []string{shimwire.AgentProgramClaudeCode, shimwire.AgentProgramOhMyPi}}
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
			if err := answer(command, write); err != nil {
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
			if text := start.Files[runtime.SystemPromptFile]; !strings.Contains(text, "`dispatch start-task`") || strings.Contains(text, "handoff_complete") {
				t.Error("the role text does not tell the agent to get its task with a command")
			}
			const conversation = "01a2c97f-6971-7421-a771-a933065b12fb"
			if next := orderOfARole(t, yaml, claim.RoleImplementer, conversation).Agent; next == nil || next.Conversation != conversation {
				t.Errorf("the order of a restart is %+v, want it to go on with the conversation %s", next, conversation)
			}
		})
	}
}

// A project whose every role runs on Oh My Pi gives each of them an order of its own: its text, the settings
// files that role_config_files gives it and no other role's, and the conversation that it has.
func TestTheConfigurationOrdersOhMyPiForEachRole(t *testing.T) {
	t.Parallel()
	title := func(role claim.Role) string {
		return "\n# " + strings.ToUpper(string(role[:1])) + string(role[1:]) + "\n"
	}
	settings := func(role claim.Role) string { return "/var/run/operator/" + string(role) + ".yml" }
	yaml := agentPods + `    pod:
      volumes: [{name: operator, config_map: {name: operator}}]
      volume_mounts: [{volume: operator, mount_path: /var/run/operator}]
acp_roles: [` + runtime.JoinRoles(claim.RolesByCommand) + "]\nrole_config_files:\n"
	for _, role := range claim.RolesByCommand {
		yaml += fmt.Sprintf("  %s: [%s]\n", role, settings(role))
	}
	for _, role := range claim.RolesByCommand {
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
			if !strings.Contains(text, "`dispatch start-task`") || strings.Contains(text, "handoff_complete") {
				t.Error("the role text does not tell the agent to get its task with a command")
			}
			for _, other := range claim.RolesByCommand {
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
		appOwners: noAppOwners, agentRole: p.agentProgramRole, backendFor: cfg.BackendFor, modelKeyCommand: cfg.ModelKeyCommand,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		}}
	token := mustClaimToken(t, custodyTestIssue, role)
	if _, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	startCtx := withTaskLaunch(ctx, taskLaunchSpec{Definition: dispatch.WorkflowTask{ID: "build", Role: string(role)},
		Placement: report.Placement{Repository: "acme/widgets"}})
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
			go func() { peerErrors <- readAgentOrder(ctx, pods, pod, uid, key, role, starts) }()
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
