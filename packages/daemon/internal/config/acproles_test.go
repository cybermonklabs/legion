package config

import (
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
	for _, role := range []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"} {
		for name, file := range map[string]string{"Kubernetes": kubernetesFile + exchangeAudienceBlock, "tmux": minimalFile} {
			cfg, err := LoadForValidation(writeConfigFile(t, file+"worker_backends: {"+role+": claude}\nacp_roles: ["+role+"]\n"), noEnv)
			if err != nil {
				t.Errorf("under %s, with the %s: %v", name, role, err)
				continue
			}
			for _, other := range claim.Roles {
				if cfg.ACPRole(other) != (string(other) == role) {
					t.Errorf("under %s, acp_roles: [%s] gives ACPRole(%s) = %t", name, role, other, cfg.ACPRole(other))
				}
			}
		}
	}
}

func TestACPRolesTakesTheControllerOnlyWhereTheDaemonLaunchesIt(t *testing.T) {
	const setting = "worker_backends: {controller: claude}\nacp_roles: [controller]\n"
	for name, file := range map[string]string{"Kubernetes": kubernetesFile, "tmux": minimalFile} {
		cfg, err := LoadForValidation(writeConfigFile(t, file+"controller: daemon\n"+setting), noEnv)
		if err != nil {
			t.Errorf("under %s, with a controller that the daemon launches: %v", name, err)
		} else if !cfg.ACPRole(claim.RoleController) || slices.ContainsFunc(claim.Roles, cfg.ACPRole) {
			t.Errorf("under %s, acp_roles: [controller] gives the roles %v", name, cfg.ACPRoles)
		}
		_, err = LoadForValidation(writeConfigFile(t, file+setting), noEnv)
		if err == nil || !strings.Contains(err.Error(), "acp_roles names controller, which needs controller: daemon") {
			t.Errorf("under %s, with a controller that a person starts: %v, want a refusal that names controller: daemon", name, err)
		}
	}
}

func TestACPRolesNamesTheImplementerOfAnOhMyPiDeploymentUnderKubernetes(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+"acp_roles: [implementer]\n"), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ACPRole(claim.RoleImplementer) || cfg.BackendFor(claim.RoleImplementer) != runtime.BackendOmp {
		t.Errorf("the implementer runs %s, acp %t, want Oh My Pi over ACP", cfg.BackendFor(claim.RoleImplementer), cfg.ACPRole(claim.RoleImplementer))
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
		"a role on Oh My Pi under tmux": {minimalFile, "implementer", "runtime.kubernetes"},
		"issues that run Codex": {
			brokeredCodexKubernetes + scopedCodexMicroVM + scopedCodexPod + scopedCodexIssues, "implementer",
			"codex_issues",
		},
		"an architect on Oh My Pi":     {kubernetesFile, "architect", "only for the implementer"},
		"a reviewer on Oh My Pi":       {kubernetesFile, "reviewer", "only for the implementer"},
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
	_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+"worker_backends: {architect: claude}\nacp_roles: [architect]\n"), noEnv)
	if err == nil || !strings.Contains(err.Error(), "acp_roles names architect, which needs runtime.kubernetes.agent_secrets") {
		t.Errorf("error = %v, want the missing key named at the read", err)
	}
}
