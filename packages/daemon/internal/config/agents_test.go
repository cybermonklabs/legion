package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const claudeImplementer = "worker_backends: {implementer: claude}\n"

func TestEachRoleRunsOnEachProgram(t *testing.T) {
	for name, deployment := range map[string]struct {
		file    string
		backend runtime.Backend
	}{
		"Claude Code under Kubernetes": {kubernetesFile, runtime.BackendClaude},
		"Claude Code under tmux":       {minimalFile, runtime.BackendClaude},
		"Oh My Pi under Kubernetes":    {kubernetesFile, runtime.BackendOmp},
		"Oh My Pi under tmux":          {minimalFile, runtime.BackendOmp},
	} {
		for _, role := range claim.Roles {
			t.Run(name+", "+string(role), func(t *testing.T) {
				cfg, err := LoadForValidation(writeConfigFile(t, fmt.Sprintf("%sworker_backends: {%s: %s}\n", deployment.file, role, deployment.backend)), noEnv)
				if err != nil {
					t.Fatal(err)
				}
				if got := cfg.BackendFor(role); got != deployment.backend {
					t.Errorf("the %s runs %s, want %s", role, got, deployment.backend)
				}
			})
		}
	}
}

func TestAControllerRunsAnotherProgramOnlyWhereTheDaemonLaunchesIt(t *testing.T) {
	for name, file := range map[string]string{"Kubernetes": kubernetesFile, "tmux": minimalFile} {
		const setting = "worker_backends: {controller: claude}\n"
		if _, err := LoadForValidation(writeConfigFile(t, file+"controller: daemon\n"+setting), noEnv); err != nil {
			t.Errorf("%s, with a controller that the daemon launches: %v", name, err)
		}
		if _, err := LoadForValidation(writeConfigFile(t, file+"worker_backends: {controller: omp}\n"), noEnv); err != nil {
			t.Errorf("%s, with a controller on Oh My Pi that a person starts: %v", name, err)
		}
		_, err := LoadForValidation(writeConfigFile(t, file+setting), noEnv)
		if err == nil || !strings.Contains(err.Error(), "worker_backends.controller is claude, which needs controller: daemon") {
			t.Errorf("%s, with a controller that a person starts: %v, want a refusal that names controller: daemon", name, err)
		}
	}
}

func TestATmuxDeploymentNeedsTheDispatchTokenOfItsPanes(t *testing.T) {
	cfg := Config{DispatchURL: "https://dispatch.example", DispatchTokenBroker: true, Runtime: Runtime{Name: "tmux"}}
	if err := checkAgents(cfg); err == nil || !strings.Contains(err.Error(), "dispatch_token_file") {
		t.Errorf("checkAgents = %v, want a refusal that names dispatch_token_file", err)
	}
	cfg.DispatchTokenFile = "/etc/legion/dispatch-token"
	if err := checkAgents(cfg); err != nil {
		t.Errorf("with the file, checkAgents = %v", err)
	}
	cfg.DispatchURL, cfg.DispatchTokenFile = "", ""
	if err := checkAgents(cfg); err != nil {
		t.Errorf("without Dispatch, checkAgents = %v", err)
	}
}

func TestAKubernetesDeploymentNeedsTheExchangeAudienceOfItsPods(t *testing.T) {
	for name, file := range map[string]string{
		"without a secrets broker":     withoutSecrets(kubernetesFile),
		"without an exchange audience": strings.Replace(kubernetesFile, "      exchange_audience: legion-broker-exchange\n", "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, file), noEnv)
			if err == nil || !strings.Contains(err.Error(), "runtime kubernetes needs runtime.kubernetes.agent_secrets.exchange_audience") {
				t.Errorf("LoadForValidation = %v, want a refusal that names exchange_audience", err)
			}
		})
	}
}

func TestEachRoleRunsOnCodexInAPodWithoutAMicroVM(t *testing.T) {
	const pod = "    pod:\n      env: {NATS_AUTH: broker, LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: 'openai/gpt-example:xhigh'}\n"
	const backends = "controller: daemon\nworker_backends: {architect: codex, planner: codex, implementer: codex, tester: codex, reviewer: codex, merger: codex, controller: codex}\n"
	const command = "model_key_command: print-the-key\n"
	project := brokeredCodexKubernetes + pod
	cfg, err := LoadForValidation(writeConfigFile(t, project+backends+command), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range claim.LegionRoles {
		if got := cfg.BackendFor(role); got != runtime.BackendCodex {
			t.Errorf("the %s runs %s, want Codex", role, got)
		}
	}
	projected := project + "      volumes: [{name: gateway, projected: {sources: [{service_account_token: {audience: model.example, path: token}}]}}]\n" +
		"      volume_mounts: [{volume: gateway, mount_path: /var/run/operator}]\n"
	if _, err := LoadForValidation(writeConfigFile(t, projected+backends), noEnv); err != nil {
		t.Errorf("with a projected token in place of the command: %v", err)
	}
	for name, tc := range map[string]struct{ file, want string }{
		"no key":                       {project + backends, "model_key_command"},
		"no login at Envoy of its own": {strings.Replace(project, "NATS_AUTH: broker, ", "", 1) + backends + command, "NATS_AUTH: broker"},
		"no model":                     {strings.Replace(project, "openai/gpt-example:xhigh", "anthropic/example", 1) + backends + command, "LEGION_CODEX_MODEL"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadForValidation(writeConfigFile(t, tc.file), noEnv); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("LoadForValidation = %v, want a refusal that names %q", err, tc.want)
			}
		})
	}
}

func TestAnAgentTakesItsModelKeyFromACommand(t *testing.T) {
	const command = "cat /etc/model-key"
	for name, file := range map[string]string{"Kubernetes": kubernetesFile, "tmux": minimalFile} {
		cfg, err := LoadForValidation(writeConfigFile(t, file+claudeImplementer+"model_key_command: "+command+"\n"), noEnv)
		if err != nil {
			t.Fatalf("under %s: %v", name, err)
		}
		if cfg.ModelKeyCommand != command {
			t.Errorf("under %s the command is %q, want %q", name, cfg.ModelKeyCommand, command)
		}
	}
}

func TestASelectedVirtualWorkspaceIsRefused(t *testing.T) {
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
			_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+microVMProjectBlock+tc.virtual), noEnv)
			if !tc.refused {
				if err != nil {
					t.Errorf("LoadForValidation = %v, want the file loaded", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "runtime.kubernetes.sandbox.virtual selects issues or repositories") {
				t.Errorf("LoadForValidation = %v, want a refusal that names the setting", err)
			}
		})
	}
}
