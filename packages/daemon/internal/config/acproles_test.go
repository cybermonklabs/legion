package config

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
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

func TestACPRolesNamesTheImplementerOfAClaudeKubernetesDeployment(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+claudeImplementer+"acp_roles: [implementer]\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if !cfg.ACPRole(claim.RoleImplementer) {
		t.Errorf("ACPRole(implementer) = false, want true")
	}
	if cfg.ACPRole(claim.RoleReviewer) {
		t.Errorf("ACPRole(reviewer) = true, want false: the setting names the implementer alone")
	}
}

func TestACPRolesRefusesWhatTheFirstVersionCannotRun(t *testing.T) {
	for name, tc := range map[string]struct{ file, want string }{
		"a role whose backend is not Claude Code": {
			kubernetesFile + "acp_roles: [implementer]\n",
			"worker_backends.implementer",
		},
		"a role beside the implementer": {
			kubernetesFile + claudeImplementer + "acp_roles: [reviewer]\n",
			"implementer",
		},
		"a deployment that is not Kubernetes": {
			minimalFile + claudeImplementer + "acp_roles: [implementer]\n",
			"kubernetes",
		},
		"a model key that comes from a command": {
			kubernetesFile + claudeImplementer + "acp_roles: [implementer]\nmodel_key_command: cat /etc/model-key\n",
			"model_key_command",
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
