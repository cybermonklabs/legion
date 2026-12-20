package daemon

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The role-profile live proofs (scripts/e2e/role-profile-tmux.sh and role-profile-kind.sh, whose
// one driver is role_profile_live_test.go, built with -tags e2e) boot the whole daemon on the
// legion.yaml written here, through the loader `legion start` runs (config.Load). The writer is
// untagged so `go test` holds each file the proofs write to the loader's current contract on every
// run: a change that refuses a proof's file, or reads another role catalog from it, fails this
// package's tests rather than the next live run.

// roleProfileFile is what the boot of a role-profile proof configures: the project, the runtime
// and the addresses the run's own services answer on. Every path is absolute.
type roleProfileFile struct {
	Dir                                             string
	Project                                         string
	StateDir, DSN                                   string
	Bind, AdvertiseHost                             string
	Port, WorkerStreamPort                          int
	DaemonURL, EnvoyURL, DispatchURL                string
	NatsURLs                                        []string
	EnvoyTokenFile, OperatorTokenFile, DispatchFile string
	Instructions                                    string
	// Tmux is the tmux runtime's block: the variables every pane is told, and the roles
	// worker_backends puts on Claude Code. Nil under the Kubernetes runtime.
	Tmux *roleProfileTmux
	// Kubernetes is the Agent Sandbox runtime's block. Nil under tmux.
	Kubernetes *roleProfileKubernetes
}

// roleProfileTmux is the tmux proof's own part of the file.
type roleProfileTmux struct {
	PaneEnv map[string]string
	// Claude names the roles worker_backends puts on Claude Code.
	Claude []claim.Role
}

// roleProfileKubernetes is the kind proof's own part of the file: the cluster, the head's worker
// image, the ConfigMap holding the pods' model route (a models.yml and a settings overlay, mounted
// as deploy/kubernetes/operator-route/pod-key-file.yml mounts the operator's) and the shared leak
// check the run's GitHub stand-in serves.
type roleProfileKubernetes struct {
	Image, Kubeconfig, Context string
	RouteConfigMap             string
	LeakCheckRepository        string
	LeakCheckDigest            string
	Broker                     kindBroker
}

// roleProfileNamespace is the namespace the kind proof's cluster holds Legion's pods in
// (scripts/e2e/lib/kind-sandbox.sh's kind_sandbox_create makes it).
const roleProfileNamespace = "legion"

// roleProfileOverlayPath and roleProfileModelsPath are where every pod of the kind proof mounts
// the model route's two files: the overlay where PI_CONFIG_FILES names it, and models.yml where
// the worker image's Oh My Pi profile reads its providers (deploy/kubernetes/operator-route).
const (
	roleProfileOverlayPath = "/etc/legion-role-profile/overlay.yml"
	roleProfileModelsPath  = "/home/legion/.omp/profiles/legion/agent/models.yml"
)

// kindRoutePod is the pod block of a kind proof's Kubernetes runtime: every pod told the overlay
// in PI_CONFIG_FILES, and the ConfigMap configMap, which holds the pods' model route, mounted as
// the volume volume at roleProfileModelsPath and roleProfileOverlayPath.
func kindRoutePod(volume, configMap string) map[string]any {
	return map[string]any{
		"env": map[string]string{"PI_CONFIG_FILES": roleProfileOverlayPath},
		"volumes": []any{map[string]any{
			"name": volume,
			"config_map": map[string]any{
				"name":  configMap,
				"items": []any{map[string]string{"key": "models.yml", "path": "models.yml"}, map[string]string{"key": "overlay.yml", "path": "overlay.yml"}},
			},
		}},
		"volume_mounts": []any{
			map[string]string{"volume": volume, "mount_path": roleProfileModelsPath, "sub_path": "models.yml"},
			map[string]string{"volume": volume, "mount_path": roleProfileOverlayPath, "sub_path": "overlay.yml"},
		},
	}
}

// kindBroker is the secrets broker of a kind proof: scripts/e2e/lib/kind-broker.sh's
// packages/dispatch/e2e/fake-broker.ts, served over https in the run's cluster under a CA of the
// run's own. The daemon trades its own Dispatch token at the package's broker, as every proof's
// daemon on dispatch_token_broker does (bootEnviron); this one is runtime.kubernetes.agent_secrets,
// where the daemon registers each role's session for its pod and every role trades its pod's
// exchange identity. URL is the broker's address, which the daemon and the pods both reach; TokenFile
// holds the daemon's own ServiceAccount token, which the cluster issued for the broker's audience.
type kindBroker struct {
	URL, TokenFile string
}

// The broker's pod exchange as kind-broker.sh configures it: the audience of the token each pod
// trades, which the daemon projects into every pod it builds, the ConfigMap the script makes in the
// legion namespace holding the run's CA as ca.pem, which every pod mounts at kindBrokerCADir, and
// the ServiceAccount every pod runs as. A namespace's default account will not do: the broker
// refuses it in every setting, since every pod of the namespace that names no account runs as it.
const (
	kindBrokerExchangeAudience = "legion-broker-exchange"
	kindBrokerCAConfigMap      = "legion-broker-ca"
	kindBrokerCADir            = "/etc/legion-broker-ca"
	kindBrokerPodAccount       = "legion-worker"
)

// agentSecrets is the runtime.kubernetes.agent_secrets block naming b, its audience the default.
func (b kindBroker) agentSecrets() map[string]any {
	return map[string]any{"url": b.URL, "token_file": b.TokenFile, "exchange_audience": kindBrokerExchangeAudience}
}

// trustedBy adds the run's CA to pod, a pod block of the file, and runs it as
// kindBrokerPodAccount: the ConfigMap mounted at kindBrokerCADir, SSL_CERT_DIR naming that
// directory, which Go's TLS reads beside the system bundle (the shim, the launcher and
// agent-secrets), and NODE_EXTRA_CA_CERTS naming the file, which Bun and Node read beside their
// own roots (each role's Dispatch client and Claude Code).
func (b kindBroker) trustedBy(pod map[string]any) map[string]any {
	env, _ := pod["env"].(map[string]string)
	env = maps.Clone(env)
	if env == nil {
		env = map[string]string{}
	}
	env["SSL_CERT_DIR"], env["NODE_EXTRA_CA_CERTS"] = kindBrokerCADir, kindBrokerCADir+"/ca.pem"
	volumes, _ := pod["volumes"].([]any)
	mounts, _ := pod["volume_mounts"].([]any)
	trusted := maps.Clone(pod)
	trusted["env"] = env
	trusted["service_account"] = kindBrokerPodAccount
	trusted["volumes"] = append(slices.Clone(volumes), map[string]any{
		"name": kindBrokerCAConfigMap, "config_map": map[string]any{"name": kindBrokerCAConfigMap, "items": []any{map[string]string{"key": "ca.pem", "path": "ca.pem"}}},
	})
	trusted["volume_mounts"] = append(slices.Clone(mounts), map[string]string{"volume": kindBrokerCAConfigMap, "mount_path": kindBrokerCADir})
	return trusted
}

// kindSmallResources are a kind proof's pod reservations: small, so every pod of a run fits one
// kind node on a hosted runner, since the proof's agents answer a stand-in and run no build.
var kindSmallResources = map[string]string{"cpu": "2", "cpu_request": "100m", "memory": "3Gi", "memory_request": "512Mi"}

// writeRoleProfileConfig writes f's legion.yaml under f.Dir and answers its path.
func writeRoleProfileConfig(t testing.TB, f roleProfileFile) string {
	t.Helper()
	file := map[string]any{
		"project":             f.Project,
		"port":                f.Port,
		"bind":                f.Bind,
		"postgres_dsn":        f.DSN,
		"state_dir":           f.StateDir,
		"daemon_url":          f.DaemonURL,
		"operator_token_file": f.OperatorTokenFile,
		"envoy_url":           f.EnvoyURL,
		"envoy_token_file":    f.EnvoyTokenFile,
		"dispatch_url":        f.DispatchURL,
		// Dispatch takes a step's handoff only from the project's own daemon, proven by the token
		// it trades at the broker, so every proof's daemon is on the broker (bootreads.go's
		// sharedBearerRefusal): under tmux beside the panes' bearer, under kubernetes beside
		// kindBroker's exchange.
		"dispatch_token_broker":       true,
		"nats_urls":                   f.NatsURLs,
		"controller":                  "daemon",
		"instructions":                f.Instructions,
		"admission_cap":               10,
		"worker_boot_timeout_seconds": 600,
		// The proof waits on bounded times, so its file turns the wake pacing off, as every
		// proof's legion.yaml does (scripts/e2e/README.md).
		"worker_wakes_per_minute": 0,
		"projects":                map[string]any{f.Project: map[string]any{}},
		// A workflow's file names its two Apps (config's github_apps is required), and the loader
		// reads each key when it loads the file; the driver boots the daemon with the workflow's App
		// tokens stood in for (overrides.workflowTokens), so neither key signs anything.
		"github_apps": map[string]any{
			"implement": map[string]any{"app_id": "1", "private_key": "implement-test-key"},
			"review":    map[string]any{"app_id": "2", "private_key": "review-test-key"},
		},
	}
	if f.WorkerStreamPort != 0 {
		file["worker_stream_port"] = f.WorkerStreamPort
	}
	if f.AdvertiseHost != "" {
		file["advertise_host"] = f.AdvertiseHost
	}
	switch {
	case f.Tmux != nil:
		file["dispatch_token_file"] = f.DispatchFile
		file["runtime"] = map[string]any{"tmux": map[string]any{"pane_env": f.Tmux.PaneEnv}}
		if len(f.Tmux.Claude) > 0 {
			backends := map[string]string{}
			for _, role := range f.Tmux.Claude {
				backends[string(role)] = string(runtime.BackendClaude)
			}
			file["worker_backends"] = backends
		}
	case f.Kubernetes != nil:
		k := f.Kubernetes
		pod := k.Broker.trustedBy(kindRoutePod("role-profile-route", k.RouteConfigMap))
		file["runtime"] = map[string]any{"kubernetes": map[string]any{
			"namespace":          roleProfileNamespace,
			"image":              k.Image,
			"storage_class":      "standard",
			"kubeconfig":         k.Kubeconfig,
			"context":            k.Context,
			"session_store":      "postgres",
			"session_dsn_secret": "SESSION_DSN",
			"resources":          map[string]any{"issue": kindSmallResources, "controller": kindSmallResources},
			"pod":                pod,
			"agent_secrets":      k.Broker.agentSecrets(),
		}}
		file["leak_check"] = map[string]string{"repository": k.LeakCheckRepository, "manifest_sha256": k.LeakCheckDigest}
	default:
		t.Fatal("a role-profile proof's file names the tmux runtime or the Kubernetes runtime")
	}
	body, err := yaml.Marshal(file)
	if err != nil {
		t.Fatalf("encode the proof's legion.yaml: %v", err)
	}
	path := filepath.Join(f.Dir, "legion.yaml")
	if err := os.WriteFile(path, append([]byte("# Written by packages/daemon/internal/daemon/role_profile_config_test.go.\n"), body...), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// loadRoleProfileConfig loads path as `legion start` loads its file, with no variable of the
// test's own environment standing in for a key.
func loadRoleProfileConfig(t testing.TB, path string) config.Config {
	t.Helper()
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load %s as `legion start` does: %v", path, err)
	}
	return cfg
}

// The proof's file passes the real loader under each runtime. The daemon launches its controller
// itself; tmux puts the implementer on Claude Code.
func TestTheRoleProfileProofsFilesLoad(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"envoy-token", "operator-token", "dispatch-token", "broker-token", "kubeconfig"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("placeholder-"+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	instructions := filepath.Join(dir, "instructions.md")
	if err := os.WriteFile(instructions, []byte("The proof's deployment instructions.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"tmux", "kubernetes"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := roleProfileFile{
				Dir: t.TempDir(), Project: "RPCHECK", StateDir: filepath.Join(dir, "state-"+kind),
				DSN: "postgres://legion@127.0.0.1:5432/legion?sslmode=disable", Port: 18080,
				EnvoyTokenFile: filepath.Join(dir, "envoy-token"), OperatorTokenFile: filepath.Join(dir, "operator-token"),
				DispatchFile: filepath.Join(dir, "dispatch-token"), Instructions: instructions,
			}
			if kind == "tmux" {
				f.Bind, f.DaemonURL = "127.0.0.1", "http://127.0.0.1:18080"
				f.EnvoyURL, f.DispatchURL, f.NatsURLs = "http://127.0.0.1:18081", "http://127.0.0.1:18082", []string{"nats://127.0.0.1:18083"}
				f.Tmux = &roleProfileTmux{PaneEnv: map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:18084"}, Claude: []claim.Role{claim.RoleImplementer}}
			} else {
				f.Bind, f.AdvertiseHost, f.WorkerStreamPort, f.DaemonURL = "0.0.0.0", "172.18.0.9", 18085, "http://172.18.0.9:18080"
				f.EnvoyURL, f.DispatchURL, f.NatsURLs = "http://172.18.0.9:18081", "http://172.18.0.9:18082", []string{"nats://172.18.0.9:18083"}
				f.Kubernetes = &roleProfileKubernetes{
					Image:      "ghcr.io/cybermonklabs/legion-worker@sha256:" + digest.ManifestSHA256,
					Kubeconfig: filepath.Join(dir, "kubeconfig"), Context: "kind-role-profile", RouteConfigMap: "role-profile-route",
					LeakCheckRepository: digest.Repository.String(), LeakCheckDigest: digest.ManifestSHA256,
					Broker: kindBroker{URL: "https://172.18.0.2:30443", TokenFile: filepath.Join(dir, "broker-token")},
				}
			}
			cfg := loadRoleProfileConfig(t, writeRoleProfileConfig(t, f))
			if !cfg.DispatchTokenBroker {
				t.Errorf("the %s file leaves dispatch_token_broker off, which boot refuses beside dispatch_url", kind)
			}
			if k := cfg.Runtime.Kubernetes; kind == "kubernetes" && (k == nil || k.AgentSecrets == nil || k.AgentSecrets.ExchangeAudience != kindBrokerExchangeAudience) {
				t.Errorf("the kubernetes file names no broker exchange: %+v", k)
			}
			if cfg.Runtime.Name != kind {
				t.Errorf("the file loads the %q runtime, want %q", cfg.Runtime.Name, kind)
			}
			if cfg.ControllerLaunch != config.ControllerLaunchDaemon {
				t.Errorf("the file launches the controller %q, want the daemon's own (%q)", cfg.ControllerLaunch, config.ControllerLaunchDaemon)
			}
			if backend := cfg.WorkerBackends[claim.RoleImplementer]; kind == "tmux" && backend != runtime.BackendClaude {
				t.Errorf("worker_backends puts the implementer on %q, want %q", backend, runtime.BackendClaude)
			}
		})
	}
}
