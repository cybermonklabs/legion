package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestWorkerBackendsDefaultEveryRoleToOmp(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		if got := cfg.BackendFor(role); got != runtime.BackendOmp {
			t.Errorf("BackendFor(%s) = %q, want omp", role, got)
		}
	}
}

func TestWorkerBackendsChooseClaudePerRole(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile+"worker_backends: {implementer: claude, planner: omp, architect: omp}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.BackendFor(claim.RoleImplementer); got != runtime.BackendClaude {
		t.Errorf("BackendFor(implementer) = %q, want claude", got)
	}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleTester, claim.RoleArchitect} {
		if got := cfg.BackendFor(role); got != runtime.BackendOmp {
			t.Errorf("BackendFor(%s) = %q, want omp", role, got)
		}
	}
}

func TestCodexImplementerConfigOnTmux(t *testing.T) {
	const selected = "worker_backends: {implementer: codex}\n"
	for name, fixture := range map[string]struct{ config, projection, missing string }{
		"tmux": {
			minimalFile + "runtime:\n  tmux:\n    pane_env:\n      LEGION_CODEX_BASE_URL: https://models.example/v1\n      LEGION_CODEX_MODEL: codex-example\n",
			"      LEGION_CODEX_TOKEN_FILE: /var/run/operator/token\n",
			"LEGION_CODEX_TOKEN_FILE",
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, fixture.config+fixture.projection+selected), noEnv)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Runtime.Name != name || cfg.BackendFor(claim.RoleImplementer) != "codex" || cfg.BackendFor(claim.RoleArchitect) != runtime.BackendOmp {
				t.Fatalf("runtime = %s, backends = %v", cfg.Runtime.Name, cfg.WorkerBackends)
			}
			if _, err := LoadForValidation(writeConfigFile(t, fixture.config+selected), noEnv); err == nil || !strings.Contains(err.Error(), fixture.missing) {
				t.Fatalf("missing gateway credential binding: %v", err)
			}
			invalid := strings.Replace(fixture.config, "https://models.example/v1", "relative/model-path", 1)
			if _, err := LoadForValidation(writeConfigFile(t, invalid+fixture.projection+selected), noEnv); err == nil || !strings.Contains(err.Error(), "LEGION_CODEX_BASE_URL") {
				t.Fatalf("relative gateway URL with a credential binding: %v", err)
			}
			for _, selector := range []string{"anthropic/example", "openai/", "openai/openai/example", "codex-example:", "codex-example:unknown", "codex-example:high:xhigh"} {
				invalid := strings.Replace(fixture.config, "codex-example", "'"+selector+"'", 1)
				if _, err := LoadForValidation(writeConfigFile(t, invalid+fixture.projection+selected), noEnv); err == nil || !strings.Contains(err.Error(), "LEGION_CODEX_MODEL") {
					t.Errorf("load with invalid Codex selector %q: %v", selector, err)
				}
			}
		})
	}
}

// A Codex implementer on the actors runtime names its Responses gateway in the actors block's env,
// which every role's start reads, as a pod names it in the pod's env; the gateway takes each actor's
// model token, so its base URL is https. A block that names no gateway, an http gateway or a model
// Codex cannot run is refused at load.
func TestCodexImplementerConfigOnTheActorsRuntime(t *testing.T) {
	t.Parallel()
	const selected = "worker_backends: {implementer: codex}\n"
	const route = "      LEGION_MODEL_ROUTE: gateway\n"
	gateway := func(base, model string) string {
		return actorsFile(t, route, route+"      LEGION_CODEX_BASE_URL: "+base+"\n      LEGION_CODEX_MODEL: "+model+"\n") + selected
	}
	cfg, err := LoadForValidation(writeConfigFile(t, gateway("https://models.example/v1", "codex-example")), noEnv)
	if err != nil {
		t.Fatalf("a Codex implementer whose actors block names an https gateway: %v", err)
	}
	if cfg.Runtime.Name != RuntimeActors || cfg.BackendFor(claim.RoleImplementer) != runtime.BackendCodex {
		t.Fatalf("runtime = %s, backends = %v; want actors with a Codex implementer", cfg.Runtime.Name, cfg.WorkerBackends)
	}
	for _, tc := range []struct{ name, file, want string }{
		{"no gateway", actorsFile(t, "", "") + selected, runtime.CodexURLVariable},
		{"an http gateway", gateway("http://models.example/v1", "codex-example"), "https"},
		{"a model Codex cannot run", gateway("https://models.example/v1", "anthropic/example"), runtime.CodexModelVariable},
	} {
		if _, err := LoadForValidation(writeConfigFile(t, tc.file), noEnv); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: load = %v, want a refusal naming %s", tc.name, err, tc.want)
		}
	}
}

// A Config that holds codex_issues runs the implementer of exactly those issues on Codex, and every
// other role and issue on its own backend. TestScopedCodexOnTheActorsRuntime loads such a list from a
// file; the Config is built here to name a Claude reviewer beside it.
func TestScopedCodexConfigPreservesTheOmpImplementer(t *testing.T) {
	cfg := Config{Project: "LEGSMOKE", CodexIssues: []string{"LEGSMOKE-123", "LEGSMOKE-124"},
		WorkerBackends: map[claim.Role]runtime.Backend{claim.RoleReviewer: runtime.BackendClaude}}
	if got := cfg.BackendFor(claim.RoleImplementer); got != runtime.BackendOmp {
		t.Errorf("BackendFor(implementer) = %s, want omp", got)
	}
	if got := cfg.Backends(); !slices.Equal(got, []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude, runtime.BackendCodex}) {
		t.Errorf("Backends() = %v, want [omp claude codex]", got)
	}
	for _, tc := range []struct {
		issue   string
		role    claim.Role
		listed  bool
		backend runtime.Backend
	}{
		{"LEGSMOKE-123", claim.RoleImplementer, true, runtime.BackendCodex},
		{"LEGSMOKE-124", claim.RoleImplementer, true, runtime.BackendCodex},
		{"LEGSMOKE-123", claim.RoleArchitect, true, runtime.BackendOmp},
		{"LEGSMOKE-123", claim.RoleController, true, runtime.BackendOmp},
		{"LEGSMOKE-123", claim.RoleReviewer, true, runtime.BackendClaude},
		{"LEGSMOKE-123", claim.Role("custom-implementer"), true, runtime.BackendOmp},
		{"LEGSMOKE-1230", claim.RoleImplementer, false, runtime.BackendOmp},
		{"legsmoke-123", claim.RoleImplementer, false, runtime.BackendOmp},
		{"LEGSMOKE-123 ", claim.RoleImplementer, false, runtime.BackendOmp},
	} {
		if listed := cfg.CodexIssue(tc.issue); listed != tc.listed {
			t.Errorf("CodexIssue(%q) = %t, want %t", tc.issue, listed, tc.listed)
		}
		if backend := cfg.BackendForIssue(tc.issue, tc.role); backend != tc.backend {
			t.Errorf("BackendForIssue(%q, %s) = %s, want %s", tc.issue, tc.role, backend, tc.backend)
		}
	}
}

func TestEmptyScopedCodexListNeedsNoCodexRuntime(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+"codex_issues: []\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if got := cfg.Backends(); !slices.Equal(got, []runtime.Backend{runtime.BackendOmp}) {
		t.Errorf("Backends() = %v, want [omp]", got)
	}
}

const scopedCodexIssues = "codex_issues: [DEMO-123, DEMO-124]\n"

// scopedCodexActors is an actors file whose block's env names the Codex gateway that codex_issues needs.
var scopedCodexActors = strings.Replace(actorsBase, "      LEGION_MODEL_ROUTE: gateway\n",
	"      LEGION_MODEL_ROUTE: gateway\n      LEGION_CODEX_BASE_URL: https://models.example/v1\n      LEGION_CODEX_MODEL: openai/gpt-example:xhigh\n", 1)

func TestScopedCodexConfigRefusals(t *testing.T) {
	base := scopedCodexActors
	if _, err := LoadForValidation(writeConfigFile(t, base+scopedCodexIssues), noEnv); err != nil {
		t.Fatalf("control: codex_issues under actors with its gateway: %v", err)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"scalar", base + "codex_issues: DEMO-123\n", "must be a list"},
		{"null", base + "codex_issues: null\n", "must be a list"},
		{"mapping", base + "codex_issues: {DEMO-123: true}\n", "must be a list"},
		{"alias key", base + "models: &codex_issues [openai/gpt-example]\n*codex_issues: [DEMO-123]\n", "must be a literal key"},
		{"tagged key", base + "!custom codex_issues: [DEMO-123]\n", "must be a literal key"},
		{"integer item", base + "codex_issues: [123]\n", "must be a string"},
		{"boolean item", base + "codex_issues: [true]\n", "must be a string"},
		{"null item", base + "codex_issues: [null]\n", "must be a string"},
		{"list item", base + "codex_issues: [[DEMO-123]]\n", "must be a string"},
		{"alias item", base + "codex_issues: [&issue DEMO-123, *issue]\n", "must be a string"},
		{"wildcard", base + "codex_issues: ['DEMO-*']\n", "must be an exact issue key"},
		{"lowercase", base + "codex_issues: [demo-123]\n", "must be an exact issue key"},
		{"with space", base + "codex_issues: [' DEMO-123']\n", "must be an exact issue key"},
		{"zero", base + "codex_issues: [DEMO-0]\n", "must be an exact issue key"},
		{"leading zero", base + "codex_issues: [DEMO-0123]\n", "must be an exact issue key"},
		{"another project", base + "codex_issues: [OTHER-123]\n", "must belong to project DEMO"},
		{"duplicate item", base + "codex_issues: [DEMO-123, 'DEMO-123']\n", "names DEMO-123 twice"},
		{"duplicate field", base + "codex_issues: []\n" + scopedCodexIssues, "codex_issues is set twice"},
		{"project-wide Codex", base + scopedCodexIssues + "worker_backends: {implementer: codex}\n", "requires worker_backends.implementer to be omp"},
		{"project-wide Claude", base + scopedCodexIssues + "worker_backends: {implementer: claude}\n", "requires worker_backends.implementer to be omp"},
		{"tmux", minimalFile + "codex_issues: [DEMO-123]\n", "requires actors"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err == nil || !strings.Contains(err.Error(), "codex_issues") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("LoadForValidation error = %v, want codex_issues and %q", err, tc.want)
			}
		})
	}
}

// codex_issues under actors: an issue's actor keeps its volume, and the Codex thread on it, for the
// issue's life, so a listed issue needs nothing more of its own. The listed issues' implementers run on Codex, and every
// other issue's on the configured Oh My Pi. The refusals that hold on any runtime still hold, and so
// do the actors case's Codex checks: the block's env names an https gateway and a model Codex runs.
// tmux, which keeps no volume of an issue, still refuses the key.
func TestScopedCodexOnTheActorsRuntime(t *testing.T) {
	t.Parallel()
	const route = "      LEGION_MODEL_ROUTE: gateway\n"
	const listed = "codex_issues: [DEMO-123, DEMO-124]\n"
	gateway := func(base, model string) string {
		return route + "      LEGION_CODEX_BASE_URL: " + base + "\n      LEGION_CODEX_MODEL: " + model + "\n"
	}
	actors := func(env, tail string) string { return actorsFile(t, route, env) + tail }
	served := gateway("https://models.example/v1", "openai/gpt-example:xhigh")
	cfg, err := LoadForValidation(writeConfigFile(t, actors(served, listed)), noEnv)
	if err != nil {
		t.Fatalf("codex_issues beside an Oh My Pi implementer under actors: %v", err)
	}
	if cfg.Runtime.Name != RuntimeActors || cfg.BackendFor(claim.RoleImplementer) != runtime.BackendOmp {
		t.Fatalf("runtime = %s, implementer %s; want actors and omp", cfg.Runtime.Name, cfg.BackendFor(claim.RoleImplementer))
	}
	if got := cfg.Backends(); !slices.Equal(got, []runtime.Backend{runtime.BackendOmp, runtime.BackendCodex}) {
		t.Errorf("Backends() = %v, want [omp codex]", got)
	}
	for _, tc := range []struct {
		issue string
		role  claim.Role
		want  runtime.Backend
	}{
		{"DEMO-123", claim.RoleImplementer, runtime.BackendCodex},
		{"DEMO-124", claim.RoleImplementer, runtime.BackendCodex},
		{"DEMO-125", claim.RoleImplementer, runtime.BackendOmp},
		{"DEMO-123", claim.RoleArchitect, runtime.BackendOmp},
		{"DEMO-123", claim.RoleReviewer, runtime.BackendOmp},
	} {
		if got := cfg.BackendForIssue(tc.issue, tc.role); got != tc.want {
			t.Errorf("BackendForIssue(%s, %s) = %s, want %s", tc.issue, tc.role, got, tc.want)
		}
	}
	for _, tc := range []struct{ name, file, want string }{
		{"another project", actors(served, "codex_issues: [OTHER-123]\n"), "must belong to project DEMO"},
		{"project-wide Codex", actors(served, listed+"worker_backends: {implementer: codex}\n"), "requires worker_backends.implementer to be omp"},
		{"no gateway", actors(route, listed), runtime.CodexURLVariable},
		{"an http gateway", actors(gateway("http://models.example/v1", "openai/gpt-example:xhigh"), listed), "https"},
		{"a model Codex cannot run", actors(gateway("https://models.example/v1", "anthropic/example"), listed), runtime.CodexModelVariable},
		{"tmux", minimalFile + "runtime:\n  tmux:\n    pane_env:\n      LEGION_CODEX_BASE_URL: https://models.example/v1\n" +
			"      LEGION_CODEX_MODEL: openai/gpt-example:xhigh\n      LEGION_CODEX_TOKEN_FILE: /var/run/operator/token\n" + listed,
			"requires actors"},
	} {
		if _, err := LoadForValidation(writeConfigFile(t, tc.file), noEnv); err == nil ||
			!strings.Contains(err.Error(), codexIssuesKey) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: LoadForValidation = %v, want a codex_issues refusal naming %q", tc.name, err, tc.want)
		}
	}
}

func TestCodexArchitectIsRefused(t *testing.T) {
	_, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_backends: {architect: codex}\n"), noEnv)
	if err == nil || !strings.Contains(err.Error(), "which runs only implementer") {
		t.Fatalf("Codex architect: %v", err)
	}
}

func TestBackendsAreTheBackendsInUse(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		want       []runtime.Backend
	}{
		{"no worker_backends", "", []runtime.Backend{runtime.BackendOmp}},
		{"one role on claude", "worker_backends: {implementer: claude}\n", []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude}},
		{"every phase worker on claude", "worker_backends: {planner: claude, implementer: claude, tester: claude, reviewer: claude, merger: claude}\n",
			[]runtime.Backend{runtime.BackendOmp, runtime.BackendClaude}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+tc.line), noEnv)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.Backends(); !slices.Equal(got, tc.want) {
				t.Errorf("Backends() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestModelKeyCommandConfig(t *testing.T) {
	const command = "cat /var/run/operator/token"
	const role = "worker_backends: {reviewer: claude}\n"
	const provider = "provider_keys: {ANTHROPIC_API_KEY: ANTHROPIC_API_KEY_TEST}\n"
	for _, tc := range []struct {
		name, auth, wantCommand, wantError string
	}{
		{"project Claude", "model_key_command: " + command + "\n", command, ""},
		{"native sign-in", "", "", ""},
		{"environment key", provider, "", ""},
		{"empty", "model_key_command: '   '\n", "", "model_key_command must not be empty"},
		{"null", "model_key_command:\n", "", "model_key_command must not be empty"},
		{"credential", "model_key_command: sk-ant-api03-fakeA1B2C3D4E5F6G7H8I9J0\n", "", "model_key_command must be the command that prints the credential"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+role+tc.auth), noEnv)
			if tc.wantError == "" {
				if err != nil {
					t.Fatal("loading the Claude configuration failed")
				}
				if cfg.ModelKeyCommand != tc.wantCommand {
					t.Error("the loaded Claude configuration held the wrong model key command")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("expected a configuration refusal containing %q (refused: %t)", tc.wantError, err != nil)
			}
			if strings.Contains(err.Error(), "sk-ant-api03-") {
				t.Error("the refusal contains the credential")
			}
		})
	}
}

func TestWorkerBackendsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, line, want string
	}{
		{"a list", "worker_backends: [implementer]",
			"worker_backends must be a mapping of a Legion role to its backend (claude, codex, omp), e.g. {implementer: claude}"},
		{"the architect on claude", "worker_backends: {architect: claude}",
			"worker_backends.architect is claude (Claude Code), which runs only planner, implementer, tester, reviewer, merger: " +
				"the architect's loop and the controller's are proven only on Oh My Pi; Legion's live proofs cover the phase workers' loops on Claude Code. " +
				"The architect and the controller run on it where acp_roles names them"},
		{"the controller on claude", "worker_backends: {controller: claude}",
			"worker_backends.controller is claude (Claude Code), which runs only planner, implementer, tester, reviewer, merger: " +
				"the architect's loop and the controller's are proven only on Oh My Pi; Legion's live proofs cover the phase workers' loops on Claude Code. " +
				"The architect and the controller run on it where acp_roles names them"},
		{"the sub-owner", "worker_backends: {sub-owner: omp}",
			`worker_backends names "sub-owner", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller)`},
		{"an unknown role on claude", "worker_backends: {coder: claude}",
			"worker_backends.coder is claude (Claude Code), which runs only planner, implementer, tester, reviewer, merger: " +
				"the architect's loop and the controller's are proven only on Oh My Pi; Legion's live proofs cover the phase workers' loops on Claude Code. " +
				"The architect and the controller run on it where acp_roles names them"},
		{"an unknown backend", "worker_backends: {implementer: unknown}",
			`worker_backends.implementer must be one of claude, codex, omp (got "unknown")`},
		{"a backend that is not a scalar", "worker_backends: {implementer: [claude]}",
			"worker_backends.implementer must be one of claude, codex, omp"},
		{"a role named twice", "worker_backends: {implementer: claude, implementer: omp}",
			"worker_backends names implementer twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+tc.line+"\n"), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Load error = %v, want %q", err, tc.want)
			}
		})
	}
}
