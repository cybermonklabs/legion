package actorstart_test

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/omprules"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	testProject    = "legion"
	testIssue      = "LEGION-208"
	testActorUID   = "5b1f3c9e-7a42-4d1e-9c0b-2e8f6a4d1c37"
	testSession    = "5f0c5a34-2b56-4d0e-9a53-6a1f0c1f7a10"
	testCodexID    = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	testTokenRoute = "https://model-token.egress.legion.example"
	testTokenCA    = "/etc/legion/egress/ca.pem"
	testChecker    = "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	testOverlays   = "/etc/legion/operator-settings.yml"
	testStream     = "wss://legion.legion.example:443/stream"
	testStreamCA   = "/etc/legion/stream/ca.pem"
	testTesterOwn  = "/etc/legion/roles/tester.yml"
	testArmFile    = "/etc/legion/arm-on.yml"
)

var testRepository = ghrepo.MustParse("sjawhar/legion-smoke")

func issueSpec(t *testing.T, role claim.Role, backend runtime.Backend) runtime.SpawnSpec {
	t.Helper()
	token, err := claim.NewToken(testProject, testIssue, role)
	if err != nil {
		t.Fatal(err)
	}
	spec := promptedSpec(t, token, role)
	spec.Tree, spec.Issue, spec.Backend = testIssue, testIssue, backend
	spec.Repository, spec.DefaultBranch = testRepository, "main"
	return spec
}

func controllerSpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	return promptedSpec(t, claim.ControllerToken(testProject), claim.RoleController)
}

func promptedSpec(t *testing.T, token claim.Token, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	rolePrompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(rolePrompt, []byte("You are the "+string(role)+".\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return runtime.SpawnSpec{
		Claim: token, Project: testProject, Role: role, Generation: 1, BootToken: "boot-" + string(token) + "-g1",
		Env:     map[string]string{"JJ_USER": "legion-implement[bot]"},
		Secrets: map[string]string{"ENVOY_TOKEN": "envoy-bearer"},
		Prompt: runtime.PromptParts{RolePromptPaths: []string{rolePrompt},
			Addressing: "Legion addressing: your role topic is `notifications.role." + string(token) + "`."},
	}
}

func input(t *testing.T, spec runtime.SpawnSpec) actorstart.Input {
	t.Helper()
	in := actorstart.Input{
		Spec: spec, Project: testProject,
		ActorUID: testActorUID, StopGrace: 45 * time.Second, Connect: testStream, StreamCAFile: testStreamCA,
		Session: testSession, Legion: "/opt/legion/bin/legion", GH: "/usr/local/bin/gh", GitHubOwner: "sjawhar",
		BootTimeout: 120 * time.Second, RegistrationIntervals: 3,
		DaemonURL: "https://legion.legion.example", EnvoyURL: "https://envoy.legion.example",
		NATSURLs: []string{"wss://nats.legion.example:443"}, DispatchURL: "https://dispatch.legion.example",
		ProviderEnvDir: "/var/run/legion/providers", ProviderSecrets: []string{"ANTHROPIC_API_KEY"},
		SessionDSNFile: "/var/run/legion/session-store/dsn",
		LeakCheck:      leakguard.Setting{Repository: ghrepo.MustParse("sjawhar/leak-check"), ManifestSHA256: testChecker},
		Operator: []string{"LEGION_OPERATOR_NOTE=actors", "PI_CONFIG_FILES=" + testOverlays,
			"OTEL_RESOURCE_ATTRIBUTES=deployment.environment=staging"},
		RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {testTesterOwn}},
		OMPRules:        true,
		Codex:           actorstart.Codex{BaseURL: "https://models.legion.example/v1", Model: "openai/gpt-5.5"},
		ModelToken:      actorstart.ModelToken{Route: testTokenRoute, CAFile: testTokenCA},
		OMPModels:       testOMPModels(t),
	}
	if spec.Role != claim.RoleController {
		workspace, err := rolestart.WorkspaceDir(spec.Repository, spec.Issue)
		if err != nil {
			t.Fatal(err)
		}
		in.Workspace = workspace
	}
	return in
}

func frameOf(t *testing.T, in actorstart.Input) shimwire.LauncherStart {
	t.Helper()
	frame, err := actorstart.Frame(in)
	if err != nil {
		t.Fatalf("Frame = %v", err)
	}
	return frame
}

func agentArgv(t *testing.T, frame shimwire.LauncherStart) []string {
	t.Helper()
	at := slices.Index(frame.Argv, "--")
	if at < 0 {
		t.Fatalf("the start's argv %q has no -- before the agent's argv", frame.Argv)
	}
	return frame.Argv[at+1:]
}

func flagValue(t *testing.T, argv []string, flag string) string {
	t.Helper()
	at := slices.Index(argv, flag)
	if at < 0 || at+1 >= len(argv) {
		t.Fatalf("the argv %q has no value after %s", argv, flag)
	}
	return argv[at+1]
}

func hasVariable(env []string, name string) bool {
	return slices.ContainsFunc(env, func(pair string) bool { return strings.HasPrefix(pair, name+"=") })
}

// A role in an actor is told what it serves by the variables a pod's role gets: an issue's role its
// tree, issue, trailer, role, generation and project, and the controller LEGION_CONTROLLER=1 and no
// tree, issue or workspace. POD_UID is the actor's UID, which launcherconn and `legion ci-file`
// take as the pod's. XDG_STATE_HOME is the state home of the slot, where the actor's launcher lists
// the saved reports. As in a pod, gh reads the owner's files in the gh directory that the launcher
// fills, an issue's uv keeps its Pythons and cache on the volume, the role runs the operator's leak
// check, reads each provider secret by its _FILE, and its spend attributes name its issue, role and
// repository after the operator's own.
func TestAnActorStartTellsTheRoleWhatItServes(t *testing.T) {
	t.Parallel()
	tester := issueSpec(t, claim.RoleTester, runtime.BackendOmp)
	tester.IssueTrailer = "LEGION-207"
	tester.Generation = 4
	every := map[string]string{
		"POD_UID": testActorUID, "GH_CONFIG_DIR": "/var/run/legion/gh/sjawhar",
		"LEGION_GH_OWNERS_DIR": "/var/run/legion/gh", "LEGION_GH_PATH": "/usr/local/bin/gh",
		"PUBLIC_LEAK_CHECK": "/legion/scratch/leak-check/public-leak-check.sh", "LEGION_LEAK_CHECKER_MANIFEST_SHA256": testChecker,
		"ANTHROPIC_API_KEY_FILE": "/var/run/legion/providers/ANTHROPIC_API_KEY",
	}
	for _, tc := range []struct {
		name   string
		spec   runtime.SpawnSpec
		want   map[string]string
		absent []string
	}{
		{"an issue's tester", tester, map[string]string{
			"LEGION_TREE": testIssue, "LEGION_ISSUE": testIssue, "LEGION_ISSUE_TRAILER": "LEGION-207",
			"LEGION_ROLE": "tester", "LEGION_GENERATION": "4", "LEGION_PROJECT": testProject,
			"LEGION_WORKSPACE":      "/legion/workspaces/sjawhar/legion-smoke/legion-208",
			"XDG_STATE_HOME":        launcher.RoleStateHome("tester"),
			"UV_PYTHON_INSTALL_DIR": "/legion/uv/python/legion-208", "UV_CACHE_DIR": "/legion/uv/cache", "UV_LINK_MODE": "copy",
			"OTEL_RESOURCE_ATTRIBUTES": "deployment.environment=staging,legion.issue=LEGION-208,legion.role=tester,legion.repository=sjawhar%2Flegion-smoke",
		}, []string{"LEGION_CONTROLLER"}},
		{"the controller", controllerSpec(t), map[string]string{
			"LEGION_CONTROLLER": "1", "LEGION_ROLE": "controller", "LEGION_GENERATION": "1", "LEGION_PROJECT": testProject,
			"XDG_STATE_HOME":           launcher.RoleStateHome("controller"),
			"OTEL_RESOURCE_ATTRIBUTES": "deployment.environment=staging,legion.role=controller",
		}, []string{"LEGION_TREE", "LEGION_ISSUE", "LEGION_ISSUE_TRAILER", "LEGION_WORKSPACE", "UV_PYTHON_INSTALL_DIR", "UV_CACHE_DIR"}},
	} {
		maps.Copy(tc.want, every)
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frame := frameOf(t, input(t, tc.spec))
			for name, want := range tc.want {
				if got := shimwire.EnvValue(frame.Env, name); got != want {
					t.Errorf("%s=%q, want %q", name, got, want)
				}
			}
			for _, name := range tc.absent {
				if hasVariable(frame.Env, name) {
					t.Errorf("the start sets %s=%q, want no such variable", name, shimwire.EnvValue(frame.Env, name))
				}
			}
			for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_HOST"} {
				if value := shimwire.EnvValue(frame.Env, name); !hasVariable(frame.Env, name) || value != "" {
					t.Errorf("the start sets %s=%q (%t), want it set empty so that it does not win over gh's files",
						name, value, hasVariable(frame.Env, name))
				}
			}
		})
	}
}

// The worker shim in an actor dials the input's worker stream with the generation's boot token,
// which the launcher writes from the frame's files, and waits the input's stop grace, config
// worker_stop_timeout_seconds, before it ends the agent.
func TestAnActorsShimTakesTheInputsStreamAndStopGrace(t *testing.T) {
	t.Parallel()
	for _, grace := range []time.Duration{45 * time.Second, 90 * time.Second} {
		in := input(t, issueSpec(t, claim.RoleTester, runtime.BackendOmp))
		in.StopGrace = grace
		frame := frameOf(t, in)
		if got := flagValue(t, frame.Argv, "--stop-grace"); got != grace.String() {
			t.Errorf("--stop-grace %s, want the input's stop grace %s", got, grace)
		}
		if got := flagValue(t, frame.Argv, "--connect"); got != in.Connect {
			t.Errorf("--connect %s, want the input's worker stream %s", got, in.Connect)
		}
		if got, want := flagValue(t, frame.Argv, "--boot-token-file"), actorstart.BootTokenFile(1); got != want {
			t.Errorf("--boot-token-file %s, want %s", got, want)
		}
		if got := frame.Files[filepath.Base(actorstart.BootTokenFile(1))]; got != in.Spec.BootToken {
			t.Errorf("the boot token file holds %q, want the spec's boot token %q", got, in.Spec.BootToken)
		}
	}
}

// Codex's model client in an actor runs curl on the token route's /v1/actor-token over HTTPS,
// trusting the route's CA file where the input names one. It reads no credential file: the start
// passes none ($3 is empty), so it leaves out the check for one, and nothing runs /bin/cat.
func TestAnActorsCodexAsksTheTokenRouteForItsModelToken(t *testing.T) {
	t.Parallel()
	for _, ca := range []string{testTokenCA, ""} {
		in := input(t, issueSpec(t, claim.RoleImplementer, runtime.BackendCodex))
		in.ModelToken.CAFile = ca
		argv := agentArgv(t, frameOf(t, in))
		if len(argv) < 7 || argv[0] != "/bin/sh" || argv[3] != "legion-codex" {
			t.Fatalf("the Codex start's argv is %q, want the Codex startup shell", argv)
		}
		script, config, file := argv[2], argv[4], argv[6]
		args := `args = ["--fail", "--silent", "--show-error", "--proto", "=https", "--max-redirs", "0", "--max-time", "10", `
		if ca != "" {
			args += `"--cacert", "` + ca + `", `
		}
		args += `"` + testTokenRoute + `/v1/actor-token"]`
		for _, want := range []string{"[model_providers.legion.auth]\ncommand = \"/usr/bin/curl\"\n" + args + "\n"} {
			if !strings.Contains(config, want) {
				t.Errorf("CA file %q: the Codex configuration does not hold\n%s\nit is:\n%s", ca, want, config)
			}
		}
		if ca == "" && strings.Contains(config, "--cacert") {
			t.Errorf("a start with no CA file passes --cacert: %s", config)
		}
		if strings.Contains(config, "/bin/cat") || strings.Contains(script, "/bin/cat") {
			t.Errorf("CA file %q: the Codex start still reads its credential with /bin/cat", ca)
		}
		if file != "" {
			t.Errorf("CA file %q: the Codex start names the credential file %q, want none", ca, file)
		}
		if strings.Contains(script, "readable gateway credential file") {
			t.Errorf("CA file %q: the Codex start checks for a credential file it does not have", ca)
		}
	}
}

// An agent program in an actor starts as a pod's does: the launcher warms the CodeGraph index of its
// workspace and tries a run again as often as a pod's, and Claude Code's plugin delivers Envoy's
// messages. Envoy's own program beside the agent waits for legion #17681, which puts it in the
// image, so the order names nothing beside the agent and the plugin is not told to stop delivering.
func TestAnActorsAgentProgramStartsAsAPodsDoes(t *testing.T) {
	t.Parallel()
	spec := issueSpec(t, claim.RoleImplementer, runtime.BackendClaude)
	spec.AgentProgram = shimwire.AgentProgramClaudeCode
	frame := frameOf(t, input(t, spec))
	if frame.Agent == nil {
		t.Fatal("the agent program's start has no agent order")
	}
	if got := shimwire.EnvValue(frame.Env, shimwire.WarmCodegraphEnv); got != "1" {
		t.Errorf("%s=%q, want 1: the launcher warms no CodeGraph index for the agent", shimwire.WarmCodegraphEnv, got)
	}
	if frame.Agent.NewTries != launcherconn.AgentNewTries {
		t.Errorf("the order tries a run %d times, want a pod's %d", frame.Agent.NewTries, launcherconn.AgentNewTries)
	}
	if len(frame.Agent.Beside) != 0 {
		t.Errorf("the order runs %q beside the agent, which the image does not hold", frame.Agent.Beside)
	}
	for _, server := range frame.Agent.ToolServers {
		if value, set := server.Env["ENVOY_INBOUND"]; set {
			t.Errorf("tool server %s is told ENVOY_INBOUND=%s, and nothing else delivers Envoy's messages", server.Name, value)
		}
	}
	if hasVariable(frame.Env, "ENVOY_AGENT_SOCKET") {
		t.Errorf("the start names ENVOY_AGENT_SOCKET=%s for a program that does not run", shimwire.EnvValue(frame.Env, "ENVOY_AGENT_SOCKET"))
	}
}

// Every Oh My Pi role in an actor, the controller too, gets Oh My Pi's worker settings as its first
// overlay, before the operator's and the role's own, so that those files win over them; and, where
// the actor's launcher writes nested files, the rules of package omprules as an extension. A Claude
// Code role keeps the operator's overlays and its own, and a Codex role, which reads none, gets none.
func TestAnActorsOhMyPiRoleGetsItsSettingsFirstAndItsRules(t *testing.T) {
	t.Parallel()
	settings := actorstart.GenerationDir(1) + "/" + runtime.OMPWorkerSettingsFile
	rules := actorstart.GenerationDir(1) + "/" + omprules.Dir
	for _, tc := range []struct {
		name     string
		spec     runtime.SpawnSpec
		rules    bool
		overlays string
	}{
		{"an issue's tester", issueSpec(t, claim.RoleTester, runtime.BackendOmp), true, settings + ":" + testOverlays + ":" + testTesterOwn},
		{"the controller", controllerSpec(t), true, settings + ":" + testOverlays},
		{"a launcher that writes no nested files", issueSpec(t, claim.RoleTester, runtime.BackendOmp), false, settings + ":" + testOverlays + ":" + testTesterOwn},
		{"a Claude Code role", issueSpec(t, claim.RoleTester, runtime.BackendClaude), false, testOverlays + ":" + testTesterOwn},
		{"a Codex role", issueSpec(t, claim.RoleImplementer, runtime.BackendCodex), false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := input(t, tc.spec)
			omp := runtime.Of(tc.spec.Backend) == runtime.BackendOmp
			in.OMPRules = tc.rules || !omp
			frame := frameOf(t, in)
			if got := shimwire.EnvValue(frame.Env, "PI_CONFIG_FILES"); got != tc.overlays {
				t.Errorf("PI_CONFIG_FILES=%q, want %q", got, tc.overlays)
			}
			if got, held := frame.Files[runtime.OMPWorkerSettingsFile]; held != omp || omp && got != runtime.OMPWorkerSettingsYAML {
				t.Errorf("the start's files hold the worker settings %t (%q), want %t", held, got, omp)
			}
			for name, body := range omprules.Files() {
				if got, held := frame.Files[name]; held != tc.rules || tc.rules && got != body {
					t.Errorf("the start's files hold the rule %s %t, want %t", name, held, tc.rules)
				}
			}
			argv := agentArgv(t, frame)
			at := slices.Index(argv, rules)
			if extension := at > 0 && argv[at-1] == "--extension"; extension != tc.rules {
				t.Errorf("the agent's argv loads the rules %s as an extension %t, want %t: %q", rules, extension, tc.rules, argv)
			}
			if tc.rules && at > slices.Index(argv, "--model") {
				t.Errorf("the agent's argv names the rules after --model: %q", argv)
			}
		})
	}
}

// Frame refuses an input that would build a start no actor can run, and says what is wrong with it.
func TestAnActorStartRefusesAnInputNoActorCanRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		backend runtime.Backend
		change  func(*actorstart.Input)
		want    string
	}{
		{"an actor with no UID", runtime.BackendOmp, func(in *actorstart.Input) { in.ActorUID = "" }, "names no actor UID"},
		{"no stop grace", runtime.BackendOmp, func(in *actorstart.Input) { in.StopGrace = 0 }, "stop grace 0s is not positive"},
		{"a spec of another project", runtime.BackendOmp, func(in *actorstart.Input) { in.Spec.Project = "other" },
			`names the project "other", and the actor serves the project "legion"`},
		{"no project", runtime.BackendOmp, func(in *actorstart.Input) { in.Project = "" }, "names no project"},
		{"no worker stream", runtime.BackendOmp, func(in *actorstart.Input) { in.Connect = "" }, "no worker stream"},
		{"a worker stream off the transport's path", runtime.BackendOmp, func(in *actorstart.Input) {
			in.Connect = "wss://legion.legion.example/legion/v1/worker"
		}, "is not one the worker shim dials"},
		{"a worker stream over plain TCP", runtime.BackendClaude, func(in *actorstart.Input) {
			in.Connect = "tcp://legion-daemon.legion.svc:13371"
		}, "is not one the worker shim dials"},
		{"no worker stream CA file", runtime.BackendCodex, func(in *actorstart.Input) { in.StreamCAFile = "" }, `worker stream's CA file "" is not an absolute path`},
		{"a task start in a pod other than its actor", runtime.BackendOmp, func(in *actorstart.Input) { in.Spec.TaskPodUID = "team-pod-uid" }, "its spec starts it in the selected pod team-pod-uid, and it runs in actor"},
		{"an Oh My Pi start with no session store", runtime.BackendOmp, func(in *actorstart.Input) { in.SessionDSNFile = "" }, "session store's DSN file"},
		{"a Claude Code start with no session store", runtime.BackendClaude, func(in *actorstart.Input) { in.SessionDSNFile = "" }, "session store's DSN file"},
		{"a Responses gateway over http", runtime.BackendCodex, func(in *actorstart.Input) { in.Codex.BaseURL = "http://models.legion.example/v1" }, "is not an https URL"},
		{"a Codex tester", runtime.BackendCodex, func(in *actorstart.Input) { in.Spec.Role = claim.RoleTester }, "does not run on"},
		{"a sub-owner's agent program", runtime.BackendClaude, func(in *actorstart.Input) {
			in.Spec.Role, in.Spec.AgentProgram = claim.RoleSubOwner, shimwire.AgentProgramClaudeCode
		}, "the sub-owner reads no task of its own from Dispatch"},
		{"a spec that sets GH_TOKEN", runtime.BackendOmp, func(in *actorstart.Input) { in.Spec.Env["GH_TOKEN"] = "ghs_x" }, "Env sets GH_TOKEN, which the runtime sets itself"},
		{"a spec that sets POD_UID", runtime.BackendOmp, func(in *actorstart.Input) { in.Spec.Env["POD_UID"] = "x" }, "Env sets POD_UID, which the runtime sets itself"},
		{"a spec that sets OMP_PROFILE", runtime.BackendOmp, func(in *actorstart.Input) { in.Spec.Env["OMP_PROFILE"] = "work" }, "Env sets OMP_PROFILE, which the runtime sets itself"},
		{"a spec that sets HOME", runtime.BackendOmp, func(in *actorstart.Input) { in.Spec.Env["HOME"] = "/root" }, "Env sets HOME, which the runtime sets itself"},
		{"a spec that sets LEGION_ROLE", runtime.BackendClaude, func(in *actorstart.Input) { in.Spec.Env["LEGION_ROLE"] = "architect" }, "Env sets LEGION_ROLE, which the runtime sets itself"},
		{"a spec that names no role prompt", runtime.BackendOmp, func(in *actorstart.Input) { in.Spec.Prompt.RolePromptPaths = nil }, "no role prompt"},
		{"a relative legion", runtime.BackendOmp, func(in *actorstart.Input) { in.Legion = "legion" }, `"legion" is not an absolute path`},
		{"no gh", runtime.BackendOmp, func(in *actorstart.Input) { in.GH = "" }, `gh executable "" is not an absolute path`},
		{"an issue role with no workspace", runtime.BackendOmp, func(in *actorstart.Input) { in.Workspace = "" }, "has no workspace"},
		{"no boot token", runtime.BackendOmp, func(in *actorstart.Input) { in.Spec.BootToken = "" }, "no boot token"},
		{"a secret named as the boot token file", runtime.BackendOmp, func(in *actorstart.Input) {
			in.Spec.Secrets = map[string]string{"LEGION_BOOT_TOKEN": "x"}
		}, "secret LEGION_BOOT_TOKEN is a file the start writes itself"},
		{"a secret named as the model routes file", runtime.BackendOmp, func(in *actorstart.Input) {
			in.Spec.Secrets = map[string]string{"omp-models.yml": "x"}
		}, "secret omp-models.yml is a file the start writes itself"},
		{"Oh My Pi model routes with no token route", runtime.BackendOmp, func(in *actorstart.Input) { in.ModelToken.Route = "" },
			"its Oh My Pi model routes: the model gateway's token route"},
		{"a fresh Claude Code start with no session", runtime.BackendClaude, func(in *actorstart.Input) { in.Session = "" }, "a fresh start needs the input's Session"},
		{"a token route over http", runtime.BackendCodex, func(in *actorstart.Input) { in.ModelToken.Route = "http://model-token.legion.example" }, "is not an https origin"},
		{"a token route with a path", runtime.BackendCodex, func(in *actorstart.Input) { in.ModelToken.Route = testTokenRoute + "/v1" }, "is not an https origin"},
		{"a relative CA file", runtime.BackendCodex, func(in *actorstart.Input) { in.ModelToken.CAFile = "ca.pem" }, `CA file "ca.pem" is not an absolute path`},
		{"a broker with no key directory", runtime.BackendOmp, func(in *actorstart.Input) { in.AgentSecretsURL = "https://cipher.legion.example" },
			"a role that enrolls needs both"},
		{"a key directory with no broker", runtime.BackendOmp, func(in *actorstart.Input) { in.AgentSecretsKeyDir = "/var/run/legion/agent-secrets" },
			"a role that enrolls needs both"},
		{"a relative key directory", runtime.BackendOmp, func(in *actorstart.Input) {
			in.AgentSecretsURL, in.AgentSecretsKeyDir = "https://cipher.legion.example", "agent-secrets"
		}, `broker key directory "agent-secrets" is not a clean absolute path`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := input(t, issueSpec(t, claim.RoleImplementer, tc.backend))
			tc.change(&in)
			if frame, err := actorstart.Frame(in); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Frame = %+v, %v; want a refusal that says %q", frame.Argv, err, tc.want)
			}
		})
	}
}

// A role in an actor that enrolls with the secrets broker is told the broker and the directory of
// its broker key as a pod's enrolled role is told them, AGENT_SECRETS_URL and AGENT_SECRETS_KEY_DIR,
// for every backend, and its shim gets the three flags that a pod's enrolled shim renews its
// enrollment with: that key directory, the pod's projected token path, which the actor's launcher
// keeps the actor token for Cipher at, and the worker image's agent-secrets. A start whose input
// names no broker tells neither and gives no such flag; an agent program runs no shim, so gets none.
func TestAnActorsRoleIsToldTheSecretsBrokerItEnrollsWith(t *testing.T) {
	t.Parallel()
	enrollment := []string{"--agent-secrets-key-dir", "--pod-token-file", "--" + shimwire.AgentSecretsBinFlag}
	given := func(argv []string) []string {
		return slices.DeleteFunc(slices.Clone(enrollment), func(flag string) bool { return !slices.Contains(argv, flag) })
	}
	for _, backend := range []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude, runtime.BackendCodex} {
		in := input(t, issueSpec(t, claim.RoleImplementer, backend))
		frame := frameOf(t, in)
		if env := frame.Env; hasVariable(env, "AGENT_SECRETS_URL") || hasVariable(env, "AGENT_SECRETS_KEY_DIR") {
			t.Errorf("%s: a start whose input names no broker sets AGENT_SECRETS_URL=%q, AGENT_SECRETS_KEY_DIR=%q, want neither",
				backend, shimwire.EnvValue(env, "AGENT_SECRETS_URL"), shimwire.EnvValue(env, "AGENT_SECRETS_KEY_DIR"))
		}
		if flags := given(frame.Argv); len(flags) != 0 {
			t.Errorf("%s: a start whose input names no broker gives its shim %s, want no enrollment flag", backend, flags)
		}
		in.AgentSecretsURL, in.AgentSecretsKeyDir = "https://cipher.legion.example:8443", "/var/run/legion/agent-secrets"
		frame = frameOf(t, in)
		env := frame.Env
		if got := shimwire.EnvValue(env, "AGENT_SECRETS_URL"); got != in.AgentSecretsURL {
			t.Errorf("%s: AGENT_SECRETS_URL=%q, want the input's broker %q", backend, got, in.AgentSecretsURL)
		}
		if got := shimwire.EnvValue(env, "AGENT_SECRETS_KEY_DIR"); got != in.AgentSecretsKeyDir {
			t.Errorf("%s: AGENT_SECRETS_KEY_DIR=%q, want the input's key directory %q", backend, got, in.AgentSecretsKeyDir)
		}
		if flags := given(frame.Argv); len(flags) != len(enrollment) {
			t.Fatalf("%s: an enrolled start gives its shim %s of %s; the shim takes all three or none", backend, flags, enrollment)
		}
		if got := flagValue(t, frame.Argv, "--agent-secrets-key-dir"); got != in.AgentSecretsKeyDir {
			t.Errorf("%s: --agent-secrets-key-dir %q, want the input's key directory %q", backend, got, in.AgentSecretsKeyDir)
		}
		if got := flagValue(t, frame.Argv, "--pod-token-file"); got != "/var/run/legion/agent-secrets-token/token" {
			t.Errorf("%s: --pod-token-file %q, want a pod's projected token path, where the launcher keeps the actor token for Cipher", backend, got)
		}
		if got := flagValue(t, frame.Argv, "--"+shimwire.AgentSecretsBinFlag); got != "/opt/legion/bin/agent-secrets" {
			t.Errorf("%s: --%s %q, want the worker image's agent-secrets", backend, shimwire.AgentSecretsBinFlag, got)
		}
	}
	spec := issueSpec(t, claim.RoleImplementer, runtime.BackendClaude)
	spec.AgentProgram = shimwire.AgentProgramClaudeCode
	program := input(t, spec)
	program.AgentSecretsURL, program.AgentSecretsKeyDir = "https://cipher.legion.example:8443", "/var/run/legion/agent-secrets"
	if flags := given(frameOf(t, program).Argv); len(flags) != 0 {
		t.Errorf("an agent program, which runs no shim, is given %s", flags)
	}
}

// An enrolled role's clients trade the actor token for their Dispatch token at Cipher's token
// exchange, as a pod's role trades its projected token (sandbox manifest): its start tells
// cipher-client's AGENT_SECRETS_MACHINE_IDENTITY=oidc, since the actor token is a JWT, and
// AGENT_SECRETS_MACHINE_TOKEN_FILE, the file where the actor's launcher keeps the actor token for
// Cipher's audience and the one its shim reads, and under the daemon's dispatch_token_broker
// DISPATCH_TOKEN_BROKER=1, for every backend and the controller. A broker and a machine identity are
// what envoy-client's brokerRouteConfigured counts as a traded route. A start that does not enroll
// is told none of them, one whose daemon brokers no Dispatch token no DISPATCH_TOKEN_BROKER, and a
// spec may set none of them itself. The control is a start with no trade variables: the enrolled
// start then names no machine identity, and the test fails there.
func TestAnEnrolledActorRoleTradesTheActorTokenForItsDispatchToken(t *testing.T) {
	t.Parallel()
	trade := []string{"AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_TOKEN_FILE", shimwire.DispatchTokenBrokerVariable}
	for _, tc := range []struct {
		name string
		spec runtime.SpawnSpec
	}{
		{"an Oh My Pi tester", issueSpec(t, claim.RoleTester, runtime.BackendOmp)},
		{"a Claude Code tester", issueSpec(t, claim.RoleTester, runtime.BackendClaude)},
		{"a Codex implementer", issueSpec(t, claim.RoleImplementer, runtime.BackendCodex)},
		{"the controller", controllerSpec(t)},
	} {
		in := input(t, tc.spec)
		in.DispatchBroker = true
		for _, name := range trade {
			if env := frameOf(t, in).Env; hasVariable(env, name) {
				t.Errorf("%s: a start that does not enroll sets %s=%q, want none", tc.name, name, shimwire.EnvValue(env, name))
			}
		}
		in.AgentSecretsURL, in.AgentSecretsKeyDir, in.DispatchBroker = "https://cipher.legion.example:8443", "/var/run/legion/agent-secrets", false
		frame := frameOf(t, in)
		if got := shimwire.EnvValue(frame.Env, "AGENT_SECRETS_MACHINE_IDENTITY"); got != "oidc" {
			t.Errorf("%s: AGENT_SECRETS_MACHINE_IDENTITY=%q, want oidc: the actor token is a JWT", tc.name, got)
		}
		if got := shimwire.EnvValue(frame.Env, "AGENT_SECRETS_MACHINE_TOKEN_FILE"); got != actorstart.PodTokenFile {
			t.Errorf("%s: AGENT_SECRETS_MACHINE_TOKEN_FILE=%q, want %s, where the launcher keeps the actor token for Cipher", tc.name, got, actorstart.PodTokenFile)
		}
		if hasVariable(frame.Env, shimwire.DispatchTokenBrokerVariable) {
			t.Errorf("%s: a start whose daemon brokers no Dispatch token sets %s", tc.name, shimwire.DispatchTokenBrokerVariable)
		}
		in.DispatchBroker = true
		if got := shimwire.EnvValue(frameOf(t, in).Env, shimwire.DispatchTokenBrokerVariable); got != "1" {
			t.Errorf("%s: %s=%q, want 1 under dispatch_token_broker", tc.name, shimwire.DispatchTokenBrokerVariable, got)
		}
		for _, name := range trade {
			owned := in
			owned.Spec.Env = map[string]string{name: "spec"}
			if _, err := actorstart.Frame(owned); err == nil {
				t.Errorf("%s: a spec that sets %s itself was taken, want it refused: the start sets it", tc.name, name)
			}
		}
	}
}

// Each start of an actor's role that runs the worker shim hands it a --connect that the shim's own
// parser takes as a WSS stream, the one the launcher dials, and the CA file the shim trusts for it in
// LEGION_WORKER_STREAM_CA_FILE. Only an agent program runs no shim, and it is told no such file.
func TestEveryShimStartOfAnActorDialsAStreamTheShimTakes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		spec runtime.SpawnSpec
	}{
		{"an Oh My Pi tester", issueSpec(t, claim.RoleTester, runtime.BackendOmp)},
		{"a Claude Code tester", issueSpec(t, claim.RoleTester, runtime.BackendClaude)},
		{"a Codex implementer", issueSpec(t, claim.RoleImplementer, runtime.BackendCodex)},
		{"the controller", controllerSpec(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frame := frameOf(t, input(t, tc.spec))
			network, address, err := shim.ParseAddress(flagValue(t, frame.Argv, "--connect"))
			if err != nil || network != "wss" || address != testStream {
				t.Errorf("shim.ParseAddress(--connect) = %q, %q, %v; want wss and %s", network, address, err, testStream)
			}
			if got := shimwire.EnvValue(frame.Env, transport.CAFileEnv); got != testStreamCA {
				t.Errorf("%s=%q, want the input's stream CA file %s", transport.CAFileEnv, got, testStreamCA)
			}
		})
	}
	program := issueSpec(t, claim.RoleImplementer, runtime.BackendClaude)
	program.AgentProgram = shimwire.AgentProgramClaudeCode
	if frame := frameOf(t, input(t, program)); hasVariable(frame.Env, transport.CAFileEnv) {
		t.Errorf("an agent program, which runs no shim, is told %s=%s", transport.CAFileEnv, shimwire.EnvValue(frame.Env, transport.CAFileEnv))
	}
}

// A role in an actor names its settings overlays as a pod's does: the operator's, then the role's own
// (config role_config_files), then each experiment arm's. Its spend attributes report the arms the
// start carries and no other. Codex reads no overlays, so a Codex start names none, and it carries
// and reports only the arms that need no file.
func TestAnActorsRoleNamesItsOwnAndItsArmsOverlaysAfterTheOperators(t *testing.T) {
	t.Parallel()
	arms := []runtime.Variant{
		{Experiment: "memory", Name: "on", ConfigFiles: []string{testArmFile}, MemoryBlock: true},
		{Experiment: "review", Name: "strict"},
	}
	settings := actorstart.GenerationDir(1) + "/" + runtime.OMPWorkerSettingsFile
	spent := "deployment.environment=staging,legion.issue=LEGION-208,legion.role="
	for _, tc := range []struct {
		name       string
		role       claim.Role
		backend    runtime.Backend
		overlays   string
		attributes string
	}{
		{"an Oh My Pi tester", claim.RoleTester, runtime.BackendOmp, settings + ":" + testOverlays + ":" + testTesterOwn + ":" + testArmFile,
			spent + "tester,legion.repository=sjawhar%2Flegion-smoke,legion.arms=memory%3Aon%2Creview%3Astrict"},
		{"a Claude Code tester", claim.RoleTester, runtime.BackendClaude, testOverlays + ":" + testTesterOwn + ":" + testArmFile,
			spent + "tester,legion.repository=sjawhar%2Flegion-smoke,legion.arms=memory%3Aon%2Creview%3Astrict"},
		{"a Codex implementer", claim.RoleImplementer, runtime.BackendCodex, "",
			spent + "implementer,legion.repository=sjawhar%2Flegion-smoke,legion.arms=review%3Astrict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := issueSpec(t, tc.role, tc.backend)
			spec.Variants = arms
			frame := frameOf(t, input(t, spec))
			if got := shimwire.EnvValue(frame.Env, "PI_CONFIG_FILES"); got != tc.overlays || (tc.overlays == "") == hasVariable(frame.Env, "PI_CONFIG_FILES") {
				t.Errorf("PI_CONFIG_FILES=%q (%t), want %q", got, hasVariable(frame.Env, "PI_CONFIG_FILES"), tc.overlays)
			}
			if got := shimwire.EnvValue(frame.Env, runtime.SpendAttributesVariable); got != tc.attributes {
				t.Errorf("%s=%q, want %q", runtime.SpendAttributesVariable, got, tc.attributes)
			}
		})
	}
}

// A task that has a worktree of its own starts there, as in a pod: the start tells the actor's
// launcher the worktree's name, its revision and the repository's default branch, so that the
// launcher opens it; LEGION_WORKSPACE stays the issue's, and an agent program runs in the task's
// worktree.
func TestAnActorsTaskStartsInItsOwnWorktree(t *testing.T) {
	t.Parallel()
	task := &runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(testIssue, "plan/step-1"), Revision: "0123456789abcdef0123456789abcdef01234567"}
	issueWorkspace := "/legion/workspaces/sjawhar/legion-smoke/legion-208"
	shimmed := issueSpec(t, claim.RoleImplementer, runtime.BackendOmp)
	shimmed.TaskWorktree = task
	program := issueSpec(t, claim.RoleImplementer, runtime.BackendClaude)
	program.AgentProgram, program.TaskWorktree = shimwire.AgentProgramClaudeCode, task
	for name, spec := range map[string]runtime.SpawnSpec{"an Oh My Pi implementer": shimmed, "an agent program": program} {
		frame := frameOf(t, input(t, spec))
		for variable, want := range map[string]string{
			workspace.TaskWorktreeNameVariable: task.Name, workspace.TaskWorktreeHeadVariable: task.Revision,
			workspace.TaskDefaultBranchVariable: "main", "LEGION_WORKSPACE": issueWorkspace,
		} {
			if got := shimwire.EnvValue(frame.Env, variable); got != want {
				t.Errorf("%s: %s=%q, want %q", name, variable, got, want)
			}
		}
	}
	frame := frameOf(t, input(t, program))
	want, err := workspace.TaskDir(issueWorkspace, task.Name)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Agent == nil || frame.Agent.Directory != want || want == issueWorkspace {
		t.Errorf("the agent program runs in %+v, want the task's worktree %s", frame.Agent, want)
	}
	plain := frameOf(t, input(t, issueSpec(t, claim.RoleImplementer, runtime.BackendOmp)))
	for _, variable := range []string{workspace.TaskWorktreeNameVariable, workspace.TaskWorktreeHeadVariable, workspace.TaskDefaultBranchVariable} {
		if hasVariable(plain.Env, variable) {
			t.Errorf("a start with no task worktree sets %s=%s", variable, shimwire.EnvValue(plain.Env, variable))
		}
	}
}

// A provider's secret that the spec also names as a secret of its own is read from the providers'
// directory alone, as in a pod: the generation's files leave it out, and its _FILE names the
// providers' file.
func TestAProviderSecretThatTheSpecAlsoNamesIsReadFromTheProviders(t *testing.T) {
	t.Parallel()
	spec := issueSpec(t, claim.RoleTester, runtime.BackendOmp)
	spec.Secrets["ANTHROPIC_API_KEY"] = "sk-from-the-spec"
	frame := frameOf(t, input(t, spec))
	if got, held := frame.Files["ANTHROPIC_API_KEY"]; held {
		t.Errorf("the generation's files hold ANTHROPIC_API_KEY=%q, which the providers' directory holds", got)
	}
	var pointers []string
	for _, pair := range frame.Env {
		if strings.HasPrefix(pair, "ANTHROPIC_API_KEY_FILE=") {
			pointers = append(pointers, pair)
		}
	}
	if want := []string{"ANTHROPIC_API_KEY_FILE=/var/run/legion/providers/ANTHROPIC_API_KEY"}; !slices.Equal(pointers, want) {
		t.Errorf("the start names %q, want %q", pointers, want)
	}
	if got := frame.Files["ENVOY_TOKEN"]; got != "envoy-bearer" {
		t.Errorf("the generation's files hold ENVOY_TOKEN=%q, want the spec's own secret", got)
	}
}

// A spec's Env may set no variable that an actor's start sets itself, as a pod's may not: Frame
// refuses each one that the starts of every backend, the controller, an agent program and a task
// with a worktree of its own set.
func TestAnActorStartRefusesASpecThatSetsAVariableOfTheStart(t *testing.T) {
	t.Parallel()
	program := issueSpec(t, claim.RoleImplementer, runtime.BackendClaude)
	program.AgentProgram = shimwire.AgentProgramClaudeCode
	tasked := issueSpec(t, claim.RoleImplementer, runtime.BackendOmp)
	tasked.TaskWorktree = &runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(testIssue, "plan/step-1"), Revision: "0123456789abcdef0123456789abcdef01234567"}
	reviewing := issueSpec(t, claim.RoleTester, runtime.BackendOmp)
	reviewing.ReviewHead, reviewing.ReviewBase = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	reviewing.Variants = []runtime.Variant{{Experiment: "review", Name: "strict"}}
	for name, spec := range map[string]runtime.SpawnSpec{
		"an Oh My Pi tester": reviewing, "a Claude Code tester": issueSpec(t, claim.RoleTester, runtime.BackendClaude),
		"a Codex implementer": issueSpec(t, claim.RoleImplementer, runtime.BackendCodex), "the controller": controllerSpec(t),
		"an agent program": program, "a task with its own worktree": tasked,
	} {
		spec.Env, spec.Secrets = nil, nil
		in := input(t, spec)
		in.Operator, in.ProviderSecrets = nil, nil
		told := frameOf(t, in).Env
		if len(told) == 0 {
			t.Fatalf("%s: the start sets no variable, so nothing is checked", name)
		}
		for _, pair := range told {
			variable, _, _ := strings.Cut(pair, "=")
			setting := in
			setting.Spec.Env = map[string]string{variable: "set-by-the-spec"}
			if frame, err := actorstart.Frame(setting); err == nil {
				t.Errorf("%s: a spec whose Env sets %s, which the start sets itself, is not refused: the start holds %s=%s",
					name, variable, variable, shimwire.EnvValue(frame.Env, variable))
			}
		}
	}
}

// An Oh My Pi role that acp_roles names starts in an actor as a pod's does (the sandbox's agentOrder and
// agentArgv): the launcher runs Oh My Pi in its acp mode with the extensions of the old way and no worker shim, and
// the order names Oh My Pi, the model and the role text. The conversation is in the session store, and only this
// run writes it. An issue role runs in its workspace, and the launcher warms its CodeGraph index; the controller,
// which has no workspace and reads no task, runs in the tree root, and nothing is warmed for it.
//
// Controls (run first): a start that gives the program the argv of the old way, one that does not keep its
// session to this run, one that warms the controller's CodeGraph, and one that runs the controller in no
// directory each fail a case.
func TestAnActorsOhMyPiProgramStartsAsAPodsDoes(t *testing.T) {
	t.Parallel()
	controller := controllerSpec(t)
	controller.Backend = runtime.BackendOmp
	for _, tc := range []struct {
		name       string
		spec       runtime.SpawnSpec
		controller bool
	}{
		{"an issue's implementer", issueSpec(t, claim.RoleImplementer, runtime.BackendOmp), false},
		{"the controller", controller, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := tc.spec
			spec.AgentProgram = shimwire.AgentProgramOhMyPi
			in := input(t, spec)
			frame := frameOf(t, in)
			directory := in.Workspace
			if tc.controller {
				directory = rolestart.TreeRoot
			}
			want := shimwire.LauncherAgentOrder{
				Program: shimwire.AgentProgramOhMyPi, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(spec.Role),
				Directory: directory, Executable: "/opt/omp/bin/omp", Model: spec.OhMyPiModel(),
				RoleTextFile:   actorstart.GenerationDir(1) + "/" + runtime.SystemPromptFile,
				SkillInstaller: "/opt/legion/bin/activate-role", NewTries: launcherconn.AgentNewTries, ProviderEnvDir: in.ProviderEnvDir,
			}
			if frame.Agent == nil || !reflect.DeepEqual(*frame.Agent, want) {
				t.Errorf("the order is\n%+v\nwant\n%+v", frame.Agent, want)
			}
			// The program, as Oh My Pi of the old way, runs behind the install of the start's models.yml
			// (TestAnActorsOhMyPiStartWritesTheModelRoutesOfItsActor); the rest of its argv is Oh My Pi's.
			argv := frame.Argv
			if _, held := frame.Files["omp-models.yml"]; !held || len(argv) < 4 || argv[0] != "/bin/sh" || argv[3] != "legion-omp-models" {
				t.Fatalf("the argv is %q with files %v, want the install of the start's omp-models.yml before Oh My Pi", argv, slices.Sorted(maps.Keys(frame.Files)))
			}
			argv = argv[4:]
			if len(argv) < 2 || argv[0] != "/opt/omp/bin/omp" || argv[1] != "acp" || slices.Contains(argv, "worker-shim") ||
				slices.Contains(argv, "--model") || slices.Contains(argv, "--mode") || slices.Contains(argv, "--append-system-prompt") {
				t.Errorf("the argv is %q, want Oh My Pi in its acp mode, with no shim and no model, mode or prompt of the old way", argv)
			}
			rules := actorstart.GenerationDir(1) + "/" + omprules.Dir
			if extensions := len(slices.DeleteFunc(slices.Clone(argv), func(a string) bool { return a != "--extension" })); extensions != 3 ||
				argv[len(argv)-1] != rules {
				t.Errorf("the argv is %q, want the three extensions of the old way, the rules last", argv)
			}
			if got := shimwire.EnvValue(frame.Env, runtime.SessionExclusiveVariable); got != runtime.SessionExclusiveValue {
				t.Errorf("%s=%q, want %q: the program's conversation is this run's alone", runtime.SessionExclusiveVariable, got, runtime.SessionExclusiveValue)
			}
			if warmed := shimwire.EnvValue(frame.Env, shimwire.WarmCodegraphEnv) == "1"; warmed == tc.controller {
				t.Errorf("the launcher warms a CodeGraph index %t, want %t", warmed, !tc.controller)
			}
			if frame.ResumeFile != "" || frame.ResumeSession != "" || frame.ResumeSessionID != "" || frame.AgentExecutable != "" {
				t.Errorf("the start names a session of the old way: %+v", frame)
			}
		})
	}
}

// An Oh My Pi program goes on with the conversation of its claim, as a pod's does: a new start names none and
// the program opens a new one; a run of the new way names its conversation; a session of the old way is named by
// the ID that its claim recorded, or that its file's name gives. A recorded file that gives no ID, or an ID that
// a load cannot take, is refused.
//
// Control (run first): an order that names no conversation fails the cases that go on with one.
func TestAnActorsOhMyPiProgramGoesOnWithTheConversationOfItsClaim(t *testing.T) {
	t.Parallel()
	const session = "01a2c97f-6971-7421-a771-a933065b12fb"
	file := "/legion/scratch/state/implementer/omp/agent/sessions/work/2026-12-31T00-41-25-000Z_" + session + ".jsonl"
	for name, tc := range map[string]struct {
		resume  func(*runtime.SpawnSpec)
		want    string
		refusal string
	}{
		"a new conversation":                    {func(*runtime.SpawnSpec) {}, "", ""},
		"a conversation of the new way":         {func(s *runtime.SpawnSpec) { s.ResumeSession = session }, session, ""},
		"a conversation of the old way":         {func(s *runtime.SpawnSpec) { s.ResumeSessionID, s.ResumeSessionFile = session, file }, session, ""},
		"a file of the old way, without its ID": {func(s *runtime.SpawnSpec) { s.ResumeSessionFile = file }, session, ""},
		"a file that gives no ID": {func(s *runtime.SpawnSpec) { s.ResumeSessionFile = "/legion/scratch/sessions/notes.jsonl" }, "",
			"gives no session id to resume by"},
		"an ID that reads as a flag": {func(s *runtime.SpawnSpec) { s.ResumeSessionID, s.ResumeSessionFile = "-x", file }, "", "begins with -"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec := issueSpec(t, claim.RoleImplementer, runtime.BackendOmp)
			spec.AgentProgram = shimwire.AgentProgramOhMyPi
			tc.resume(&spec)
			frame, err := actorstart.Frame(input(t, spec))
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("Frame = %v, want a refusal that says %q", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("Frame = %v", err)
			}
			if frame.Agent == nil || frame.Agent.Conversation != tc.want {
				t.Errorf("the order is %+v, want the conversation %q", frame.Agent, tc.want)
			}
		})
	}
}

// Frame refuses an agent program that the launcher does not run for the spec's backend, and the controller's
// program on any backend but Oh My Pi, the only one that runs the controller.
//
// Controls (run first): a check that lets a program of another backend through, and one that lets the controller's
// program run on Claude Code, each fail a case.
func TestAnActorStartRefusesAProgramOfAnotherBackend(t *testing.T) {
	t.Parallel()
	controller := controllerSpec(t)
	controller.Backend, controller.AgentProgram = runtime.BackendClaude, shimwire.AgentProgramClaudeCode
	implementer := issueSpec(t, claim.RoleImplementer, runtime.BackendOmp)
	implementer.AgentProgram = shimwire.AgentProgramClaudeCode
	codex := issueSpec(t, claim.RoleImplementer, runtime.BackendCodex)
	codex.AgentProgram = shimwire.AgentProgramOhMyPi
	for name, tc := range map[string]struct {
		spec runtime.SpawnSpec
		want string
	}{
		"the controller on Claude Code":     {controller, "runs on Oh My Pi only"},
		"Claude Code's program on Oh My Pi": {implementer, "is not the program that the launcher runs for its backend"},
		"Oh My Pi's program on Codex":       {codex, "is not the program that the launcher runs for its backend"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if frame, err := actorstart.Frame(input(t, tc.spec)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Frame = %+v, %v; want a refusal that says %q", frame.Agent, err, tc.want)
			}
		})
	}
}
