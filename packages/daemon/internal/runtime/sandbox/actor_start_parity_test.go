package sandbox

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	actorParityStream   = "wss://legion.legion.example:443/stream"
	actorParityStreamCA = "/etc/legion/stream/ca.pem"
	actorParityUID      = "5b1f3c9e-7a42-4d1e-9c0b-2e8f6a4d1c37"
	actorParityRoute    = "https://model-token.egress.legion.example"
	actorParityOverlay  = "/etc/legion-operator/role-implementer.yml"
)

var actorStartDifferences = map[string]string{
	"argv --connect":                              "a pod's worker shim dials the daemon's TCP stream; an actor's dials the project's WSS stream",
	"env LEGION_WORKER_STREAM_CA_FILE":            "the CA file that an actor's worker shim trusts for the WSS stream; a pod's shim dials plain TCP",
	"env POD_UID":                                 "a pod's role reads its pod's UID from the downward API, outside the frame; an actor's start names the actor's UID",
	"argv claude plugin layout":                   "a pod's Claude Code argv chooses between the role-scoped and the legacy plugin layout at start (claudePluginSelector); the actor's image holds the role-scoped layout only",
	"argv agent secrets enrollment":               "a pod's worker shim enrolls its role with the pod's projected token file; an actor has no projected token file, so its shim takes none",
	"env AGENT_SECRETS_MACHINE_IDENTITY":          "a pod's role trades its projected identity with the broker; an actor's role has no such identity",
	"env AGENT_SECRETS_MACHINE_TOKEN_FILE":        "a pod's role trades its projected token with the broker; an actor's role has no such token",
	"env " + shimwire.DispatchTokenBrokerVariable: "a pod's role gets its Dispatch credential from the broker; an agent in an actor has no Dispatch login yet",
	"argv codex model credential":                 "a pod's Codex reads the model gateway token that its pod projects; an actor's Codex runs curl on the token route for the actor token",
	"env HOME":                                    "a pod's role takes HOME from the worker image's ENV (docker/worker.Dockerfile), outside the frame; an actor's Oh My Pi start sets it itself, so that Oh My Pi reads its models.yml in the agent directory where the start installs it (actorstart ompPlacing)",
	"env OMP_PROFILE":                             "a pod's role takes OMP_PROFILE from the worker image's ENV, outside the frame; an actor's Oh My Pi start sets it itself, for the same agent directory (actorstart ompPlacing)",
	"env PI_CONFIG_DIR":                           "a pod's container takes PI_CONFIG_DIR from the pod's safety baseline (podsafety), outside the frame; an actor's Oh My Pi start sets it itself, for the same agent directory (actorstart ompPlacing)",
}

// TestAnActorsStartIsAPodsStartButForTheNamedDifferences builds, from one spawn spec and one set of
// settings, the start frame that a pod's launcher runs and the one that an actor's launcher runs,
// for each backend, the controller, an implementer's and a tester's agent program, a role with its
// own overlays and an experiment's arms, and a task with a worktree of its own.
// actorStartDifferences holds each way in which the two frames may differ, with its reason; the
// test fails on any other difference, and on a difference named there that no start shows. The
// goldens of each runtime hold what its own code writes, so they cannot show a rule that one
// runtime lost. A pod's GitHub credential is not in the frame that its spec builds: the runtime
// adds it to the start when it writes the credential for the running pod.
func TestAnActorsStartIsAPodsStartButForTheNamedDifferences(t *testing.T) {
	t.Parallel()
	settings := func(opts *Options) {
		operatorTells(opts, sharedOverlay)
		opts.Pod.Env[runtime.SpendAttributesVariable] = "deployment.environment=staging"
		mountOverlay(opts, "operator-overlay", sharedOverlay, "overlay.yml")
		mountOverlay(opts, "tester-overlay", testerOverlay, "role-tester.yml")
		mountOverlay(opts, "implementer-overlay", actorParityOverlay, "role-implementer.yml")
		mountOverlay(opts, "experiment-overlay", armOverlay, "alpha.yml")
		opts.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {testerOverlay}, claim.RoleImplementer: {actorParityOverlay}}
		opts.ExperimentVariants = alphaArms()
		opts.NativeNATSURLs = []string{"wss://native-nats.legion.example:443"}
	}
	podOpts := goldenOptions()
	settings(&podOpts)
	pods, err := configure(podOpts)
	if err != nil {
		t.Fatal(err)
	}
	codexOpts := goldenOptions()
	codexSandboxOptions(&codexOpts)
	settings(&codexOpts)
	codexPods, err := configure(codexOpts)
	if err != nil {
		t.Fatal(err)
	}
	implementer := func(t *testing.T) runtime.SpawnSpec {
		token, err := claim.AgentToken(testProject, testTree, "implementer")
		if err != nil {
			t.Fatal(err)
		}
		return testSpec(t, token, claim.RoleImplementer, testTree)
	}
	withArms := func(spec runtime.SpawnSpec) runtime.SpawnSpec {
		spec.Variants = alphaArms()
		return spec
	}
	seen := map[string]bool{}
	for _, shape := range []struct {
		name string
		r    *Runtime
		spec func(*testing.T) runtime.SpawnSpec
	}{
		{"an Oh My Pi tester", pods, workerSpec},
		{"an Oh My Pi architect", pods, rootSpec},
		{"an Oh My Pi tester that stamps its commits", pods, trailerSpec},
		{"the controller", pods, controllerSpec},
		{"a Claude Code tester", pods, claudeWorkerSpec},
		{"a Claude Code tester that resumes", pods, claudeResumeSpec},
		{"an agent program", pods, agentOrderSpec},
		{"a tester's agent program", pods, func(t *testing.T) runtime.SpawnSpec {
			spec := claudeWorkerSpec(t)
			spec.AgentProgram = shimwire.AgentProgramClaudeCode
			return spec
		}},
		{"an Oh My Pi tester with its overlays and an experiment's arms", pods, func(t *testing.T) runtime.SpawnSpec { return withArms(workerSpec(t)) }},
		{"a Claude Code tester with its overlays and an experiment's arms", pods, func(t *testing.T) runtime.SpawnSpec { return withArms(claudeWorkerSpec(t)) }},
		{"an Oh My Pi implementer with a task worktree", pods, func(t *testing.T) runtime.SpawnSpec {
			spec := implementer(t)
			spec.TaskWorktree = &runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(spec.Issue, "plan/step-1"), Revision: "0123456789abcdef0123456789abcdef01234567"}
			return spec
		}},
		{"a Codex implementer with its overlays and an experiment's arms", codexPods, func(t *testing.T) runtime.SpawnSpec {
			spec := withArms(implementer(t))
			spec.Backend = runtime.BackendCodex
			delete(spec.Secrets, "ENVOY_TOKEN")
			return spec
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			spec := shape.spec(t)
			l := launchOf(t, shape.r, spec)
			pod := launcherCommand(l, shape.r)
			actor, err := actorstart.Frame(actorInputOf(shape.r, l, spec))
			if err != nil {
				t.Fatalf("actorstart.Frame = %v", err)
			}
			for _, difference := range startDifferences(pod, actor) {
				seen[difference.name] = true
				if _, named := actorStartDifferences[difference.name]; !named {
					t.Errorf("%s: %s", difference.name, difference.detail)
				}
			}
		})
	}
	for _, name := range slices.Sorted(maps.Keys(actorStartDifferences)) {
		if !seen[name] {
			t.Errorf("actorStartDifferences names %q, which no start shows: drop it", name)
		}
	}
}

func actorInputOf(r *Runtime, l launch, spec runtime.SpawnSpec) actorstart.Input {
	in := actorstart.Input{
		Spec: spec, Project: spec.Project, ActorUID: actorParityUID, StopGrace: r.terminationGrace,
		Connect: actorParityStream, StreamCAFile: actorParityStreamCA, Workspace: l.workspace,
		Legion: r.tools.Legion, GH: r.tools.GH, Agent: r.agent, Setup: r.setup,
		BootTimeout: r.bootTimeout, RegistrationIntervals: r.registrationIntervals,
		DaemonURL: r.daemonURL, EnvoyURL: r.envoyURL, NATSURLs: r.natsURLs, NativeNATSURLs: r.nativeNATSURLs, DispatchURL: r.dispatchURL,
		GitHubOwner: l.gitHubDefault, LeakCheck: r.leakCheck, SessionDSNFile: r.sessionDSNFile(l),
		RoleConfigFiles: r.roleConfigFiles, OMPRules: l.ompRules,
		ModelToken: actorstart.ModelToken{Route: actorParityRoute},
	}
	for _, entry := range r.operatorEnv() {
		in.Operator = append(in.Operator, entry.Name+"="+entry.Value)
	}
	if r.mountsProviders() {
		in.ProviderEnvDir, in.ProviderSecrets = ProvidersDir, r.providersSecrets
	}
	if l.enrolls(r) {
		in.AgentSecretsURL, in.AgentSecretsKeyDir = r.agentSecrets.URL, AgentSecretsKeyDir
	}
	switch {
	case l.runsClaude():
		in.Session = l.claude.session
	case l.runsCodex():
		in.Codex = actorstart.Codex{BaseURL: l.codex.base, Model: r.pod.Env[runtime.CodexModelVariable]}
	default:
		in.Session = l.omp.session
	}
	return in
}

type startDifference struct{ name, detail string }

func startDifferences(pod, actor shimwire.LauncherStart) []startDifference {
	var found []startDifference
	differ := func(name, format string, args ...any) {
		found = append(found, startDifference{name: name, detail: fmt.Sprintf(format, args...)})
	}
	podArgv, actorArgv := slices.Clone(pod.Argv), slices.Clone(actor.Argv)
	if connect := slices.Index(podArgv, connectFlag); connect >= 0 && connect+1 < len(podArgv) {
		at := slices.Index(actorArgv, connectFlag)
		if at >= 0 && at+1 < len(actorArgv) && podArgv[connect+1] != actorArgv[at+1] {
			differ("argv --connect", "pod %s, actor %s", podArgv[connect+1], actorArgv[at+1])
			podArgv[connect+1], actorArgv[at+1] = "<stream>", "<stream>"
		}
	}
	if selector := slices.Index(podArgv, claudePluginSelector); selector >= 2 && selector+5 < len(podArgv) {
		if n, err := strconv.Atoi(podArgv[selector+5]); err == nil && selector+6+n <= len(podArgv) {
			podArgv = slices.Concat(podArgv[:selector-2], podArgv[selector+6:selector+6+n])
			differ("argv claude plugin layout", "the pod chooses a plugin layout at start")
		}
	}
	for _, flag := range []string{"--agent-secrets-key-dir", "--pod-token-file", "--" + shimwire.AgentSecretsBinFlag} {
		if at := slices.Index(podArgv, flag); at >= 0 && at+1 < len(podArgv) && !slices.Contains(actorArgv, flag) {
			podArgv = slices.Delete(podArgv, at, at+2)
			differ("argv agent secrets enrollment", "the pod's shim takes %s", flag)
		}
	}
	if runsCodexBridge(podArgv) && runsCodexBridge(actorArgv) {
		podCodex, actorCodex := codexCredentialArgs(podArgv), codexCredentialArgs(actorArgv)
		if !slices.Equal(podCodex, actorCodex) {
			differ("argv codex model credential", "pod %q, actor %q", podCodex, actorCodex)
			podArgv, actorArgv = withoutCodexCredential(podArgv), withoutCodexCredential(actorArgv)
		}
	}
	if !slices.Equal(podArgv, actorArgv) {
		differ("argv", "pod %q\nactor %q", podArgv, actorArgv)
	}
	podEnv, actorEnv := startEnv(pod), startEnv(actor)
	names := maps.Clone(podEnv)
	maps.Copy(names, actorEnv)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		podValue, inPod := podEnv[name]
		actorValue, inActor := actorEnv[name]
		if inPod != inActor || podValue != actorValue {
			differ("env "+name, "pod %q (%t), actor %q (%t)", podValue, inPod, actorValue, inActor)
		}
	}
	if !maps.Equal(pod.Files, actor.Files) {
		differ("files", "pod %q, actor %q", slices.Sorted(maps.Keys(pod.Files)), slices.Sorted(maps.Keys(actor.Files)))
	}
	pod.Argv, actor.Argv, pod.Env, actor.Env, pod.Files, actor.Files = nil, nil, nil, nil, nil, nil
	if !reflect.DeepEqual(pod, actor) {
		differ("frame", "pod %+v\nactor %+v", pod, actor)
	}
	return found
}

func runsCodexBridge(argv []string) bool { return slices.Contains(argv, "legion-codex") }

func codexCredentialArgs(argv []string) []string {
	at := slices.Index(argv, "legion-codex")
	if at < 2 || at+3 >= len(argv) {
		return nil
	}
	return []string{argv[at-1], argv[at+1], argv[at+3]}
}

func withoutCodexCredential(argv []string) []string {
	out := slices.Clone(argv)
	at := slices.Index(out, "legion-codex")
	if at < 2 || at+3 >= len(out) {
		return out
	}
	out[at-1], out[at+1], out[at+3] = "<codex script>", "<codex configuration>", "<codex credential file>"
	return out
}
