package config

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
	for _, role := range []string{"planner", "implementer", "tester", "reviewer", "merger"} {
		for name, file := range map[string]string{"Kubernetes": kubernetesFile, "tmux": minimalFile} {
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

// Under the actor runtime acp_roles may name the controller, whose program reads no task: its launcher then runs the
// program, and closes and opens the controller's turn admission for a quiet suspend. Outside the actor runtime, or
// with the controller on a backend other than Claude Code, the file is refused.
//
// Control (run first): the reader refuses the controller under runtime.actors as no issue role, and the case fails.
func TestACPRolesNamesTheControllerOnlyInItsActor(t *testing.T) {
	const claudeController = "worker_backends: {controller: claude}\n"
	cfg, err := LoadForValidation(writeConfigFile(t, actorsFile(t, "", "")+claudeController+"acp_roles: [controller]\n"), noEnv)
	if err != nil {
		t.Fatalf("under runtime.actors, acp_roles: [controller] = %v, want the file loaded", err)
	}
	if !cfg.ACPRole(claim.RoleController) || cfg.ACPRole(claim.RoleImplementer) {
		t.Errorf("ACPRole(controller) = %t and ACPRole(implementer) = %t, want the controller alone", cfg.ACPRole(claim.RoleController),
			cfg.ACPRole(claim.RoleImplementer))
	}
	for name, tc := range map[string]struct{ file, want string }{
		"under tmux":                      {minimalFile + claudeController + "acp_roles: [controller]\n", "runtime.actors"},
		"under Kubernetes":                {kubernetesFile + claudeController + "acp_roles: [controller]\n", "runtime.actors"},
		"with the controller on Oh My Pi": {actorsFile(t, "", "") + "acp_roles: [controller]\n", "worker_backends.controller"},
	} {
		if _, err := LoadForValidation(writeConfigFile(t, tc.file), noEnv); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s, acp_roles: [controller] = %v, want a refusal naming %s", name, err, tc.want)
		}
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
	for name, tc := range map[string]struct{ file, want string }{
		"a role whose backend is not Claude Code": {
			kubernetesFile + "acp_roles: [implementer]\n",
			"worker_backends.implementer",
		},
		"a role whose text is not ready": {
			kubernetesFile + "acp_roles: [architect]\n",
			"only these roles",
		},
		"a name that is no issue role": {
			kubernetesFile + claudeImplementer + "acp_roles: [cook]\n",
			"cook",
		},
		"a role named twice": {
			kubernetesFile + claudeImplementer + "acp_roles: [implementer, implementer]\n",
			"twice",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.file), noEnv)
			if err == nil {
				t.Fatalf("LoadForValidation took the file, want a refusal naming %q", tc.want)
			}
			if !strings.Contains(strings.ToLower(err.Error()), tc.want) {
				t.Errorf("the refusal is %q, want it to name %q", err, tc.want)
			}
		})
	}
}
