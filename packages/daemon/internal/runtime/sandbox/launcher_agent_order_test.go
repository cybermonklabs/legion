package sandbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func agentOrderSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := childSpec(t)
	spec.Backend = runtime.BackendClaude
	spec.AgentProgram = shimwire.AgentProgramClaudeCode
	spec.Model = "the-model"
	return spec
}

func TestTheStartOfARunOfTheNewWayOrdersTheAdapterAndNamesItsProgram(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := agentOrderSpec(t)
	const keyCommand = "cat /etc/model-key"
	spec.Secrets[runtime.ClaudeModelKeyCommandSecret] = keyCommand
	l := launchOf(t, r, spec)
	start := launcherCommand(l, r)
	if start.Agent == nil {
		t.Fatal("the start of a run of the new way carries no agent order")
	}
	slot, _ := spec.Claim.Slot()
	order := *start.Agent
	for _, tc := range []struct {
		name      string
		got, want string
	}{
		{name: "program", got: order.Program, want: shimwire.AgentProgramClaudeCode},
		{name: "issue", got: order.Issue, want: spec.Issue},
		{name: "role", got: order.Role, want: string(spec.Role)},
		{name: "role type", got: order.RoleType, want: string(spec.Role)},
		{name: "directory", got: order.Directory, want: l.workspace},
		{name: "executable", got: order.Executable, want: claudeCodeBinary(roleStateHome(slot), spec.Generation)},
		{name: "model", got: order.Model, want: spec.Model},
		{name: "role text file", got: order.RoleTextFile, want: systemPromptPath(spec.Generation)},
		{name: "skill installer", got: order.SkillInstaller, want: skillInstaller},
		{name: "conversation", got: order.Conversation, want: ""},
	} {
		if tc.got != tc.want {
			t.Errorf("the order's %s is %q, want %q", tc.name, tc.got, tc.want)
		}
	}
	pointer := startEnv(start)[runtime.ClaudeModelKeyCommandFileVariable]
	if want := generationDir(spec.Generation) + "/" + runtime.ClaudeModelKeyCommandSecret; pointer != want || start.Files[runtime.ClaudeModelKeyCommandSecret] != keyCommand {
		t.Errorf("the start names the model key command at %q with the text %q, want %q with %q", pointer, start.Files[runtime.ClaudeModelKeyCommandSecret], want, keyCommand)
	}
	if !slices.Equal(order.PluginDirs, []string{claudePluginDir}) {
		t.Errorf("the order names the plugin directories %q, want %q", order.PluginDirs, []string{claudePluginDir})
	}
	if order.NewTries != agentNewTries {
		t.Errorf("the order allows %d new tries after a model error, want %d", order.NewTries, agentNewTries)
	}
	if len(order.ToolServers) != 1 || order.ToolServers[0].Name != claudelaunch.MCPServer ||
		order.ToolServers[0].Command == "" || len(order.ToolServers[0].Args) == 0 {
		t.Errorf("the order names the tool servers %+v, want the one server %s of the MCP document", order.ToolServers, claudelaunch.MCPServer)
	}
	if order.ProviderEnvDir != "" && !r.mountsProviders() {
		t.Errorf("a pod that mounts no provider keys is told the provider directory %q", order.ProviderEnvDir)
	}
	if err := start.Validate(); err != nil {
		t.Fatalf("the built-in implementer's start order was refused: %v", err)
	}
}

func TestEnvoysProgramRunsBesideTheAgentAndItsPluginReceivesNothing(t *testing.T) {
	t.Parallel()
	for _, envoy := range []bool{true, false} {
		t.Run(map[bool]string{true: "a deployment with Envoy", false: "a deployment without Envoy"}[envoy], func(t *testing.T) {
			t.Parallel()
			opts := goldenOptions()
			if !envoy {
				opts.EnvoyURL, opts.NATSURLs = "", nil
			}
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			spec := agentOrderSpec(t)
			slot, _ := spec.Claim.Slot()
			start := launcherCommand(launchOf(t, r, spec), r)
			var beside [][]string
			inbound, socket := "", ""
			if envoy {
				beside, inbound = [][]string{{envoyProgram}}, "off"
				socket = roleStateHome(slot) + "/agent/beside/envoy.sock"
			}
			if got := start.Agent.Beside; !slices.EqualFunc(got, beside, slices.Equal) {
				t.Errorf("beside the agent run %q, want %q", got, beside)
			}
			if got := start.Agent.ToolServers[0].Env["ENVOY_INBOUND"]; got != inbound {
				t.Errorf("the plugin's server has ENVOY_INBOUND=%q, want %q", got, inbound)
			}
			if got := shimwire.EnvValue(start.Env, "ENVOY_AGENT_SOCKET"); got != socket {
				t.Errorf("the envoy command of the agent finds the program at %q, want %q", got, socket)
			}
		})
	}
}

func TestTheStartOfARunOfTheNewWayRunsTheAdapterWithNoShimAndNoResume(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := agentOrderSpec(t)
	spec.ResumeSessionFile = claudeTranscript(claim.RoleImplementer)
	start := launcherCommand(launchOf(t, r, spec), r)
	if start.ResumeFile != "" || start.ResumeSession != "" || start.AgentExecutable != "" {
		t.Errorf("the start of a run of the new way resumes %q/%q and names the executable %q, want none of the three",
			start.ResumeFile, start.ResumeSession, start.AgentExecutable)
	}
	if slices.Contains(start.Argv, "worker-shim") {
		t.Errorf("the argv of a run of the new way starts a worker shim: %q", start.Argv)
	}
	adapter := []string{"/usr/local/bin/node", "/opt/legion/claude-code-acp/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"}
	if got := start.Argv[len(start.Argv)-len(adapter):]; !slices.Equal(got, adapter) {
		t.Errorf("the argv ends with %q, want the adapter %q", got, adapter)
	}
	for _, word := range start.Argv {
		if strings.Contains(word, "--prompt-file") || strings.Contains(word, "--model") {
			t.Errorf("the argv carries a flag of the claude command line: %q", start.Argv)
		}
	}
	if start.Files[runtime.SystemPromptFile] == "" {
		t.Error("the start carries no system prompt file for the role text the order names")
	}
}

func TestAStartOfTodaysWayCarriesNoAgentOrder(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		spec func(*testing.T) runtime.SpawnSpec
	}{
		{name: "a claude role the setting does not name", spec: claudeWorkerSpec},
		{name: "a claude role that resumes", spec: claudeResumeSpec},
		{name: "an oh my pi role", spec: workerSpec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := launcherCommand(launchOf(t, r, tc.spec(t)), r)
			if start.Agent != nil {
				t.Errorf("a start of today's way carries the agent order %+v", *start.Agent)
			}
			if len(start.Argv) < 2 || start.Argv[1] != "worker-shim" {
				t.Errorf("a start of today's way runs %q, want its worker shim", start.Argv)
			}
		})
	}
}

func TestAPodThatMountsProviderKeysTellsTheirDirectoryInTheOrder(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.ProviderKeys = map[string]string{"ANTHROPIC_API_KEY": "anthropic-key"}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !r.mountsProviders() {
		t.Fatal("the runtime of a deployment with provider keys mounts none")
	}
	start := launcherCommand(launchOf(t, r, agentOrderSpec(t)), r)
	if start.Agent == nil || start.Agent.ProviderEnvDir != ProvidersDir {
		t.Fatalf("the order names the provider directory %+v, want %s", start.Agent, ProvidersDir)
	}
}

func TestAnOrderOfTheNewWayIsRefusedForEachRoleButTheImplementer(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range []runtime.SpawnSpec{claudeWorkerSpec(t), rootSpec(t)} {
		spec.Backend, spec.AgentProgram = runtime.BackendClaude, shimwire.AgentProgramClaudeCode
		if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), "the "+string(spec.Role)+" ") {
			t.Errorf("an order of the new way for the %s = %v, want a refusal that names the role", spec.Role, err)
		}
	}
	if _, err := r.prepare(agentOrderSpec(t)); err != nil {
		t.Errorf("an order of the new way for the implementer = %v, want none", err)
	}
}

func TestAnAgentConversationResumesExactlyTheRecordedClaudeSession(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, resume := range []bool{false, true} {
		t.Run(map[bool]string{false: "new session", true: "recorded session"}[resume], func(t *testing.T) {
			spec := agentOrderSpec(t)
			want := ""
			if resume {
				spec.ResumeSessionFile = claudeTranscript(claim.RoleImplementer)
				want = claudeTranscriptID
			}
			start := launcherCommand(launchOf(t, r, spec), r)
			if start.Agent == nil || start.Agent.Conversation != want {
				t.Fatalf("agent order = %+v, want conversation %q", start.Agent, want)
			}
		})
	}
}

func TestAnUnknownAgentConversationUsesTheMissingSessionRestart(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := agentOrderSpec(t)
	spec.Generation = 2
	spec.ResumeSessionFile = claudeTranscript(claim.RoleImplementer)
	session := r.launchers.Accept(spec.Claim, spec.Issue, time.Time{},
		shimwire.LauncherHello{PodUID: "pod-1", LauncherID: "launcher-1", AgentPrograms: []string{shimwire.AgentProgramClaudeCode}})
	launcher, _ := serveLauncherPipe(t, session)
	sendFrame(t, launcher, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: shimwire.LauncherExitConversationUnknown}})
	if _, err := r.launchers.Await(t.Context(), spec.Claim, "pod-1"); err != nil {
		t.Fatal(err)
	}
	prev := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation("pod-1", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", PodUID: "pod-1", Generation: 1, Name: "old-pod", Container: "roles"}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = r.Resume(ctx, &prev, spec)
	if !errors.Is(err, runtime.ErrSessionFileMissing) {
		t.Fatalf("resume after an unknown conversation = %v, want ErrSessionFileMissing so supervision starts a new session", err)
	}
}

const codexThread = "01a2c97f-6971-7421-a771-a933065b12fb"

func codexAgentOptions(t *testing.T) Options {
	t.Helper()
	opts := goldenOptions()
	sandboxed, keeps := opts.Sandbox, opts.IssueVolume
	codexSandboxOptions(&opts)
	opts.Sandbox, opts.IssueVolume = sandboxed, keeps
	opts.ListenerBroker = true
	return opts
}

func codexAgentSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := childSpec(t)
	delete(spec.Secrets, "ENVOY_TOKEN")
	spec.Backend = runtime.BackendCodex
	spec.AgentProgram = shimwire.AgentProgramCodex
	return spec
}

func TestTheStartOfACodexRunOfTheNewWayOrdersItsProgramModelAndToolServer(t *testing.T) {
	t.Parallel()
	r, err := configure(codexAgentOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ selector, model, effort string }{
		"the model of the role":            {"openai/gpt-6.2-sol:xhigh", "gpt-6.2-sol", "xhigh"},
		"the model of the pod environment": {"", "codex-example", ""},
	} {
		t.Run(name, func(t *testing.T) {
			spec := codexAgentSpec(t)
			spec.Model = tc.selector
			l := launchOf(t, r, spec)
			start := launcherCommand(l, r)
			want := shimwire.LauncherAgentOrder{
				Program: shimwire.AgentProgramCodex, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(spec.Role),
				Directory: l.workspace, Executable: "/opt/legion/codex/bin/codex", Model: tc.model, Effort: tc.effort,
				ModelGateway: &shimwire.LauncherModelGateway{URL: "https://models.example/v1", TokenFile: runtime.CodexPodTokenFile},
				RoleTextFile: systemPromptPath(spec.Generation),
				ToolServers: []shimwire.LauncherToolServer{{Name: "envoy", Command: "/usr/local/bin/bun",
					Args: []string{"--no-env-file", "--config=/dev/null", "/opt/legion/codex-envoy/dist/envoy-channel.js", "--host", "codex"},
					Env:  map[string]string{"ENVOY_INBOUND": "off"}}},
				SkillInstaller: skillInstaller, ProviderEnvDir: ProvidersDir, NewTries: agentNewTries, Beside: [][]string{{envoyProgram}},
			}
			if start.Agent == nil || !reflect.DeepEqual(*start.Agent, want) {
				t.Errorf("the order is\n%+v\nwant\n%+v", start.Agent, want)
			}
			adapter := []string{"/usr/local/bin/node", "/opt/legion/codex-acp/node_modules/@agentclientprotocol/codex-acp/dist/index.js"}
			if got := start.Argv[len(start.Argv)-len(adapter):]; !slices.Equal(got, adapter) || slices.Contains(start.Argv, "worker-shim") || slices.Contains(start.Argv, "codex-bridge") {
				t.Errorf("the argv is %q, want Codex's adapter without the shim and the bridge", start.Argv)
			}
			env := startEnv(start)
			if env["OMP_SESSION_STORAGE"] != "sql" || env["OMP_SESSION_SQL_DSN_FILE"] == "" {
				t.Errorf("the start names the sessions database %q by %q, want both: the launcher saves the conversation there", env["OMP_SESSION_STORAGE"], env["OMP_SESSION_SQL_DSN_FILE"])
			}
			for _, bridge := range append(slices.Clone(runtime.CodexRuntimeVariables), "CODEX_HOME") {
				if value, set := env[bridge]; set {
					t.Errorf("the start carries %s=%q of the old way", bridge, value)
				}
			}
			if start.Files[runtime.SystemPromptFile] == "" {
				t.Error("the start carries no role text")
			}
			if start.ResumeFile != "" || start.ResumeSession != "" || start.ResumeSessionID != "" || start.AgentExecutable != "" {
				t.Errorf("the start names a session of the old way: %+v", start)
			}
			if err := start.Validate(); err != nil {
				t.Errorf("the order was refused: %v", err)
			}
		})
	}
}

func ohMyPiAgentSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := childSpec(t)
	spec.Backend, spec.AgentProgram = runtime.BackendOmp, shimwire.AgentProgramOhMyPi
	return spec
}

func TestTheStartOfAnOhMyPiRunOfTheNewWayOrdersOhMyPiItself(t *testing.T) {
	t.Parallel()
	for _, envoy := range []bool{true, false} {
		t.Run(map[bool]string{true: "a deployment with Envoy", false: "a deployment without Envoy"}[envoy], func(t *testing.T) {
			t.Parallel()
			opts := goldenOptions()
			inbound, beside := "off", [][]string{{envoyProgram}}
			if !envoy {
				opts.EnvoyURL, opts.NATSURLs = "", nil
				inbound, beside = "", nil
			}
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			spec := ohMyPiAgentSpec(t)
			l := launchOf(t, r, spec)
			start := launcherCommand(l, r)
			want := shimwire.LauncherAgentOrder{
				Program: shimwire.AgentProgramOhMyPi, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(spec.Role),
				Directory: l.workspace, Executable: r.agent[0], Model: spec.OhMyPiModel(), RoleTextFile: systemPromptPath(spec.Generation),
				SkillInstaller: skillInstaller, NewTries: agentNewTries, Beside: beside,
			}
			if r.mountsProviders() {
				want.ProviderEnvDir = ProvidersDir
			}
			if start.Agent == nil || !reflect.DeepEqual(*start.Agent, want) {
				t.Errorf("the order is\n%+v\nwant\n%+v", start.Agent, want)
			}
			argv := append(slices.Clone(r.agent), "acp", "--extension", envoyPlugin, "--extension", legionPlugin)
			if len(start.Argv) < len(argv) || !slices.Equal(start.Argv[len(start.Argv)-len(argv):], argv) || slices.Contains(start.Argv, "worker-shim") {
				t.Errorf("the argv is %q, want it to end with %q and to have no shim", start.Argv, argv)
			}
			env := startEnv(start)
			for name, value := range map[string]string{
				"OMP_SESSION_STORAGE": "sql", "ENVOY_INBOUND": inbound, runtime.SessionExclusiveVariable: "",
			} {
				if env[name] != value {
					t.Errorf("the start has %s=%q, want %q", name, env[name], value)
				}
			}
			if env["OMP_SESSION_SQL_DSN_FILE"] == "" {
				t.Error("the start names no sessions database, and only there does the launcher read the conversation")
			}
			if overlay := generationDir(spec.Generation) + "/" + runtime.OMPWorkerSettingsFile; !strings.Contains(env[settingsOverlays], overlay) ||
				start.Files[runtime.OMPWorkerSettingsFile] != runtime.OMPWorkerSettingsYAML {
				t.Errorf("the start reads the settings %q, want them with a worker's own (%s)", env[settingsOverlays], overlay)
			}
			if start.ResumeFile != "" || start.ResumeSession != "" || start.ResumeSessionID != "" || start.AgentExecutable != "" {
				t.Errorf("the start names a session of the old way: %+v", start)
			}
			if err := start.Validate(); err != nil {
				t.Errorf("the order was refused: %v", err)
			}
		})
	}
}

func TestAnOhMyPiRunOfTheNewWayGoesOnWithTheConversationOfItsClaim(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	const session = "01a2c97f-6971-7421-a771-a933065b12fb"
	file := "/legion/scratch/state/implementer/omp/agent/sessions/work/2026-12-31T00-41-25-000Z_" + session + ".jsonl"
	for name, tc := range map[string]struct {
		resume func(*runtime.SpawnSpec)
		want   string
	}{
		"a new conversation":                       {func(*runtime.SpawnSpec) {}, ""},
		"a conversation of the new way":            {func(s *runtime.SpawnSpec) { s.ResumeSession = session }, session},
		"a conversation of the old way":            {func(s *runtime.SpawnSpec) { s.ResumeSessionID, s.ResumeSessionFile = session, file }, session},
		"a file of the old way, without its ID":    {func(s *runtime.SpawnSpec) { s.ResumeSessionFile = file }, session},
		"control: the old way names a new one too": {func(s *runtime.SpawnSpec) { s.AgentProgram, s.ResumeSessionFile = "", file }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			spec := ohMyPiAgentSpec(t)
			tc.resume(&spec)
			start := launcherCommand(launchOf(t, r, spec), r)
			if spec.AgentProgram == "" {
				if start.Agent != nil || !slices.Contains(start.Argv, "--resume="+file) {
					t.Errorf("the start of the old way is %q with the order %+v, want the resume of %s", start.Argv, start.Agent, file)
				}
				return
			}
			if start.Agent == nil || start.Agent.Conversation != tc.want {
				t.Errorf("the order is %+v, want the conversation %q", start.Agent, tc.want)
			}
		})
	}
	spec := ohMyPiAgentSpec(t)
	spec.ResumeSessionFile = "/legion/scratch/state/implementer/omp/agent/sessions/work/notes.jsonl"
	if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), spec.ResumeSessionFile) {
		t.Errorf("a start whose conversation has no ID = %v, want a refusal that names %s: a new conversation would lose the old one", err, spec.ResumeSessionFile)
	}
}

func withoutModelToken(opts *Options) {
	opts.Pod.Volumes = slices.DeleteFunc(slices.Clone(opts.Pod.Volumes), func(v corev1.Volume) bool { return v.Name == "model-gateway" })
	opts.Pod.VolumeMounts = slices.DeleteFunc(slices.Clone(opts.Pod.VolumeMounts), func(m corev1.VolumeMount) bool { return m.Name == "model-gateway" })
}

func TestACodexRunOfTheNewWayTakesItsModelKeyFromTheCommand(t *testing.T) {
	t.Parallel()
	const command = "print-the-model-key --audience models.example"
	options := func(o *Options) {
		sandboxed := o.Sandbox
		codexSandboxOptions(o)
		withoutModelToken(o)
		o.Sandbox, o.AgentRuns = sandboxed, orderedAgentRuns{}
	}
	g := newRig(t, nil, withOptions(options))
	g.agentPrograms = []string{shimwire.AgentProgramCodex}
	spec := codexAgentSpec(t)
	if _, err := g.r.prepare(spec); err == nil || !strings.Contains(err.Error(), "model_key_command") || !strings.Contains(err.Error(), runtime.CodexPodTokenFile) {
		t.Fatalf("a launch without a model key: %v, want a refusal that names the command and the projected token", err)
	}
	spec.Secrets[runtime.ClaudeModelKeyCommandSecret] = command
	loc := g.spawn(spec)
	check := func(generation uint64) {
		t.Helper()
		start := lastStart(t, g, spec.Claim)
		file := generationDir(generation) + "/" + runtime.ClaudeModelKeyCommandSecret
		want := &shimwire.LauncherModelGateway{URL: "https://models.example/v1", CommandFile: file}
		if start.Agent == nil || !reflect.DeepEqual(start.Agent.ModelGateway, want) {
			t.Fatalf("the order is %+v, want the gateway %+v", start.Agent, want)
		}
		if start.Files[runtime.ClaudeModelKeyCommandSecret] != command {
			t.Error("the start carries no private file with the command")
		}
		order, err := json.Marshal(start.Agent)
		if err != nil {
			t.Fatal(err)
		}
		for where, text := range map[string]string{
			"order": string(order), "argv": strings.Join(start.Argv, " "), "environment": strings.Join(start.Env, " "),
		} {
			if strings.Contains(text, command) {
				t.Errorf("the start's %s holds the text of the command", where)
			}
		}
	}
	check(spec.Generation)
	if err := g.r.Release(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &loc}); err != nil {
		t.Fatal(err)
	}
	g.launcher(spec.Claim)
	spec = nextGeneration(spec, spec.Generation+1)
	spec.ResumeSession = codexThread
	next, err := g.r.Resume(g.ctx, &loc, spec)
	if err != nil {
		t.Fatalf("a restart in a pod without the token: %v", err)
	}
	if next.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatal("the restart took a new pod, so this test did not read the pod that stands")
	}
	check(spec.Generation)

	old := spec
	old.AgentProgram, old.ResumeSession = "", ""
	r, err := configure(func() Options { o := testOptions(); codexSandboxOptions(&o); withoutModelToken(&o); return o }())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.prepare(old); err == nil || !strings.Contains(err.Error(), runtime.CodexPodTokenFile) || strings.Contains(err.Error(), "model_key_command") {
		t.Errorf("a launch of the old way without the token: %v, want the refusal of today", err)
	}
}

func TestACodexConversationIsOrderedByItsIDAndTheFileOfTheOldWayGoesWithIt(t *testing.T) {
	t.Parallel()
	r, err := configure(codexAgentOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	old := "/legion/scratch/state/implementer/codex/token/1/sessions/2026/12/31/rollout-2026-12-31T00-41-25-" + codexThread + ".jsonl"
	for name, tc := range map[string]struct {
		resume             func(*runtime.SpawnSpec)
		conversation, file string
	}{
		"a new conversation":            {func(*runtime.SpawnSpec) {}, "", ""},
		"a conversation of the new way": {func(s *runtime.SpawnSpec) { s.ResumeSession = codexThread }, codexThread, ""},
		"a conversation of the old way": {func(s *runtime.SpawnSpec) { s.ResumeSessionID, s.ResumeSessionFile = codexThread, old }, codexThread, old},
	} {
		t.Run(name, func(t *testing.T) {
			spec := codexAgentSpec(t)
			tc.resume(&spec)
			start := launcherCommand(launchOf(t, r, spec), r)
			if start.Agent == nil || start.Agent.Conversation != tc.conversation || start.Agent.ConversationFile != tc.file {
				t.Errorf("the order names the conversation %+v, want %q of file %q", start.Agent, tc.conversation, tc.file)
			}
		})
	}
}

func TestACodexRunOfTheNewWayNeedsNoKeptVolumeAndGoesOnInANewPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		sandboxed := o.Sandbox
		codexSandboxOptions(o)
		o.Sandbox, o.AgentRuns = sandboxed, orderedAgentRuns{}
	}))
	spec := codexAgentSpec(t)
	g.agentPrograms = []string{shimwire.AgentProgramCodex}
	loc := g.spawn(spec)
	if kept := g.sandbox(loc.Sandbox.Name); kept == nil || ownsKeptVolume(kept) {
		t.Fatal("the rig's pod keeps its volume, so this test could not see the refusal of a pod that keeps none")
	}
	for _, replaced := range []bool{false, true} {
		old := loc.Sandbox.PodUID
		if err := g.r.Release(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &loc}); err != nil {
			t.Fatal(err)
		}
		if replaced {
			g.recreatePod(loc.Sandbox.Name, old)
		} else {
			g.launcher(spec.Claim)
		}
		spec = nextGeneration(spec, spec.Generation+1)
		spec.ResumeSession = codexThread
		next, err := g.r.Resume(g.ctx, &loc, spec)
		if err != nil {
			t.Fatalf("resume with the pod replaced %t: %v", replaced, err)
		}
		if (next.Sandbox.PodUID != old) != replaced {
			t.Fatalf("the resume runs in pod %s after %s, want a new pod %t", next.Sandbox.PodUID, old, replaced)
		}
		if start := lastStart(t, g, spec.Claim); start.Agent == nil || start.Agent.Conversation != codexThread {
			t.Fatalf("the resume orders %+v, want the conversation %s", start.Agent, codexThread)
		}
		loc = next
	}
}

func TestACodexRunOfTheNewWayWaitsForAPodWithTheConfiguredImage(t *testing.T) {
	t.Parallel()
	options := func(image string) func(*Options) {
		return func(o *Options) {
			sandboxed := o.Sandbox
			codexSandboxOptions(o)
			o.Sandbox, o.AgentRuns = sandboxed, orderedAgentRuns{}
			o.Image = cmp.Or(image, o.Image)
		}
	}
	g := newRig(t, nil, withOptions(options("")))
	spec := codexAgentSpec(t)
	g.agentPrograms = []string{shimwire.AgentProgramCodex}
	loc := g.spawn(spec)
	r := secondRuntime(t, g, options("ghcr.io/example/worker@sha256:"+strings.Repeat("b", 64)))()
	spec = nextGeneration(spec, spec.Generation+1)
	spec.ResumeSession = codexThread
	g.launcher(spec.Claim)
	_, err := r.Resume(g.ctx, &loc, spec)
	var waiting *runtime.AwaitingPodRound
	if !errors.As(err, &waiting) || waiting.Reason != "pod "+loc.Sandbox.Name+" needs the configured worker image before Codex can start" {
		t.Errorf("the start in a pod with another image = %v, want it to wait for the pod's round", err)
	}
}

func TestOnlyTheOldWayOfCodexNeedsAKeptVolumeInAVirtualWorkspace(t *testing.T) {
	t.Parallel()
	opts := codexAgentOptions(t)
	spec, virtual := codexAgentSpec(t), testVirtual()
	virtual.Issues = []string{spec.Issue}
	opts.Sandbox = virtualSandbox(virtual)
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	l := launchOf(t, r, spec)
	if l.virtual == nil {
		t.Fatal("the launch has no virtual workspace, so this test could not see the refusal")
	}
	if err := l.checkIssueVolume(nil); err != nil {
		t.Errorf("the launcher's Codex is refused: %v", err)
	}
	l.spec.AgentProgram = ""
	if err := l.checkIssueVolume(nil); !errors.Is(err, errCodexVolume) {
		t.Errorf("the bridge's Codex = %v, want %v", err, errCodexVolume)
	}
}

// If this regresses, the first start after acp_roles names an implementer can delete the volume that holds the only
// copy of its conversation, and then orders Codex to go on with it.
func TestACodexConversationOfTheOldWayKeepsItsVolumeUntilTheLauncherHasIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ dropped, reset, saved, stays bool }{
		"the volume can be used":                             {stays: true},
		"keep_volume goes in the same step":                  {dropped: true, stays: true},
		"an init container failed on the volume":             {reset: true, stays: true},
		"keep_volume goes after the launcher saved a copy":   {dropped: true, saved: true},
		"an init container failed after it saved a copy":     {reset: true, saved: true},
		"the volume can be used after the launcher saved it": {saved: true, stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(codexSandboxOptions))
			spec := codexAgentSpec(t)
			spec.AgentProgram = ""
			loc := g.spawn(spec)
			held := g.sandbox(loc.Sandbox.Name)
			if held == nil || !ownsKeptVolume(held) {
				t.Fatal("the bridge's Sandbox keeps no volume, so this test could not see its loss")
			}
			if err := g.r.ReplaceIssuePod(g.ctx, spec.Issue, loc.Sandbox.PodUID, stillDue); err != nil {
				t.Fatal(err)
			}
			if tc.reset {
				mark := "workspace-init exited 1 in pod " + loc.Sandbox.PodUID
				if _, err := g.r.annotate(g.ctx, held, map[string]*string{volumeResetAnnotation: &mark}); err != nil {
					t.Fatal(err)
				}
			}
			r := secondRuntime(t, g, func(o *Options) {
				codexSandboxOptions(o)
				o.Sandbox.MicroVM.KeepVolume, o.AgentRuns = !tc.dropped, orderedAgentRuns{}
			})()
			g.agentPrograms = []string{shimwire.AgentProgramCodex}
			first := spec.Generation
			spec = nextGeneration(spec, first+1)
			spec.AgentProgram, spec.CodexHomeGeneration = shimwire.AgentProgramCodex, first
			if tc.saved {
				spec.ResumeSession = codexThread
			} else {
				spec.ResumeSessionID = codexThread
				spec.ResumeSessionFile = "/legion/scratch/state/implementer/codex/" + string(spec.Claim) + "/1/sessions/2026/12/31/rollout-2026-12-31T00-41-25-" + codexThread + ".jsonl"
			}
			g.launcher(spec.Claim)
			_, err := r.Resume(g.ctx, &loc, spec)
			if refused := !tc.saved && (tc.dropped || tc.reset); (err != nil) != refused || refused && !strings.Contains(err.Error(), "its issue volume cannot be reused") {
				t.Errorf("the start is answered with %v, want a refusal: %t", err, refused)
			}
			if now := g.sandbox(loc.Sandbox.Name); (now != nil && now.UID == held.UID) != tc.stays {
				t.Errorf("the Sandbox that owns the volume stays: %t, want %t", !tc.stays, tc.stays)
			}
		})
	}
}

// If this regresses, the start of a tester or a reviewer deletes the only copy of the implementer's conversation.
func TestAnotherRolesStartKeepsTheVolumeOfACodexConversation(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	onVolume := supervise.Claim{
		Token: childToken, Project: testProject, Issue: issue, Role: claim.RoleImplementer, Session: codexThread,
		SessionFile: "/legion/scratch/state/implementer/codex/" + string(childToken) + "/1/sessions/2026/12/31/rollout-2026-12-31T00-41-25-" + codexThread + ".jsonl",
		SessionRun:  supervise.SessionRun{Backend: runtime.BackendCodex},
	}
	inDatabase, ofClaude, ofAnother := onVolume, onVolume, onVolume
	inDatabase.SessionFile = ""
	ofClaude.SessionRun.Backend = runtime.BackendClaude
	ofAnother.Issue = "LEGION-210"
	for name, tc := range map[string]struct {
		dropped, reset, unread bool
		claim                  supervise.Claim
		refused, stays         bool
	}{
		"the volume can be used":                          {claim: onVolume, stays: true},
		"keep_volume goes":                                {claim: onVolume, dropped: true, refused: true, stays: true},
		"an init container failed on the volume":          {claim: onVolume, reset: true, refused: true, stays: true},
		"the claims of the issue cannot be read":          {claim: onVolume, dropped: true, unread: true, refused: true, stays: true},
		"the launcher saved the conversation":             {claim: inDatabase, dropped: true},
		"the conversation is one of Claude Code":          {claim: ofClaude, dropped: true},
		"the conversation belongs to another issue's pod": {claim: ofAnother, dropped: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withOptions(codexSandboxOptions))
			spec := codexAgentSpec(t)
			spec.AgentProgram = ""
			loc := g.spawn(spec)
			held := g.sandbox(loc.Sandbox.Name)
			if held == nil || !ownsKeptVolume(held) {
				t.Fatal("the bridge's Sandbox keeps no volume, so this test could not see its loss")
			}
			if err := g.r.ReplaceIssuePod(g.ctx, spec.Issue, loc.Sandbox.PodUID, stillDue); err != nil {
				t.Fatal(err)
			}
			if tc.reset {
				mark := "workspace-init exited 1 in pod " + loc.Sandbox.PodUID
				if _, err := g.r.annotate(g.ctx, held, map[string]*string{volumeResetAnnotation: &mark}); err != nil {
					t.Fatal(err)
				}
			}
			r := secondRuntime(t, g, func(o *Options) {
				codexSandboxOptions(o)
				o.Sandbox.MicroVM.KeepVolume = !tc.dropped
			})()
			g.store.claims = append(g.store.claims, tc.claim)
			if tc.unread {
				g.store.failIssueClaims(errors.New("the database is away"))
			}
			token, err := claim.NewToken("legion", issue, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			g.launcher(token)
			_, err = r.Spawn(g.ctx, testSpec(t, token, claim.RoleTester, issue))
			if (err != nil) != tc.refused {
				t.Errorf("the tester's start is answered with %v, want a refusal: %t", err, tc.refused)
			}
			if err != nil && tc.refused && !tc.unread {
				for _, want := range []string{string(childToken), "Start that claim first", "--fresh-session"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal %q does not name %q", err, want)
					}
				}
			}
			if now := g.sandbox(loc.Sandbox.Name); (now != nil && now.UID == held.UID) != tc.stays {
				t.Errorf("the Sandbox that owns the volume stays: %t, want %t", !tc.stays, tc.stays)
			}
		})
	}
}

func TestAnUnsupportedAgentProgramIsRefusedBeforeTaskConfirmation(t *testing.T) {
	t.Parallel()
	for _, agent := range []bool{true, false} {
		name := "the new way refuses before confirming"
		if !agent {
			name = "the old way still confirms"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			spec := agentOrderSpec(t)
			if !agent {
				spec.AgentProgram = ""
			}
			g.launcher(spec.Claim)
			var confirmed bool
			refused := errors.New("the task confirmation refused")
			spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
				confirmed = true
				return refused
			}
			_, err := g.r.Spawn(g.ctx, spec)
			if agent {
				if confirmed || err == nil || !strings.Contains(err.Error(), shimwire.AgentProgramClaudeCode) {
					t.Fatalf("unsupported program: confirmed %t, error %v; want refusal before confirmation", confirmed, err)
				}
			} else if !confirmed || !errors.Is(err, refused) {
				t.Fatalf("legacy start: confirmed %t, error %v; want the confirmation refusal", confirmed, err)
			}
			if commands := commandsOf(g.sent(spec.Claim)); commands != "" {
				t.Fatalf("a refused start sent commands %q", commands)
			}
		})
	}
}
