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
	for _, role := range append(slices.Clone(claim.Roles), claim.RoleController, "prober") {
		if got := cfg.BackendFor(role); got != runtime.BackendOmp {
			t.Errorf("BackendFor(%s) = %q, want omp", role, got)
		}
	}
}

func TestWorkerBackendsPutAnyRoleOnAnyBackend(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile+modelKeyLine+"worker_backends: {architect: claude, controller: claude, prober: claude, planner: omp}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleController, "prober"} {
		if got := cfg.BackendFor(role); got != runtime.BackendClaude {
			t.Errorf("BackendFor(%s) = %q, want claude", role, got)
		}
	}
	if got := cfg.BackendFor(claim.RolePlanner); got != runtime.BackendOmp {
		t.Errorf("BackendFor(planner) = %q, want omp", got)
	}
}

func TestTheDeploymentCarriesTheBackendOfARoleAPlanDefines(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile+modelKeyLine+"worker_backends: {prober: claude}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	deployment := cfg.Deployment()
	if got := deployment.BackendOf("prober"); got != string(runtime.BackendClaude) {
		t.Errorf("Deployment().BackendOf(prober) = %q, want claude", got)
	}
	if got := deployment.BackendOf("sketcher"); got != string(runtime.BackendOmp) {
		t.Errorf("Deployment().BackendOf(sketcher) = %q, want omp: no entry names it", got)
	}
}

func TestWorkerBackendsChooseClaudePerRole(t *testing.T) {
	cfg, err := Load(writeConfigFile(t, minimalFile+modelKeyLine+"worker_backends: {implementer: claude, planner: omp, architect: omp}\n"), noEnv)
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

var codexDeployments = map[string]struct{ config, projection, missing string }{
	"tmux": {
		minimalFile + "runtime:\n  tmux:\n    pane_env:\n      LEGION_CODEX_BASE_URL: https://models.example/v1\n      LEGION_CODEX_MODEL: codex-example\n",
		"      LEGION_CODEX_TOKEN_FILE: /var/run/operator/token\n",
		"name the file that holds one in runtime.tmux.pane_env.LEGION_CODEX_TOKEN_FILE",
	},
	"kubernetes": {
		brokeredCodexKubernetes + "    sandbox: {type: microvm, microvm: {compute_class: example-microvm, keep_volume: true}}\n" +
			"    pod:\n      env: {LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: codex-example}\n",
		"      volumes: [{name: gateway, projected: {sources: [{service_account_token: {audience: model.example, path: token}}]}}]\n" +
			"      volume_mounts: [{volume: gateway, mount_path: /var/run/operator}]\n",
		"have a rotating service account token projected at /var/run/operator/token",
	},
}

func TestARoleOnCodexNeedsACredentialSource(t *testing.T) {
	const onCodex = "worker_backends: {tester: codex, implementer: codex}\n"
	for name, deployment := range codexDeployments {
		want := "worker_backends.implementer, worker_backends.tester: Codex has no credential: " +
			"set model_key_command to the command that prints one, or " + deployment.missing
		for _, tc := range []struct{ name, body, want string }{
			{"neither source", onCodex, want},
			{"another program's key", onCodex + "provider_keys: {ANTHROPIC_API_KEY: ANTHROPIC_API_KEY_TESTS}\n", want},
			{"the key command", onCodex + modelKeyLine, ""},
			{"the token file", deployment.projection + onCodex, ""},
			{"both", deployment.projection + onCodex + modelKeyLine, ""},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				_, err := LoadForValidation(writeConfigFile(t, deployment.config+tc.body), noEnv)
				if (err == nil) != (tc.want == "") || err != nil && err.Error() != tc.want {
					t.Errorf("load = %v, want %q", err, tc.want)
				}
			})
		}
	}
}

func TestACodexTokenFileIsCheckedBesideAKeyCommand(t *testing.T) {
	for _, path := range []string{"tokens/gateway", "/var/run/operator/../token"} {
		for name, command := range map[string]string{"alone": "", "beside the key command": modelKeyLine} {
			t.Run(path+"/"+name, func(t *testing.T) {
				_, err := LoadForValidation(writeConfigFile(t, codexDeployments["tmux"].config+
					"      LEGION_CODEX_TOKEN_FILE: "+path+"\nworker_backends: {implementer: codex}\n"+command), noEnv)
				if err == nil || !strings.Contains(err.Error(), "runtime.tmux.pane_env.LEGION_CODEX_TOKEN_FILE must name the gateway token file by a clean absolute path") {
					t.Errorf("load with the token file %q = %v, want its path refused", path, err)
				}
			})
		}
	}
}

func TestCodexImplementerConfigOnBothRuntimes(t *testing.T) {
	const selected = "worker_backends: {implementer: codex}\n"
	for name, fixture := range codexDeployments {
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
	const selected = "worker_backends: {controller: codex, prober: codex}\n"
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
		{"legacy Claude with shared bearer", kubernetesFile, modelKeyLine + "worker_backends: {implementer: claude}\n", ""},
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

func TestKubernetesCodexRequiresKeepVolumeAndNamesTheRolesOnCodex(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		named      []string
	}{
		{"the implementer", "worker_backends: {implementer: codex}\n", []string{"worker_backends.implementer"}},
		{"the controller", "worker_backends: {controller: codex}\n", []string{"worker_backends.controller"}},
		{"the controller beside a plan's own role", "worker_backends: {controller: codex, prober: codex}\n",
			[]string{"worker_backends.controller", "worker_backends.prober"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, kubernetesFile+
				"    sandbox: {type: microvm, microvm: {compute_class: example-microvm}}\n"+
				"    pod: {env: {LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: codex-example}}\n"+
				tc.line)
			_, err := LoadForValidation(path, noEnv)
			if err == nil || !strings.Contains(err.Error(), "keep_volume: true") {
				t.Fatalf("Codex on a pod whose volume goes with it: %v", err)
			}
			for _, name := range tc.named {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the refusal %q names no %s", err, name)
				}
			}
		})
	}
}

func TestAnArchitectOnCodexNeedsWhatCodexNeeds(t *testing.T) {
	_, err := LoadForValidation(writeConfigFile(t, minimalFile+"worker_backends: {architect: codex}\n"), noEnv)
	if err == nil || !strings.Contains(err.Error(), "worker_backends.architect") || !strings.Contains(err.Error(), "LEGION_CODEX_BASE_URL") {
		t.Fatalf("Codex architect with no gateway: %v", err)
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
		{"a role of a plan on claude", "worker_backends: {prober: claude}\n", []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(writeConfigFile(t, minimalFile+modelKeyLine+tc.line), noEnv)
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
			"worker_backends must be a mapping of a role to its backend (claude, codex, omp), e.g. {implementer: claude}"},
		{"the sub-owner", "worker_backends: {sub-owner: omp}",
			`worker_backends names "sub-owner", which Legion keeps for itself: name the controller or a role an issue's plan runs`},
		{"a name the pods take", "worker_backends: {launcher: omp}",
			`worker_backends names "launcher", which Legion keeps for itself: name the controller or a role an issue's plan runs`},
		{"a name that is no role's name", "worker_backends: {foo_bar: claude}",
			`worker_backends names "foo_bar", which is no role's name: ` + roleGrammarWords},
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
