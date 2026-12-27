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

func TestCodexImplementerConfigOnBothRuntimes(t *testing.T) {
	const selected = "worker_backends: {implementer: codex}\n"
	for name, fixture := range map[string]struct{ config, projection, missing string }{
		"tmux": {
			minimalFile + "runtime:\n  tmux:\n    pane_env:\n      LEGION_CODEX_BASE_URL: https://models.example/v1\n      LEGION_CODEX_MODEL: codex-example\n",
			"      LEGION_CODEX_TOKEN_FILE: /var/run/operator/token\n",
			"LEGION_CODEX_TOKEN_FILE",
		},
		"kubernetes": {
			brokeredCodexKubernetes + "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, keep_volume: true}}\n" +
				"    pod:\n      env: {LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: codex-example}\n",
			"      volumes: [{name: gateway, projected: {sources: [{service_account_token: {audience: model.example, path: token}}]}}]\n" +
				"      volume_mounts: [{volume: gateway, mount_path: /var/run/operator}]\n",
			"rotating service account token",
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

var brokeredCodexKubernetes = strings.Replace(kubernetesWith(dispatchTokenLine, brokerOn),
	"envoy_token_file: /var/run/legion/ENVOY_TOKEN\n", "", 1) + exchangeAudienceBlock

func TestKubernetesCodexRequiresItsOwnBrokerIdentity(t *testing.T) {
	const selected = "worker_backends: {implementer: codex}\n"
	const pod = `    sandbox: {type: microvm, microvm: {compute_class: example-microvm, keep_volume: true}}
    pod:
      service_account: example-worker
      env: {LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: codex-example}
      volumes: [{name: gateway, projected: {sources: [{service_account_token: {audience: model.example, path: token}}]}}]
      volume_mounts: [{volume: gateway, mount_path: /var/run/operator}]
`
	for _, tc := range []struct{ name, body, selection, want string }{
		{"broker and projected identity", brokeredCodexKubernetes, selected, ""},
		{"no exchange identity", strings.Replace(kubernetesWith(dispatchTokenLine, brokerOn)+exchangeAudienceBlock,
			"      exchange_audience: legion-broker-exchange\n", "", 1), selected,
			"dispatch_token_broker needs runtime.kubernetes.agent_secrets.exchange_audience"},
		{"false broker setting with shared bearer", kubernetesWith(dispatchTokenLine, dispatchTokenLine+"dispatch_token_broker: false\n") + exchangeAudienceBlock,
			selected, "Kubernetes Codex requires dispatch_token_broker: true for its role's own Dispatch credential"},
		{"gateway projection has no stable mount", brokeredCodexKubernetes, selected,
			"rotating service account token projected"},
		{"legacy Claude with shared bearer", kubernetesFile, "worker_backends: {implementer: claude}\n", ""},
		{"legacy Oh My Pi with shared bearer", kubernetesFile, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			podYAML := pod
			if tc.name == "gateway projection has no stable mount" {
				podYAML = strings.ReplaceAll(podYAML, "path: token", "path: operator/token")
				podYAML = strings.ReplaceAll(podYAML, "mount_path: /var/run/operator", "mount_path: /var/run")
			}
			cfg, err := LoadForValidation(writeConfigFile(t, tc.body+podYAML+tc.selection), noEnv)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("LoadForValidation = %v, want a refusal naming %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.selection == selected && (!cfg.DispatchTokenBroker || !cfg.ListenerPresentsBrokerToken() ||
				cfg.DispatchTokenFile != "" || cfg.Runtime.Kubernetes.AgentSecrets.ExchangeAudience != "legion-broker-exchange") {
				t.Fatal("the validated configuration must use the projected role identity and no shared Dispatch or Envoy bearer")
			}
		})
	}
}

func TestKubernetesCodexRequiresKeepVolume(t *testing.T) {
	path := writeConfigFile(t, kubernetesFile+
		"    sandbox: {type: microvm, microvm: {compute_class: example-microvm}}\n"+
		"    pod: {env: {LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: codex-example}}\n"+
		"worker_backends: {implementer: codex}\n")
	if _, err := LoadForValidation(path, noEnv); err == nil || !strings.Contains(err.Error(), "keep_volume: true") {
		t.Fatalf("Codex on a pod whose volume goes with it: %v", err)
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

func TestWorkerBackendsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, line, want string
	}{
		{"a list", "worker_backends: [implementer]",
			"worker_backends must be a mapping of an issue role to its backend (claude, codex, omp), e.g. {implementer: claude}"},
		{"the architect on claude", "worker_backends: {architect: claude}",
			"worker_backends.architect is claude (Claude Code), which runs only planner, implementer, tester, reviewer, merger: " +
				"the architect's loop and the controller's are proven only on Oh My Pi; Legion's live proofs cover the phase workers' loops on Claude Code"},
		{"the controller", "worker_backends: {controller: omp}",
			`worker_backends names "controller", which is not an issue role (architect, planner, implementer, tester, reviewer, merger)`},
		{"the sub-owner", "worker_backends: {sub-owner: omp}",
			`worker_backends names "sub-owner", which is not an issue role (architect, planner, implementer, tester, reviewer, merger)`},
		{"an unknown role on claude", "worker_backends: {coder: claude}",
			"worker_backends.coder is claude (Claude Code), which runs only planner, implementer, tester, reviewer, merger: " +
				"the architect's loop and the controller's are proven only on Oh My Pi; Legion's live proofs cover the phase workers' loops on Claude Code"},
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
