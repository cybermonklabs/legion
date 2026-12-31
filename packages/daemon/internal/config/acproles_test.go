package config

import (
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

func TestACPRolesNamesTheImplementerOfAKubernetesDeployment(t *testing.T) {
	for backend, setting := range map[runtime.Backend]string{runtime.BackendClaude: claudeImplementer, runtime.BackendOmp: ""} {
		t.Run(string(backend), func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+setting+"acp_roles: [implementer]\n"), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if !cfg.ACPRole(claim.RoleImplementer) || cfg.BackendFor(claim.RoleImplementer) != backend {
				t.Errorf("the implementer runs %s, acp %t, want %s with the launcher's way", cfg.BackendFor(claim.RoleImplementer), cfg.ACPRole(claim.RoleImplementer), backend)
			}
			if cfg.ACPRole(claim.RoleReviewer) {
				t.Errorf("ACPRole(reviewer) = true, want false: the setting names the implementer alone")
			}
		})
	}
}

const codexPod = `    pod:
      env: {LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: codex-example}
      volumes: [{name: gateway, projected: {sources: [{service_account_token: {audience: model.example, path: token}}]}}]
      volume_mounts: [{volume: gateway, mount_path: /var/run/operator}]
`

const codexACPImplementer = "worker_backends: {implementer: codex}\nacp_roles: [implementer]\n"

func TestACPRolesTakesACodexImplementerWhoseVolumeGoesWithItsPod(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, brokeredCodexKubernetes+codexPod+codexACPImplementer), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	if !cfg.ACPRole(claim.RoleImplementer) || cfg.BackendFor(claim.RoleImplementer) != "codex" {
		t.Errorf("the implementer runs %s, acp %v, want codex with the launcher's way", cfg.BackendFor(claim.RoleImplementer), cfg.ACPRole(claim.RoleImplementer))
	}
	if _, err := LoadForValidation(writeConfigFile(t, brokeredCodexKubernetes+codexPod+"worker_backends: {implementer: codex}\n"), noEnv); err == nil {
		t.Error("LoadForValidation took a Codex implementer of the old way without a kept volume, which holds its conversation there")
	}
}

func TestACPRolesNamesTheSettingThatACodexImplementerLacks(t *testing.T) {
	without := func(line string) string {
		body := brokeredCodexKubernetes + codexPod
		if !strings.Contains(body, line) {
			t.Fatalf("the fixture has no %q", line)
		}
		return strings.Replace(body, line, "", 1) + codexACPImplementer
	}
	for name, tc := range map[string]struct {
		file string
		want []string
	}{
		"no gateway": {
			without("LEGION_CODEX_BASE_URL: 'https://models.example/v1', "),
			[]string{"runtime.kubernetes.pod.env", "LEGION_CODEX_BASE_URL"},
		},
		"no model": {
			without(", LEGION_CODEX_MODEL: codex-example"),
			[]string{"runtime.kubernetes.pod.env", "LEGION_CODEX_MODEL"},
		},
		"no token for the gateway": {
			without("      volume_mounts: [{volume: gateway, mount_path: /var/run/operator}]\n"),
			[]string{"runtime.kubernetes.pod.volumes", "runtime.kubernetes.pod.volume_mounts", "/var/run/operator/token", "model_key_command"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, tc.file), noEnv)
			if err == nil {
				t.Fatalf("LoadForValidation took the file, want a refusal naming %v", tc.want)
			}
			for _, setting := range tc.want {
				if !strings.Contains(err.Error(), setting) {
					t.Errorf("the refusal is %q, want it to name %q", err, setting)
				}
			}
		})
	}
}

func TestACPRolesTakesAModelKeyFromACommand(t *testing.T) {
	const command = "cat /etc/model-key"
	pod, _, _ := strings.Cut(codexPod, "      volumes:")
	for name, file := range map[string]string{
		"Claude Code":                     kubernetesFile + claudeImplementer + "acp_roles: [implementer]\n",
		"Codex without a projected token": brokeredCodexKubernetes + pod + codexACPImplementer,
		"Codex beside a projected token":  brokeredCodexKubernetes + codexPod + codexACPImplementer,
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, file+"model_key_command: "+command+"\n"), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if !cfg.ACPRole(claim.RoleImplementer) || cfg.ModelKeyCommand != command {
				t.Errorf("ACPRole(implementer) = %t with the command %q, want true with %q", cfg.ACPRole(claim.RoleImplementer), cfg.ModelKeyCommand, command)
			}
		})
	}
}

func TestACPRolesRefusesWhatTheFirstVersionCannotRun(t *testing.T) {
	for name, tc := range map[string]struct{ file, want string }{
		"issues that run a Codex of the old way": {
			kubernetesFile + "acp_roles: [implementer]\ncodex_issues: [LEGSMOKE-123]\n",
			"codex_issues",
		},
		"a role beside the implementer": {
			kubernetesFile + claudeImplementer + "acp_roles: [reviewer]\n",
			"implementer",
		},
		"a deployment that is not Kubernetes": {
			minimalFile + claudeImplementer + "acp_roles: [implementer]\n",
			"kubernetes",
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
