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
	for name, file := range map[string]string{"Kubernetes": kubernetesFile, "tmux": minimalFile} {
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
		"Claude Code under Kubernetes": {kubernetesFile + exchangeAudienceBlock, runtime.BackendClaude},
		"Claude Code under tmux":       {minimalFile, runtime.BackendClaude},
		"Oh My Pi under Kubernetes":    {kubernetesFile + exchangeAudienceBlock, runtime.BackendOmp},
		"Oh My Pi under tmux":          {minimalFile, runtime.BackendOmp},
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
		"Claude Code under Kubernetes": {kubernetesFile, runtime.BackendClaude},
		"Claude Code under tmux":       {minimalFile, runtime.BackendClaude},
		"Oh My Pi under Kubernetes":    {kubernetesFile, runtime.BackendOmp},
		"Oh My Pi under tmux":          {minimalFile, runtime.BackendOmp},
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
	for name, file := range map[string]string{"Kubernetes": kubernetesFile + exchangeAudienceBlock, "tmux": minimalFile} {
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
	file := brokeredCodexKubernetes + scopedCodexMicroVM + scopedCodexPod + scopedCodexIssues
	cfg, err := LoadForValidation(writeConfigFile(t, file+"acp_roles: [planner, tester, reviewer, merger]\n"), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ACPRole(claim.RoleReviewer) || cfg.ACPRole(claim.RoleImplementer) || len(cfg.CodexIssues) == 0 {
		t.Errorf("acp_roles is %v with codex_issues %v, want the four roles beside them", cfg.ACPRoles, cfg.CodexIssues)
	}
}

func TestACPRolesTakesAModelKeyFromACommand(t *testing.T) {
	const command = "cat /etc/model-key"
	for name, file := range map[string]string{"Kubernetes": kubernetesFile, "tmux": minimalFile} {
		cfg, err := LoadForValidation(writeConfigFile(t, file+claudeImplementer+"acp_roles: [implementer]\nmodel_key_command: "+command+"\n"), noEnv)
		if err != nil {
			t.Fatalf("under %s: %v", name, err)
		}
		if !cfg.ACPRole(claim.RoleImplementer) || cfg.ModelKeyCommand != command {
			t.Errorf("under %s ACPRole(implementer) = %t with the command %q, want true with %q", name, cfg.ACPRole(claim.RoleImplementer), cfg.ModelKeyCommand, command)
		}
	}
}

func TestACPRolesRefusesASelectedVirtualWorkspace(t *testing.T) {
	const cache = "git_cache: 'https://git-cache.example.test'}\n"
	for name, tc := range map[string]struct {
		virtual string
		refused bool
	}{
		"an issue":           {"      virtual: {issues: [LEGSMOKE-9], " + cache, true},
		"a repository":       {"      virtual: {repositories: [acme/widgets], " + cache, true},
		"an empty selection": {"      virtual: {" + cache, false},
		"no virtual block":   {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			file := kubernetesFile + microVMProjectBlock + tc.virtual + claudeImplementer
			if _, err := LoadForValidation(writeConfigFile(t, file), noEnv); err != nil {
				t.Fatalf("control: without acp_roles, LoadForValidation = %v, want the file loaded", err)
			}
			_, err := LoadForValidation(writeConfigFile(t, file+"acp_roles: [implementer]\n"), noEnv)
			if !tc.refused {
				if err != nil {
					t.Errorf("LoadForValidation = %v, want the file loaded", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "acp_roles") || !strings.Contains(err.Error(), "runtime.kubernetes.sandbox.virtual") {
				t.Errorf("LoadForValidation = %v, want a refusal that names both settings", err)
			}
		})
	}
}

func TestACPRolesRefusesWhatTheFirstVersionCannotRun(t *testing.T) {
	const keptVolume = "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, keep_volume: true}}\n"
	for name, tc := range map[string]struct{ file, roles, want string }{
		"a role on Codex": {
			brokeredCodexKubernetes + keptVolume + scopedCodexPod + "worker_backends: {implementer: codex}\n", "implementer",
			"worker_backends.implementer",
		},
		"issues that run Codex": {
			brokeredCodexKubernetes + scopedCodexMicroVM + scopedCodexPod + scopedCodexIssues, "implementer",
			"codex_issues",
		},
		"a name that is no issue role": {kubernetesFile + claudeImplementer, "cook", "cook"},
		"a role named twice":           {kubernetesFile + claudeImplementer, "implementer, implementer", "twice"},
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

func TestACPRolesRefusesAnArchitectWhoseProcessHasNoKey(t *testing.T) {
	for _, backend := range []runtime.Backend{runtime.BackendClaude, runtime.BackendOmp} {
		_, err := LoadForValidation(writeConfigFile(t, fmt.Sprintf("%sworker_backends: {architect: %s}\nacp_roles: [architect]\n", kubernetesFile, backend)), noEnv)
		if err == nil || !strings.Contains(err.Error(), "acp_roles names architect, which needs runtime.kubernetes.agent_secrets") {
			t.Errorf("on %s: error = %v, want the missing key named at the read", backend, err)
		}
	}
}
