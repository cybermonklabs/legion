package actorstart_test

import (
	"maps"
	"os"
	"path/filepath"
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
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	testProject    = "legion"
	testIssue      = "LEGION-208"
	testActorUID   = "5b1f3c9e-7a42-4d1e-9c0b-2e8f6a4d1c37"
	testSession    = "5f0c5a34-2b56-4d0e-9a53-6a1f0c1f7a10"
	testTranscript = "1fb92f99-dfff-49ec-ac68-fec98eb307eb"
	testChecker    = "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	testOverlays   = "/etc/legion/operator-settings.yml"
	testTesterOwn  = "/etc/legion/roles/tester.yml"
	testArmFile    = "/etc/legion/arm-on.yml"
)

var testRepository = ghrepo.MustParse("sjawhar/legion-smoke")

func issueSpec(t *testing.T, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	token, err := claim.NewToken(testProject, testIssue, role)
	if err != nil {
		t.Fatal(err)
	}
	spec := promptedSpec(t, token, role)
	spec.Tree, spec.Issue = testIssue, testIssue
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
		Backend: runtime.BackendClaude, AgentProgram: shimwire.AgentProgramClaudeCode,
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
		ActorUID: testActorUID,
		Session:  testSession, Legion: "/opt/legion/bin/legion", GH: "/usr/local/bin/gh", GitHubOwner: "sjawhar",
		BootTimeout: 120 * time.Second, RegistrationIntervals: 3,
		DaemonURL: "https://legion.legion.example", EnvoyURL: "https://envoy.legion.example",
		NATSURLs: []string{"wss://nats.legion.example:443"}, DispatchURL: "https://dispatch.legion.example",
		ProviderEnvDir: "/var/run/legion/providers", ProviderSecrets: []string{"ANTHROPIC_API_KEY"},
		SessionDSNFile: "/var/run/legion/session-store/dsn",
		LeakCheck:      leakguard.Setting{Repository: ghrepo.MustParse("sjawhar/leak-check"), ManifestSHA256: testChecker},
		Operator: []string{"LEGION_OPERATOR_NOTE=actors", "PI_CONFIG_FILES=" + testOverlays,
			"OTEL_RESOURCE_ATTRIBUTES=deployment.environment=staging"},
		RoleConfigFiles: map[claim.Role][]string{claim.RoleTester: {testTesterOwn}},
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
	tester := issueSpec(t, claim.RoleTester)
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

// The launcher writes the generation's boot token, by which the agent's commands know their run, from the files of the
// start, and the start names the file.
func TestAnActorsStartCarriesTheBootTokenOfItsGeneration(t *testing.T) {
	t.Parallel()
	in := input(t, issueSpec(t, claim.RoleTester))
	frame := frameOf(t, in)
	if got, want := shimwire.EnvValue(frame.Env, "LEGION_BOOT_TOKEN_FILE"), actorstart.BootTokenFile(1); got != want {
		t.Errorf("LEGION_BOOT_TOKEN_FILE=%s, want %s", got, want)
	}
	if got := frame.Files[filepath.Base(actorstart.BootTokenFile(1))]; got != in.Spec.BootToken {
		t.Errorf("the boot token file holds %q, want the spec's boot token %q", got, in.Spec.BootToken)
	}
}

// An agent program in an actor starts as a pod's does: the launcher warms the CodeGraph index of its
// workspace and tries a run again as often as a pod's, and Claude Code's plugin delivers Envoy's
// messages. Envoy's own program beside the agent waits for legion #17681, which puts it in the
// image, so the order names nothing beside the agent and the plugin is not told to stop delivering.
func TestAnActorsAgentProgramStartsAsAPodsDoes(t *testing.T) {
	t.Parallel()
	frame := frameOf(t, input(t, issueSpec(t, claim.RoleImplementer)))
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

// Frame refuses an input that would build a start no actor can run, and says what is wrong with it.
func TestAnActorStartRefusesAnInputNoActorCanRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*actorstart.Input)
		want   string
	}{
		{"an actor with no UID", func(in *actorstart.Input) { in.ActorUID = "" }, "names no actor UID"},
		{"a spec of another project", func(in *actorstart.Input) { in.Spec.Project = "other" },
			`names the project "other", and the actor serves the project "legion"`},
		{"no project", func(in *actorstart.Input) { in.Project = "" }, "names no project"},
		{"an Oh My Pi role", func(in *actorstart.Input) { in.Spec.Backend = runtime.BackendOmp }, "an actor runs Claude Code"},
		{"a Codex role", func(in *actorstart.Input) { in.Spec.Backend = runtime.BackendCodex }, "an actor runs Claude Code"},
		{"a task pod's start", func(in *actorstart.Input) { in.Spec.TaskPodUID = "team-pod-uid" }, "an actor runs no task pod"},
		{"no session store", func(in *actorstart.Input) { in.SessionDSNFile = "" }, "session store's DSN file"},
		{"a sub-owner's agent program", func(in *actorstart.Input) {
			in.Spec.Role = claim.RoleSubOwner
		}, `"sub-owner" is not a role`},
		{"a spec that sets GH_TOKEN", func(in *actorstart.Input) { in.Spec.Env["GH_TOKEN"] = "ghs_x" }, "Env sets GH_TOKEN, which the runtime sets itself"},
		{"a spec that sets POD_UID", func(in *actorstart.Input) { in.Spec.Env["POD_UID"] = "x" }, "Env sets POD_UID, which the runtime sets itself"},
		{"a spec that sets LEGION_ROLE", func(in *actorstart.Input) { in.Spec.Env["LEGION_ROLE"] = "architect" }, "Env sets LEGION_ROLE, which the runtime sets itself"},
		{"a spec that names no role prompt", func(in *actorstart.Input) { in.Spec.Prompt.RolePromptPaths = nil }, "no role prompt"},
		{"a relative legion", func(in *actorstart.Input) { in.Legion = "legion" }, `"legion" is not an absolute path`},
		{"no gh", func(in *actorstart.Input) { in.GH = "" }, `gh executable "" is not an absolute path`},
		{"an issue role with no workspace", func(in *actorstart.Input) { in.Workspace = "" }, "has no workspace"},
		{"no boot token", func(in *actorstart.Input) { in.Spec.BootToken = "" }, "no boot token"},
		{"a secret named as the boot token file", func(in *actorstart.Input) {
			in.Spec.Secrets = map[string]string{"LEGION_BOOT_TOKEN": "x"}
		}, "secret LEGION_BOOT_TOKEN is a file the start writes itself"},
		{"a fresh Claude Code start with no session", func(in *actorstart.Input) { in.Session = "" }, "a fresh start needs the input's Session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := input(t, issueSpec(t, claim.RoleImplementer))
			tc.change(&in)
			if frame, err := actorstart.Frame(in); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Frame = %+v, %v; want a refusal that says %q", frame.Argv, err, tc.want)
			}
		})
	}
}

// A role in an actor names its settings overlays as a pod's does: the operator's, then the role's own
// (config role_config_files), then each experiment arm's. Its spend attributes report the arms the
// start carries.
func TestAnActorsRoleNamesItsOwnAndItsArmsOverlaysAfterTheOperators(t *testing.T) {
	t.Parallel()
	spec := issueSpec(t, claim.RoleTester)
	spec.Variants = []runtime.Variant{
		{Experiment: "memory", Name: "on", ConfigFiles: []string{testArmFile}, MemoryBlock: true},
		{Experiment: "review", Name: "strict"},
	}
	frame := frameOf(t, input(t, spec))
	if got, want := shimwire.EnvValue(frame.Env, "PI_CONFIG_FILES"), testOverlays+":"+testTesterOwn+":"+testArmFile; got != want {
		t.Errorf("PI_CONFIG_FILES=%q, want %q", got, want)
	}
	const attributes = "deployment.environment=staging,legion.issue=LEGION-208,legion.role=tester," +
		"legion.repository=sjawhar%2Flegion-smoke,legion.arms=memory%3Aon%2Creview%3Astrict"
	if got := shimwire.EnvValue(frame.Env, runtime.SpendAttributesVariable); got != attributes {
		t.Errorf("%s=%q, want %q", runtime.SpendAttributesVariable, got, attributes)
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
	spec := issueSpec(t, claim.RoleImplementer)
	spec.TaskWorktree = task
	frame := frameOf(t, input(t, spec))
	for variable, want := range map[string]string{
		workspace.TaskWorktreeNameVariable: task.Name, workspace.TaskWorktreeHeadVariable: task.Revision,
		workspace.TaskDefaultBranchVariable: "main", "LEGION_WORKSPACE": issueWorkspace,
	} {
		if got := shimwire.EnvValue(frame.Env, variable); got != want {
			t.Errorf("%s=%q, want %q", variable, got, want)
		}
	}
	want, err := workspace.TaskDir(issueWorkspace, task.Name)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Agent == nil || frame.Agent.Directory != want || want == issueWorkspace {
		t.Errorf("the agent program runs in %+v, want the task's worktree %s", frame.Agent, want)
	}
	plain := frameOf(t, input(t, issueSpec(t, claim.RoleImplementer)))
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
	spec := issueSpec(t, claim.RoleTester)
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
// refuses each one that the starts of a role, the controller and a task with a worktree of its own set.
func TestAnActorStartRefusesASpecThatSetsAVariableOfTheStart(t *testing.T) {
	t.Parallel()
	tasked := issueSpec(t, claim.RoleImplementer)
	tasked.TaskWorktree = &runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(testIssue, "plan/step-1"), Revision: "0123456789abcdef0123456789abcdef01234567"}
	reviewing := issueSpec(t, claim.RoleTester)
	reviewing.ReviewHead, reviewing.ReviewBase = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	reviewing.Variants = []runtime.Variant{{Experiment: "review", Name: "strict"}}
	for name, spec := range map[string]runtime.SpawnSpec{
		"a tester that reviews": reviewing, "an implementer": issueSpec(t, claim.RoleImplementer), "the controller": controllerSpec(t),
		"a task with its own worktree": tasked,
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
