package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const claudeImplementer = "worker_backends: {implementer: claude}\n"

func TestACPRolesNamesNoRoleByDefault(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, role := range claim.Roles {
		if cfg.ACPRole(role) {
			t.Errorf("ACPRole(%s) = true, want false: without the setting every role keeps the old way", role)
		}
	}
}

func TestACPRolesNamesTheImplementerOfAClaudeDeployment(t *testing.T) {
	for name, file := range map[string]string{"actors": actorsBase, "tmux": minimalFile} {
		cfg, err := LoadForValidation(writeConfigFile(t, file+claudeImplementer+"acp_roles: [implementer]\n"), noEnv)
		if err != nil {
			t.Fatalf("under %s: %v", name, err)
		}
		if !cfg.ACPRole(claim.RoleImplementer) {
			t.Errorf("under %s ACPRole(implementer) = false, want true", name)
		}
		if cfg.ACPRole(claim.RoleReviewer) {
			t.Errorf("under %s ACPRole(reviewer) = true, want false: the setting names the implementer alone", name)
		}
	}
}

func TestACPRolesTakesEachRoleWhoseTextsNameOnlyCommands(t *testing.T) {
	for name, deployment := range map[string]struct {
		file    string
		backend runtime.Backend
	}{
		"Claude Code under actors": {actorsBase, runtime.BackendClaude},
		"Claude Code under tmux":   {minimalFile, runtime.BackendClaude},
		"Oh My Pi under actors":    {actorsBase, runtime.BackendOmp},
		"Oh My Pi under tmux":      {minimalFile, runtime.BackendOmp},
	} {
		for _, role := range claim.Roles {
			t.Run(name+", "+string(role), func(t *testing.T) {
				cfg, err := LoadForValidation(writeConfigFile(t, fmt.Sprintf("%sworker_backends: {%s: %s}\nacp_roles: [%s]\n",
					deployment.file, role, deployment.backend, role)), noEnv)
				if err != nil {
					t.Fatal(err)
				}
				if got := cfg.BackendFor(role); got != deployment.backend {
					t.Errorf("the %s runs %s, want %s", role, got, deployment.backend)
				}
				for _, other := range claim.Roles {
					if cfg.ACPRole(other) != (other == role) {
						t.Errorf("acp_roles: [%s] gives ACPRole(%s) = %t", role, other, cfg.ACPRole(other))
					}
				}
			})
		}
	}
}

func TestACPRolesTakesTheControllerOnlyWhereTheDaemonLaunchesIt(t *testing.T) {
	for name, deployment := range map[string]struct {
		file    string
		backend runtime.Backend
	}{
		"Claude Code under tmux": {minimalFile, runtime.BackendClaude},
		"Oh My Pi under actors":  {actorsBase, runtime.BackendOmp},
		"Oh My Pi under tmux":    {minimalFile, runtime.BackendOmp},
	} {
		setting := fmt.Sprintf("worker_backends: {controller: %s}\nacp_roles: [controller]\n", deployment.backend)
		cfg, err := LoadForValidation(writeConfigFile(t, deployment.file+"controller: daemon\n"+setting), noEnv)
		if err != nil {
			t.Errorf("%s, with a controller that the daemon launches: %v", name, err)
		} else if !cfg.ACPRole(claim.RoleController) || slices.ContainsFunc(claim.Roles, cfg.ACPRole) {
			t.Errorf("%s: acp_roles: [controller] gives the roles %v", name, cfg.ACPRoles)
		}
		_, err = LoadForValidation(writeConfigFile(t, deployment.file+setting), noEnv)
		if err == nil || !strings.Contains(err.Error(), "acp_roles names controller, which needs controller: daemon") {
			t.Errorf("%s, with a controller that a person starts: %v, want a refusal that names controller: daemon", name, err)
		}
	}
}

// A project whose every role runs on Oh My Pi, the default, names them all at once.
func TestACPRolesTakesEveryRoleOfAnOhMyPiDeploymentTogether(t *testing.T) {
	for name, file := range map[string]string{"actors": actorsBase, "tmux": minimalFile} {
		cfg, err := LoadForValidation(writeConfigFile(t, file+"controller: daemon\nacp_roles: ["+runtime.JoinRoles(claim.RolesByCommand)+"]\n"), noEnv)
		if err != nil {
			t.Fatalf("under %s: %v", name, err)
		}
		for _, role := range claim.RolesByCommand {
			if !cfg.ACPRole(role) || cfg.BackendFor(role) != runtime.BackendOmp {
				t.Errorf("under %s the %s runs %s, acp %t, want Oh My Pi over ACP", name, role, cfg.BackendFor(role), cfg.ACPRole(role))
			}
		}
	}
}

func TestACPRolesOfATmuxDeploymentNeedTheDispatchTokenOfTheirPanes(t *testing.T) {
	cfg := Config{DispatchURL: "https://dispatch.example", DispatchTokenBroker: true, Runtime: Runtime{Name: "tmux"},
		WorkerBackends: map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendCodex}}
	if err := checkACPRoles(cfg); err != nil || !cfg.PanesUseOnlyTheBroker() {
		t.Fatalf("control: without acp_roles, checkACPRoles = %v and PanesUseOnlyTheBroker() = %t, want a deployment that needs no token", err, cfg.PanesUseOnlyTheBroker())
	}
	cfg.ACPRoles = []claim.Role{claim.RoleTester}
	if err := checkACPRoles(cfg); err == nil || !strings.Contains(err.Error(), "dispatch_token_file") {
		t.Errorf("checkACPRoles = %v, want a refusal that names dispatch_token_file", err)
	}
	cfg.DispatchTokenFile = "/etc/legion/dispatch-token"
	if err := checkACPRoles(cfg); err != nil || cfg.PanesUseOnlyTheBroker() {
		t.Errorf("with the file, checkACPRoles = %v and PanesUseOnlyTheBroker() = %t, want the token for the panes", err, cfg.PanesUseOnlyTheBroker())
	}
}

// Of the roles of an issue that codex_issues lists, only the implementer runs Codex.
func TestACPRolesTakesTheOtherRolesBesideIssuesThatRunCodex(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, scopedCodexActors+scopedCodexIssues+"acp_roles: [planner, tester, reviewer, merger]\n"), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ACPRole(claim.RoleReviewer) || cfg.ACPRole(claim.RoleImplementer) || len(cfg.CodexIssues) == 0 {
		t.Errorf("acp_roles is %v with codex_issues %v, want the four roles beside them", cfg.ACPRoles, cfg.CodexIssues)
	}
}

func TestACPRolesTakesAModelKeyFromACommand(t *testing.T) {
	const command = "cat /etc/model-key"
	for name, file := range map[string]string{"actors": actorsBase, "tmux": minimalFile} {
		cfg, err := LoadForValidation(writeConfigFile(t, file+claudeImplementer+"acp_roles: [implementer]\nmodel_key_command: "+command+"\n"), noEnv)
		if err != nil {
			t.Fatalf("under %s: %v", name, err)
		}
		if !cfg.ACPRole(claim.RoleImplementer) || cfg.ModelKeyCommand != command {
			t.Errorf("under %s ACPRole(implementer) = %t with the command %q, want true with %q", name, cfg.ACPRole(claim.RoleImplementer), cfg.ModelKeyCommand, command)
		}
	}
}

func TestACPRolesRefusesWhatTheFirstVersionCannotRun(t *testing.T) {
	const codexImplementer = "worker_backends: {implementer: codex}\n"
	const route = "      LEGION_MODEL_ROUTE: gateway\n"
	codexGateway := strings.Replace(actorsBase, route,
		route+"      LEGION_CODEX_BASE_URL: https://models.example/v1\n      LEGION_CODEX_MODEL: codex-example\n", 1)
	for name, tc := range map[string]struct{ file, roles, want string }{
		"a role on Codex under tmux": {
			minimalFile + "runtime:\n  tmux:\n    pane_env:\n      LEGION_CODEX_BASE_URL: https://models.example/v1\n" +
				"      LEGION_CODEX_MODEL: codex-example\n      LEGION_CODEX_TOKEN_FILE: /var/run/operator/token\n" +
				codexImplementer, "implementer", "on Codex",
		},
		"a role on Codex under actors":              {codexGateway + codexImplementer, "implementer", "on Codex"},
		"issues that run Codex":                     {scopedCodexActors + scopedCodexIssues, "implementer", "codex_issues"},
		"a name that is no issue role":              {actorsBase + claudeImplementer, "cook", "cook"},
		"a role named twice":                        {actorsBase + claudeImplementer, "implementer, implementer", "twice"},
		"the controller that the operator launches": {actorsFile(t, "", ""), "controller", "controller: daemon"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadForValidation(writeConfigFile(t, tc.file), noEnv); err != nil {
				t.Fatalf("control: without acp_roles, LoadForValidation = %v, want the file loaded", err)
			}
			_, err := LoadForValidation(writeConfigFile(t, tc.file+"acp_roles: ["+tc.roles+"]\n"), noEnv)
			if err == nil || !strings.Contains(err.Error(), acpRolesKey) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("LoadForValidation = %v, want a refusal that names %s and %q", err, acpRolesKey, tc.want)
			}
		})
	}
}

// Under runtime.actors, acp_roles names the controller, whose program runs on Oh My Pi and reads no task, where the
// daemon launches the controller; and an issue role on Oh My Pi, which the actor's start runs.
//
// Control (run first): a read that takes no controller fails the case.
func TestACPRolesNamesTheControllerAndTheImplementerOnOhMyPiUnderActors(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")+"controller: daemon\nacp_roles: [controller, implementer]\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation = %v, want the controller and the implementer on Oh My Pi over ACP under the actors", err)
	}
	for _, role := range []claim.Role{claim.RoleController, claim.RoleImplementer} {
		if !cfg.ACPRole(role) || cfg.BackendFor(role) != runtime.BackendOmp {
			t.Errorf("the %s runs %s, acp %t, want Oh My Pi over ACP", role, cfg.BackendFor(role), cfg.ACPRole(role))
		}
	}
}

// Under runtime.actors the controller's program runs on Oh My Pi only: the actor's start runs no other program for
// it (actorstart), so acp_roles refuses the controller on Claude Code there.
//
// Control (run first): a check that takes the controller on any backend under the actors fails the case.
func TestACPRolesRefusesTheControllerOnClaudeCodeUnderActors(t *testing.T) {
	_, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")+"controller: daemon\nworker_backends: {controller: claude}\nacp_roles: [controller]\n"), noEnv)
	if err == nil || !strings.Contains(err.Error(), "acp_roles names the controller, whose program runs on omp only under runtime.actors") {
		t.Errorf("LoadForValidation = %v, want the controller on Claude Code refused under the actors", err)
	}
}
