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
		"a role whose text is not ready":            {kubernetesFile + claudeImplementer, "architect", "only these roles"},
		"a reviewer on Oh My Pi":                    {kubernetesFile, "reviewer", "only for the implementer"},
		"a name that is no issue role":              {kubernetesFile + claudeImplementer, "cook", "cook"},
		"a role named twice":                        {kubernetesFile + claudeImplementer, "implementer, implementer", "twice"},
		"the controller outside the actors":         {minimalFile + "controller: daemon\n", "controller", "program only in its actor"},
		"the controller that the operator launches": {actorsFile(t, "", ""), "controller", "controller: daemon"},
		"a reviewer on Oh My Pi under the actors":   {actorsFile(t, "", ""), "reviewer", "only for the implementer and the controller"},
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
// daemon launches the controller; and an issue role on Oh My Pi, which the actor's start runs as a pod's does.
//
// Controls (run first): a read that takes no controller, and a check that refuses Oh My Pi under the actors, each
// fail the case.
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
