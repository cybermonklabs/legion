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
	for name, file := range map[string]string{"Kubernetes": kubernetesFile + exchangeAudienceBlock, "tmux": minimalFile} {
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

func TestACPRolesRunsEachRoleOnCodexWithoutAMicroVM(t *testing.T) {
	const pod = "    pod:\n      env: {NATS_AUTH: broker, LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: 'openai/gpt-example:xhigh'}\n"
	const roles = "controller: daemon\nacp_roles: [architect, planner, implementer, tester, reviewer, merger, controller]\n"
	const backends = "worker_backends: {architect: codex, planner: codex, implementer: codex, tester: codex, reviewer: codex, merger: codex, controller: codex}\n"
	const command = "model_key_command: print-the-key\n"
	project := brokeredCodexKubernetes + pod
	cfg, err := LoadForValidation(writeConfigFile(t, project+roles+backends+command), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range claim.RolesByCommand {
		if !cfg.ACPRole(role) || cfg.BackendFor(role) != runtime.BackendCodex {
			t.Errorf("the %s runs %s, acp %t, want Codex over ACP", role, cfg.BackendFor(role), cfg.ACPRole(role))
		}
	}
	projected := project + "      volumes: [{name: gateway, projected: {sources: [{service_account_token: {audience: model.example, path: token}}]}}]\n" +
		"      volume_mounts: [{volume: gateway, mount_path: /var/run/operator}]\n"
	if _, err := LoadForValidation(writeConfigFile(t, projected+roles+backends), noEnv); err != nil {
		t.Errorf("with a projected token in place of the command: %v", err)
	}
	for name, tc := range map[string]struct{ file, want string }{
		"no key":                       {project + roles + backends, "model_key_command"},
		"no login at Envoy of its own": {strings.Replace(project, "NATS_AUTH: broker, ", "", 1) + roles + backends + command, "NATS_AUTH: broker"},
		"a planner that acp_roles does not name": {project + "acp_roles: [implementer]\n" +
			"worker_backends: {planner: codex, implementer: codex}\n" + command, "worker_backends.planner is codex (Codex), which runs only implementer"},
		"no model":                  {strings.Replace(project, "openai/gpt-example:xhigh", "anthropic/example", 1) + roles + backends + command, "LEGION_CODEX_MODEL"},
		"issues on the bridge also": {brokeredCodexKubernetes + scopedCodexMicroVM + scopedCodexPod + scopedCodexIssues + "acp_roles: [planner]\nworker_backends: {planner: codex}\n" + command, "codex_issues"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadForValidation(writeConfigFile(t, tc.file), noEnv); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("LoadForValidation = %v, want a refusal that names %q", err, tc.want)
			}
		})
	}
}

// Under tmux the launcher of a pane runs Codex, and Codex reads the key of the model gateway from the file of the panes.
func TestACPRolesRunsEachRoleOnCodexUnderTmux(t *testing.T) {
	const token = "      LEGION_CODEX_TOKEN_FILE: /var/run/operator/token\n"
	const gateway = "runtime:\n  tmux:\n    pane_env:\n      LEGION_CODEX_BASE_URL: https://models.example/v1\n" +
		"      LEGION_CODEX_MODEL: codex-example\n"
	const roles = "controller: daemon\nacp_roles: [architect, planner, implementer, tester, reviewer, merger, controller]\n"
	const backends = "worker_backends: {architect: codex, planner: codex, implementer: codex, tester: codex, reviewer: codex, merger: codex, controller: codex}\n"
	cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+gateway+token+roles+backends), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range claim.RolesByCommand {
		if !cfg.ACPRole(role) || cfg.BackendFor(role) != runtime.BackendCodex {
			t.Errorf("the %s runs %s, acp %t, want Codex over ACP", role, cfg.BackendFor(role), cfg.ACPRole(role))
		}
	}
	if cfg.PanesUseOnlyTheBroker() {
		t.Error("PanesUseOnlyTheBroker() = true, want the token of dispatch_token_file for the launchers of the panes")
	}
	_, err = LoadForValidation(writeConfigFile(t, minimalFile+gateway+roles+backends), noEnv)
	if err == nil || !strings.Contains(err.Error(), "LEGION_CODEX_TOKEN_FILE") {
		t.Errorf("without the token file of the gateway: %v, want a refusal that names LEGION_CODEX_TOKEN_FILE", err)
	}
}

func TestACPRolesTakesAModelKeyFromACommand(t *testing.T) {
	const command = "cat /etc/model-key"
	for name, file := range map[string]string{"Kubernetes": kubernetesFile + exchangeAudienceBlock, "tmux": minimalFile} {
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
			file := kubernetesFile + microVMProjectBlock + tc.virtual + exchangeAudienceBlock + claudeImplementer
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
	for name, tc := range map[string]struct{ file, roles, want string }{
		"a Kubernetes role without a secrets broker": {
			kubernetesFile + claudeImplementer, "implementer", "runtime.kubernetes.agent_secrets.exchange_audience",
		},
		"a Kubernetes role without an exchange audience": {
			kubernetesFile + strings.Replace(exchangeAudienceBlock, "      exchange_audience: legion-broker-exchange\n", "", 1) + claudeImplementer, "implementer",
			"runtime.kubernetes.agent_secrets.exchange_audience",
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
