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
			brokeredCodexKubernetes + "    pod:\n      env: {NATS_AUTH: broker, LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: codex-example}\n",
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
	"envoy_token_file: /var/run/legion/ENVOY_TOKEN\n", "", 1)

func TestKubernetesCodexRequiresItsOwnBrokerIdentity(t *testing.T) {
	const selected = "worker_backends: {implementer: codex}\n"
	const pod = `    pod:
      service_account: example-worker
      env: {NATS_AUTH: broker, LEGION_CODEX_BASE_URL: 'https://models.example/v1', LEGION_CODEX_MODEL: codex-example}
      volumes: [{name: gateway, projected: {sources: [{service_account_token: {audience: model.example, path: token}}]}}]
      volume_mounts: [{volume: gateway, mount_path: /var/run/operator}]
`
	for _, tc := range []struct{ name, body, selection, want string }{
		{"broker and projected identity", brokeredCodexKubernetes, selected, ""},
		{"no exchange identity", strings.Replace(kubernetesWith(dispatchTokenLine, brokerOn),
			"      exchange_audience: legion-broker-exchange\n", "", 1), selected,
			"dispatch_token_broker needs runtime.kubernetes.agent_secrets.exchange_audience"},
		{"false broker setting with shared bearer", kubernetesWith(dispatchTokenLine, dispatchTokenLine+"dispatch_token_broker: false\n"),
			selected, "Kubernetes Codex requires dispatch_token_broker: true for its role's own Dispatch credential"},
		{"gateway projection has no stable mount", brokeredCodexKubernetes, selected,
			"rotating service account token projected"},
		{"Claude Code with shared bearer", kubernetesFile, "worker_backends: {implementer: claude}\n", ""},
		{"Oh My Pi with shared bearer", kubernetesFile, "", ""},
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

func TestTheKeepVolumeLimitKey(t *testing.T) {
	const key = "runtime.kubernetes.sandbox.microvm.keep_volume_limit"
	var row *ConfigNestedKey
	for _, entry := range ConfigReference() {
		for i, nested := range entry.Nested {
			if nested.Path+"."+nested.Name == key {
				row = &entry.Nested[i]
			}
		}
	}
	if row == nil || row.Default != "no limit" {
		t.Errorf("the config reference row of %s = %+v, want one whose default is no limit", key, row)
	}
	for _, tc := range []struct {
		name, microVM string
		want          *int
		refusal       string
	}{
		{name: "absent: no limit", microVM: "keep_volume: true"},
		{name: "0", microVM: "keep_volume: true, keep_volume_limit: 0", want: new(0)},
		{name: "585", microVM: "keep_volume: true, keep_volume_limit: 585", want: new(585)},
		{name: "negative", microVM: "keep_volume: true, keep_volume_limit: -1", refusal: key + " must be a non-negative integer"},
		{name: "not an integer", microVM: "keep_volume: true, keep_volume_limit: some", refusal: key + " must be an integer"},
		{name: "without keep_volume", microVM: "keep_volume_limit: 3", refusal: key + " limits kept volumes and needs runtime.kubernetes.sandbox.microvm.keep_volume: true"},
		{name: "with keep_volume false", microVM: "keep_volume: false, keep_volume_limit: 0", refusal: key + " limits kept volumes and needs runtime.kubernetes.sandbox.microvm.keep_volume: true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, kubernetesFile+
				"    sandbox: {type: microvm, microvm: {compute_class: example-microvm, "+tc.microVM+"}}\n")
			cfg, err := LoadForValidation(path, noEnv)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("LoadForValidation = %v, want the refusal %q", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := cfg.Runtime.Kubernetes.Sandbox.MicroVM.KeepVolumeLimit
			if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Errorf("%s settled %v, want %v", key, got, tc.want)
			}
		})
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

func TestModelKeyCommandConfig(t *testing.T) {
	const command = "cat /var/run/operator/token"
	const role = "worker_backends: {reviewer: claude}\n"
	const provider = "provider_keys: {ANTHROPIC_API_KEY: ANTHROPIC_API_KEY_TEST}\n"
	for _, tc := range []struct {
		name, auth, wantCommand, wantError string
	}{
		{"project Claude", "model_key_command: " + command + "\n", command, ""},
		{"native sign-in", "", "", ""},
		{"environment key", provider, "", ""},
		{"empty", "model_key_command: '   '\n", "", "model_key_command must not be empty"},
		{"null", "model_key_command:\n", "", "model_key_command must not be empty"},
		{"credential", "model_key_command: sk-ant-api03-fakeA1B2C3D4E5F6G7H8I9J0\n", "", "model_key_command must be the command that prints the credential"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, minimalFile+role+tc.auth), noEnv)
			if tc.wantError == "" {
				if err != nil {
					t.Fatal("loading the Claude configuration failed")
				}
				if cfg.ModelKeyCommand != tc.wantCommand {
					t.Error("the loaded Claude configuration held the wrong model key command")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("expected a configuration refusal containing %q (refused: %t)", tc.wantError, err != nil)
			}
			if strings.Contains(err.Error(), "sk-ant-api03-") {
				t.Error("the refusal contains the credential")
			}
		})
	}
}

func TestWorkerBackendsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, line, want string
	}{
		{"a list", "worker_backends: [implementer]",
			"worker_backends must be a mapping of a Legion role to its backend (claude, codex, omp), e.g. {implementer: claude}"},
		{"the controller on claude", "worker_backends: {controller: claude}",
			"worker_backends.controller is claude, which needs controller: daemon: a controller that a person starts runs in that person's own Oh My Pi"},
		{"the sub-owner", "worker_backends: {sub-owner: omp}",
			`worker_backends names "sub-owner", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller)`},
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

func TestKeptPodsNamesIssuesOfTheProjectOnKubernetes(t *testing.T) {
	t.Parallel()
	base := brokeredCodexKubernetes + scopedCodexMicroVM + scopedCodexPod
	cfg, err := LoadForValidation(writeConfigFile(t, base+"kept_pods: [LEGSMOKE-12, LEGSMOKE-130]\n"), noEnv)
	if err != nil || !slices.Equal(cfg.KeptPods, []string{"LEGSMOKE-12", "LEGSMOKE-130"}) {
		t.Fatalf("LoadForValidation = %v, %v, want both issues kept", cfg.KeptPods, err)
	}
	for _, body := range []string{base, base + "kept_pods: []\n", minimalFile + "kept_pods: []\n"} {
		if cfg, err := LoadForValidation(writeConfigFile(t, body), noEnv); err != nil || len(cfg.KeptPods) != 0 {
			t.Errorf("LoadForValidation = %v, %v, want no issue kept", cfg.KeptPods, err)
		}
	}
	for name, tc := range map[string]struct{ body, want string }{
		"an issue of another project": {base + "kept_pods: [LEGSMOKE-12, ACME-12]\n", "entry 2 must belong to project LEGSMOKE"},
		"no issue key":                {base + "kept_pods: [legsmoke-12]\n", "entry 1 must be an exact issue key"},
		"an issue named twice":        {base + "kept_pods: [LEGSMOKE-12, LEGSMOKE-12]\n", "names LEGSMOKE-12 twice"},
		"no list":                     {base + "kept_pods: LEGSMOKE-12\n", "must be a list"},
		"a daemon that runs no pod":   {minimalFile + "kept_pods: [DEMO-12]\n", "needs the Kubernetes runtime"},
	} {
		if _, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv); err == nil || !strings.Contains(err.Error(), "kept_pods") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: LoadForValidation error = %v, want kept_pods and %q", name, err, tc.want)
		}
	}
}
