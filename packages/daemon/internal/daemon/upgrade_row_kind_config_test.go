package daemon

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The pod-replacement upgrade driver (scripts/e2e/upgrade-row-kind.sh, whose driver is
// upgrade_row_kind_live_test.go, built with -tags e2e) boots the whole daemon twice on the
// legion.yaml written here: once on the worker image the deployment runs and once on the branch
// head's. The writer is untagged so `go test` holds each file the driver writes to the loader's
// current contract on every run.

// rowKDeployedImage is the worker image every deployment on record runs: the one
// .github/workflows/worker-image.yaml published for f050e034025bbf29e0a20e24251e38f65dc922c7
// (ghcr.io/cybermonklabs/legion-worker:sha-f050e034025b), by its digest, whose bridge keeps no
// journal (no packages/daemon/internal/claudebridge/journal.go at that commit).
const rowKDeployedImage = "ghcr.io/cybermonklabs/legion-worker@sha256:65228db123a485da3cb12e49aa0be82a8e05ce81a63d540a6f591657568b0ba0"

// rowKFile is what one boot of the pod-replacement driver configures: the project, the addresses
// the run's own services answer on, the cluster and the worker image of the boot, the
// implementer's Claude Code model route, and the run's secrets broker (kindBroker). Every path is
// absolute.
type rowKFile struct {
	Dir, Project, StateDir, DSN       string
	Bind, AdvertiseHost               string
	Port, WorkerStreamPort            int
	DaemonURL, EnvoyURL, DispatchURL  string
	NatsURLs                          []string
	EnvoyTokenFile, OperatorTokenFile string
	Image, Kubeconfig, Context        string
	PodEnv, ProviderKeys              map[string]string
	Broker                            kindBroker
}

// The driver's clocks. The round's bound is the one the run stages its Sends at: four minutes is
// room for the round's ask turn to end and for the three Sends of the last minute before the bound.
// No idle release takes the pod or brings the implementer back within the driver's deadline, so the
// round is the one replacement of the run.
const (
	rowKRoundGraceMinutes = 4
	rowKIdleMinutes       = 240
	rowKBackstopMinutes   = 300
)

// writeRowKConfig writes f's legion.yaml under f.Dir and answers its path. The implementer runs on
// Claude Code; the project's controller is the operator's (`controller: operator`), and the driver
// starts none.
func writeRowKConfig(t testing.TB, f rowKFile) string {
	t.Helper()
	file := map[string]any{
		"project": f.Project, "controller": string(config.ControllerLaunchOperator), "postgres_dsn": f.DSN, "state_dir": f.StateDir,
		"bind": f.Bind, "advertise_host": f.AdvertiseHost, "port": f.Port, "worker_stream_port": f.WorkerStreamPort,
		"daemon_url": f.DaemonURL, "envoy_url": f.EnvoyURL, "envoy_token_file": f.EnvoyTokenFile,
		"operator_token_file": f.OperatorTokenFile, "dispatch_url": f.DispatchURL, "dispatch_token_broker": true,
		"nats_urls": f.NatsURLs, "worker_boot_timeout_seconds": 600, "worker_wakes_per_minute": 0, "admission_cap": 10,
		"pod_update_grace_minutes": rowKRoundGraceMinutes,
		"projects":                 map[string]any{f.Project: map[string]any{}},
		// overrides.workflowTokens stands in for both Apps, so neither key signs anything.
		"github_apps": map[string]any{
			"implement": map[string]string{"app_id": "1", "private_key": "implement-test-key"},
			"review":    map[string]string{"app_id": "2", "private_key": "review-test-key"},
		},
		"worker_backends": map[string]string{string(claim.RoleImplementer): string(runtime.BackendClaude)},
		"provider_keys":   f.ProviderKeys,
		"runtime": map[string]any{"kubernetes": map[string]any{
			"namespace": roleProfileNamespace, "image": f.Image, "storage_class": "standard", "kubeconfig": f.Kubeconfig, "context": f.Context,
			"session_store": "postgres", "session_dsn_secret": "SESSION_DSN",
			"resources": map[string]any{"issue": kindSmallResources}, "pod": f.Broker.trustedBy(map[string]any{"env": f.PodEnv}),
			"agent_secrets": f.Broker.agentSecrets(),
			"idle_release":  map[string]int{"idle_minutes": rowKIdleMinutes, "backstop_minutes": rowKBackstopMinutes},
		}},
	}
	body, err := yaml.Marshal(file)
	if err != nil {
		t.Fatalf("encode the case K driver's legion.yaml: %v", err)
	}
	path := filepath.Join(f.Dir, "legion.yaml")
	if err := os.WriteFile(path, append([]byte("# Written by packages/daemon/internal/daemon/upgrade_row_kind_config_test.go.\n"), body...), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// Each boot's file of the case K driver passes the loader `legion start` runs: the boot's worker
// image, the implementer on Claude Code with its model route, the round's bound, the release
// clocks and the run's secrets broker.
func TestTheUpgradeRowKindFilesLoad(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	f := rowKFile{
		Project: "URKCHECK", StateDir: filepath.Join(dir, "state"), DSN: "postgres://legion@127.0.0.1:5432/legion",
		Bind: "0.0.0.0", AdvertiseHost: "172.18.0.9", Port: 18080, WorkerStreamPort: 18081,
		DaemonURL: "http://172.18.0.9:18080", EnvoyURL: "http://172.18.0.9:18083", DispatchURL: "http://172.18.0.9:18084",
		NatsURLs:       []string{"nats://172.18.0.9:4222"},
		EnvoyTokenFile: write("envoy-token", "placeholder-envoy\n"), OperatorTokenFile: write("operator-token", "placeholder-operator\n"),
		Broker:     kindBroker{URL: "https://172.18.0.2:30443", TokenFile: write("broker-token", "placeholder-broker\n")},
		Kubeconfig: write("kubeconfig", "apiVersion: v1\nkind: Config\n"), Context: "kind-upgrade-row-k",
		PodEnv: map[string]string{
			"ANTHROPIC_BASE_URL": "http://172.18.0.9:18085", "ANTHROPIC_MODEL": "claude-model",
			"DISABLE_AUTOUPDATER": "1", "DISABLE_TELEMETRY": "1", "DISABLE_ERROR_REPORTING": "1",
		},
		ProviderKeys: map[string]string{"ANTHROPIC_" + "API_KEY": "ANTHROPIC_API_KEY_STANDIN"},
	}
	for _, image := range []string{rowKDeployedImage, "ghcr.io/cybermonklabs/legion-worker@sha256:" + "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"} {
		boot := t.TempDir()
		f.Dir, f.Image = boot, image
		cfg := loadRoleProfileConfig(t, writeRowKConfig(t, f))
		k := cfg.Runtime.Kubernetes
		if cfg.Runtime.Name != "kubernetes" || k == nil {
			t.Fatal("the case K file loads no Kubernetes runtime")
		}
		if k.Image != image {
			t.Errorf("the worker image is %q, want %q", k.Image, image)
		}
		if backend := cfg.WorkerBackends[claim.RoleImplementer]; backend != runtime.BackendClaude {
			t.Errorf("the implementer's backend is %q, want %q", backend, runtime.BackendClaude)
		}
		if cfg.PodUpdateGrace != rowKRoundGraceMinutes*time.Minute {
			t.Errorf("the round's grace is %s, want %d minutes", cfg.PodUpdateGrace, rowKRoundGraceMinutes)
		}
		if k.IdleRelease != (config.IdleReleaseConfig{IdleMinutes: rowKIdleMinutes, BackstopMinutes: rowKBackstopMinutes}) {
			t.Errorf("the release clocks are %+v", k.IdleRelease)
		}
		if want := f.Broker.trustedBy(map[string]any{"env": f.PodEnv})["env"].(map[string]string); !maps.Equal(k.Pod.Env, want) {
			t.Errorf("the Claude Code model environment is %v, want %v", k.Pod.Env, want)
		}
		if !cfg.DispatchTokenBroker || k.AgentSecrets == nil || k.AgentSecrets.ExchangeAudience != kindBrokerExchangeAudience {
			t.Errorf("the case K file is not on the broker: dispatch_token_broker %t, agent_secrets %+v", cfg.DispatchTokenBroker, k.AgentSecrets)
		}
	}
}
