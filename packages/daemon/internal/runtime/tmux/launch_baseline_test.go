package tmux

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// updateGolden rewrites the goldens this package pins, as the sandbox runtime's -update does.
var updateGolden = flag.Bool("update", false, "rewrite the launch goldens this package pins")

// baselineRoleFiles are the fixture's role_config_files: one shared overlay and one of the role's
// own, for each of the six workflow roles and the daemon-launched controller. Every role is named,
// and named with two files in a fixed order, so the baseline golden below catches a later change
// that drops a role's overlays or reorders them.
var baselineRoleFiles = map[claim.Role][]string{
	claim.RoleArchitect:   {"/etc/legion-operator/fallback.yml", "/etc/legion-operator/architect.yml"},
	claim.RolePlanner:     {"/etc/legion-operator/fallback.yml", "/etc/legion-operator/planner.yml"},
	claim.RoleImplementer: {"/etc/legion-operator/fallback.yml", "/etc/legion-operator/implementer.yml"},
	claim.RoleTester:      {"/etc/legion-operator/fallback.yml", "/etc/legion-operator/tester.yml"},
	claim.RoleReviewer:    {"/etc/legion-operator/fallback.yml", "/etc/legion-operator/reviewer.yml"},
	claim.RoleMerger:      {"/etc/legion-operator/fallback.yml", "/etc/legion-operator/merger.yml"},
	claim.RoleController:  {"/etc/legion-operator/fallback.yml", "/etc/legion-operator/controller.yml"},
}

// baselineOperatorOverlay is the operator's own Oh My Pi overlay every pane names first
// (runtime.tmux.pi_config_files), as memoryRuntime's fixture names one.
const baselineOperatorOverlay = "/etc/legion-operator/overlay.yml"

// baselineInvocation is the Oh My Pi boot resolved for every pane here, and baselineStateDir the
// state directory the launcher's command is built under: a fixed path rather than a temporary
// directory's, so the prompt file the command names is the same bytes on every host.
const (
	baselineInvocation = "/opt/bin/omp"
	baselineStateDir   = "/state"
)

// baselineRoles are the roles the baseline covers: the six of the workflow, in the order of the
// default steps (claim.Roles; each task names its own), then the project controller, which is
// none of them.
func baselineRoles() []claim.Role {
	return slices.Concat(claim.Roles, []claim.Role{claim.RoleController})
}

// baselineSpec is role's launch under a deployment that declares no memory block at all —
// memoryRuntime's shape with no memory overlays: testSpec's pane for a workflow role, the
// controller's own launch, which runs in no tree, for the controller. Neither carries a variant
// (SpawnSpec.Variants) and neither names variant instructions. Its role prompt and deployment
// instructions are written under a temporary directory, since the daemon reads them to compose the
// prompt; the golden records their text, never their paths.
func baselineSpec(t *testing.T, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	spec := testSpec()
	spec.Prompt = runtime.PromptParts{
		RolePromptPaths:            []string{write(string(role)+".md", "You are the "+string(role)+".\n")},
		DeploymentInstructionsPath: write("deployment-instructions.md", "# Deployment instructions\n\nRun the checks.\n"),
	}
	if role == claim.RoleController {
		spec.Claim, spec.Role = claim.ControllerToken(spec.Project), role
		spec.Tree, spec.Issue = "", ""
		return spec
	}
	token, err := claim.NewToken(spec.Project, spec.Issue, role)
	if err != nil {
		t.Fatal(err)
	}
	spec.Claim, spec.Role = token, role
	spec.Prompt.Addressing = "Legion addressing: your role topic is `notifications.role." + string(token) + "`."
	return spec
}

// launchBaseline is what the golden records for one role: the values a launch hands the pane's Oh
// My Pi — its PI_CONFIG_FILES and its one --append-system-prompt word.
type launchBaseline struct {
	PiConfigFiles      string `json:"PI_CONFIG_FILES"`
	AppendSystemPrompt string `json:"--append-system-prompt"`
}

// pairValue is the value of the pane variable named, out of the NAME=value pairs of panePairs or
// of PaneVariables.
func pairValue(variables []string, name string) (string, bool) {
	for _, variable := range variables {
		if got, value, ok := strings.Cut(variable, "="); ok && got == name {
			return value, true
		}
	}
	return "", false
}

// The launch bytes a deployment with no experiment of its own and no `memory` block produces
// today, whose memory arms name no file, for every role Legion launches in a pane where the
// deployment defines no role of its own: the golden
// pins two values per role — the pane's PI_CONFIG_FILES, the operator's own overlays first and
// then the role's own; and the one --append-system-prompt word of the pane's command, the path
// runtime.WriteSystemPrompt wrote the claim's prompt to under the state directory, written as
// /state. Both are kept non-empty for all seven roles by the fixture (baselineOperatorOverlay,
// baselineRoleFiles and baselineSpec), so a later change that drops an overlay, reorders the list
// or moves the prompt file shows here as a diff to read. What the file holds is a real spawn's
// (TestAPromptOver131072BytesLaunchesInAPaneAsAPath, and the real-tmux lifecycle test).
//
// The pairs are read from panePairs, the pane's own -e pairs, and are proven to be what
// PaneVariables tells a caller that runs Oh My Pi under the pane's environment itself; the prompt
// word is read from the command the Oh My Pi launcher gives the shim (ompLauncher.Launch,
// innerCommand). Nothing here starts tmux, so the capture runs on a host that has no tmux binary.
func TestLaunchBaselineOfADeploymentWithNoExperiment(t *testing.T) {
	t.Parallel()
	launcher := NewOmpLauncher(nil, baselineInvocation)
	baseline := map[string]launchBaseline{}
	for _, role := range baselineRoles() {
		stateDir := t.TempDir()
		spec := baselineSpec(t, role)
		in := PaneInputs{
			StateDir:        stateDir,
			Workspace:       filepath.Join(stateDir, "workspaces", spec.Issue),
			DaemonURL:       "http://127.0.0.1:13370",
			EnvoyURL:        "http://127.0.0.1:9020",
			PiConfigFiles:   []string{baselineOperatorOverlay},
			RoleConfigFiles: baselineRoleFiles[role],
		}
		files := secretFiles(stateDir, spec)
		pairs := panePairs(spec, in, files)
		variables, err := PaneVariables(spec, in, files)
		if err != nil {
			t.Fatalf("PaneVariables for the %s: %v", role, err)
		}
		told, ok := pairValue(pairs, "PI_CONFIG_FILES")
		if !ok || told == "" {
			t.Fatalf("the %s's pairs name no PI_CONFIG_FILES value: %q", role, pairs)
		}
		if got, ok := pairValue(variables, "PI_CONFIG_FILES"); !ok || got != told {
			t.Fatalf("PaneVariables tells the %s PI_CONFIG_FILES = %q (set %v), want the pane's own %q", role, got, ok, told)
		}
		prompt, err := runtime.ComposePrompt(spec.Prompt)
		if err != nil {
			t.Fatalf("the %s's system prompt: %v", role, err)
		}
		promptFile, err := runtime.WriteSystemPrompt(stateDir, string(spec.Claim), prompt, paneuser.Modes{})
		if err != nil {
			t.Fatal(err)
		}
		inner, _, err := launcher.Launch(spec, Host{StateDir: stateDir, Legion: "/opt/legion/legion"}, promptFile)
		if err != nil {
			t.Fatalf("the %s's pane command: %v", role, err)
		}
		_, word, ok := strings.Cut(inner, "--append-system-prompt ")
		if !ok || word == "" {
			t.Fatalf("the %s's pane command names no --append-system-prompt word:\n%s", role, inner)
		}
		// The word is the prompt file in the pane shell's quoting (shellprefix.Word); the golden
		// holds the word written for a state directory of /state.
		atState := shellprefix.Word(strings.Replace(promptFile, stateDir, baselineStateDir, 1))
		baseline[string(role)] = launchBaseline{PiConfigFiles: told, AppendSystemPrompt: strings.Replace(word, shellprefix.Word(promptFile), atState, 1)}
	}
	if len(baseline) != len(baselineRoles()) {
		t.Fatalf("the baseline holds %d roles, want %d", len(baseline), len(baselineRoles()))
	}
	checkGolden(t, "launch-baseline-no-experiment", baseline)
}

// checkGolden compares value, encoded as the goldens are, with testdata/golden/<name>.json, or
// writes it there under -update.
func checkGolden(t *testing.T, name string, value any) {
	t.Helper()
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		t.Fatal(err)
	}
	encoded := buffer.Bytes()
	path := filepath.Join("testdata", "golden", name+".json")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run `go test ./internal/runtime/tmux/ -update`): %v", err)
	}
	if !bytes.Equal(encoded, want) {
		t.Fatalf("%s is stale\n got: %s\nwant: %s", path, encoded, want)
	}
}
