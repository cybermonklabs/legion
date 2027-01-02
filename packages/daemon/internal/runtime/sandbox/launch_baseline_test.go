package sandbox

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var baselineRoleFiles = map[claim.Role][]string{
	claim.RoleArchitect:   {"/etc/legion-operator/creds/fallback.yml", "/etc/legion-operator/creds/architect.yml"},
	claim.RolePlanner:     {"/etc/legion-operator/creds/fallback.yml", "/etc/legion-operator/creds/planner.yml"},
	claim.RoleImplementer: {"/etc/legion-operator/creds/fallback.yml", "/etc/legion-operator/creds/implementer.yml"},
	claim.RoleTester:      {"/etc/legion-operator/creds/fallback.yml", "/etc/legion-operator/creds/tester.yml"},
	claim.RoleReviewer:    {"/etc/legion-operator/creds/fallback.yml", "/etc/legion-operator/creds/reviewer.yml"},
	claim.RoleMerger:      {"/etc/legion-operator/creds/fallback.yml", "/etc/legion-operator/creds/merger.yml"},
	claim.RoleController:  {"/etc/legion-operator/creds/fallback.yml", "/etc/legion-operator/creds/controller.yml"},
}

func baselineRoles() []claim.Role {
	return slices.Concat(claim.Roles, []claim.Role{claim.RoleController})
}

func baselineRuntime(t *testing.T) *Runtime {
	t.Helper()
	return runtimeWithOptions(t, func(o *Options) {
		o.RoleConfigFiles = baselineRoleFiles
		o.ExperimentVariants = nil
	})
}

func baselineSpec(t *testing.T, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	if role == claim.RoleController {
		return controllerSpec(t)
	}
	token, err := claim.NewToken(testProject, testTree, role)
	if err != nil {
		t.Fatal(err)
	}
	return testSpec(t, token, role, testTree)
}

type launchBaseline struct {
	PiConfigFiles      string `json:"PI_CONFIG_FILES"`
	AppendSystemPrompt string `json:"--append-system-prompt"`
	SystemPrompt       string `json:"system-prompt.md"`
}

func systemPromptOf(t *testing.T, role claim.Role, start shimwire.LauncherStart) (path, prompt string) {
	t.Helper()
	if start.Agent == nil || start.Agent.RoleTextFile == "" {
		t.Fatalf("the %s's order names no text of its role: %+v", role, start.Agent)
	}
	path = start.Agent.RoleTextFile
	prompt, ok := start.Files[strings.TrimPrefix(path, generationDir(start.Generation)+"/")]
	if !ok {
		t.Fatalf("the %s's order names %s, and the start carries no such file", role, path)
	}
	return path, prompt
}

func TestLaunchBaselineOfADeploymentWithNoExperiment(t *testing.T) {
	t.Parallel()
	r := baselineRuntime(t)
	baseline := map[string]launchBaseline{}
	for _, role := range baselineRoles() {
		spec := baselineSpec(t, role)
		worker := workerOf(t, r, spec)
		files := envOf(worker)["PI_CONFIG_FILES"]
		if files == "" {
			t.Fatalf("the %s's PI_CONFIG_FILES is empty; the baseline pins a non-empty value", role)
		}
		path, prompt := systemPromptOf(t, role, launcherCommand(launchOf(t, r, spec), r))
		if prompt == "" {
			t.Fatalf("the %s's system prompt file is empty; the baseline pins a non-empty value", role)
		}
		baseline[string(role)] = launchBaseline{PiConfigFiles: files, AppendSystemPrompt: path, SystemPrompt: prompt}
	}
	if len(baseline) != len(baselineRoles()) {
		t.Fatalf("the baseline holds %d roles, want %d", len(baseline), len(baselineRoles()))
	}
	checkGolden(t, "launch-baseline-no-experiment", baseline)
}
