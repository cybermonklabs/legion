package daemon

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/testopen"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	// retiredPromptLine is the line of each role prompt file the retired role_prompt_files names,
	// and of each copy of one that the release before wrote below the state directory at boot.
	retiredPromptLine = "retired-role-prompt-line: the deployment's own job text"
	// repositoryImplementerLine is the line of the repository's .legion/roles/implementer.md.
	repositoryImplementerLine = "repository-implementer-line: this repository's own guidance"
)

// A deployment whose legion.yaml still sets role_prompt_files, whose files once replaced the job
// text of Legion's step roles, boots on what the loader `legion start` runs (config.Load) makes of
// the file, and its steps start with the role text of Legion, the plan and the repository alone.
// The file names a prompt file for the implementer and one for the tester, each holding
// retiredPromptLine, and the state directory holds the copy of each that the release before wrote
// at boot (role-prompts/<role>.md). The issue's plan is `implementer fuzzer`, and its repository
// holds .legion/roles/implementer.md, which adds to the implementer's text, and
// .legion/roles/fuzzer.md, which defines the fuzzer. The implementer starts with its repository's
// file, the fuzzer with its file's prompt and model, and the walk runs to the merge
// (walkImplementerThen). No launch composes a retired file or holds its line, and inotify records
// no open of any of the four.
//
// The fault: a launch that composes a role's retired prompt in place of its job text, as a daemon
// that reads role_prompt_files does. Control (the check's own): the test opens each retired file
// itself, one at a time, and the watch records each open, so no path went unwatched.
func TestAStepStartsWithItsRoleFilesWhileLegionYAMLStillSetsRolePromptFiles(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Models = []string{planProberModel}
	named, copies := t.TempDir(), filepath.Join(proof.cfg.StateDir, "role-prompts")
	if err := os.MkdirAll(copies, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	var retired []string
	for _, role := range []string{string(claim.RoleImplementer), string(claim.RoleTester)} {
		files[role] = filepath.Join(named, role+".md")
		for _, path := range []string{files[role], filepath.Join(copies, role+".md")} {
			if err := os.WriteFile(path, []byte("\n"+retiredPromptLine+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			retired = append(retired, path)
		}
	}
	watch := testopen.Watch(t, retired...)
	r := newPlanRolesRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1,
		servingRoleFile(planFuzzer, func() string { return planFuzzerFile }),
		servingRoleFile(claim.RoleImplementer, func() string { return "# The implementer here\n\n" + repositoryImplementerLine + "\n" }),
		bootingOnLegionYAML(map[string]any{"role_prompt_files": files}))

	if status, body := r.registerPlan(r.document("plan.md", deploymentPlanOf("implementer", string(planFuzzer))), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's plan `implementer fuzzer` = %d %s, want 200", r.key, status, body)
	}
	if err := r.walkImplementerThen(planFuzzer, planProberModel, planFuzzerPrompt); err != nil {
		t.Fatal(err)
	}
	if seen, err := watch.Opened(); seen || err != nil {
		t.Errorf("the watch of %q, the files role_prompt_files names and the copies the release before wrote, answered opened %t, %v; want no open",
			retired, seen, err)
	}
	implementer, err := runtime.ComposePrompt(lastLaunch(t, r.rt, r.worker(claim.RoleImplementer).token).Prompt)
	if err != nil {
		t.Fatalf("compose the implementer's launch prompt: %v", err)
	}
	if !strings.Contains(implementer, repositoryImplementerLine) || strings.Contains(implementer, retiredPromptLine) {
		t.Errorf("the implementer's launch prompt holds %q = %t and %q = %t, want its repository file's line alone:\n%s",
			repositoryImplementerLine, strings.Contains(implementer, repositoryImplementerLine),
			retiredPromptLine, strings.Contains(implementer, retiredPromptLine), implementer)
	}
	for _, call := range r.rt.Calls() {
		if call.Method != "Spawn" && call.Method != "Resume" {
			continue
		}
		for _, path := range call.Spec.Prompt.RolePromptPaths {
			if slices.Contains(retired, path) {
				t.Errorf("the launch of %s composes %s, a retired role prompt", call.Spec.Claim, path)
			}
		}
		if strings.Contains(call.Spec.Prompt.RepositoryRole, retiredPromptLine) {
			t.Errorf("the launch of %s carries the retired line %q as its repository's role file", call.Spec.Claim, retiredPromptLine)
		}
	}

	for _, path := range retired {
		file, err := os.Open(path)
		if err != nil {
			t.Fatalf("control: open %s: %v", path, err)
		}
		_ = file.Close()
		if seen, err := watch.Opened(); !seen || err != nil {
			t.Fatalf("control: the watch answered opened %t, %v after the test opened %s; it could not record the daemon's open of it either", seen, err, path)
		}
	}
}

// bootingOnLegionYAML has the rig boot on what the loader `legion start` runs (config.Load) makes
// of a legion.yaml holding the rig's own settings and extra's keys: its project, store, addresses,
// bearer files, broker, Dispatch and listed models. Where Load's default differs from the rig's
// configuration, the file writes the rig's: the project's production check off, as
// config.Project{} holds it, and the wake pacing off. Its Apps' keys sign nothing, since the rig
// stands in for every App token (overrides.workflowTokens). The worker stream's port is the one
// setting no file gives: 0, which the listener resolves at bind time and Load refuses
// (testConfig).
func bootingOnLegionYAML(extra map[string]any) func(*ownerStepsRig) {
	return func(r *ownerStepsRig) {
		t := r.t
		t.Helper()
		file := map[string]any{
			"project":                 r.cfg.Project,
			"port":                    r.cfg.Port,
			"bind":                    r.cfg.Bind,
			"postgres_dsn":            r.cfg.PostgresDSN,
			"state_dir":               r.cfg.StateDir,
			"daemon_url":              r.cfg.DaemonURL,
			"operator_token_file":     r.cfg.OperatorTokenFile,
			"envoy_url":               r.cfg.EnvoyURL,
			"dispatch_url":            r.cfg.DispatchURL,
			"dispatch_token_broker":   r.cfg.DispatchTokenBroker,
			"dispatch_token_file":     r.cfg.DispatchTokenFile,
			"nats_urls":               r.cfg.NatsURLs,
			"admission_cap":           r.cfg.AdmissionCap,
			"worker_wakes_per_minute": 0,
			"projects":                map[string]any{r.cfg.Project: map[string]any{"production_check": config.ProductionCheckOff}},
			"github_apps": map[string]any{
				"implement": map[string]any{"app_id": "1", "private_key": "implement-test-key"},
				"review":    map[string]any{"app_id": "2", "private_key": "review-test-key"},
			},
		}
		if len(r.cfg.Models) > 0 {
			file["models"] = r.cfg.Models
		}
		maps.Copy(file, extra)
		body, err := yaml.Marshal(file)
		if err != nil {
			t.Fatalf("encode the rig's legion.yaml: %v", err)
		}
		path := filepath.Join(t.TempDir(), "legion.yaml")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path, func(string) string { return "" })
		if err != nil {
			t.Fatalf("load the rig's legion.yaml as `legion start` does: %v", err)
		}
		cfg.WorkerStreamPort = 0
		r.cfg = cfg
	}
}
