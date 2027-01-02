//go:build e2e

package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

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
	Tmux                                            *roleProfileTmux
	Kubernetes                                      *roleProfileKubernetes
}

type roleProfileTmux struct {
	PaneEnv map[string]string
	Claude  []claim.Role
}

type roleProfileKubernetes struct {
	Image, Kubeconfig, Context string
	RouteConfigMap             string
	LeakCheckRepository        string
	LeakCheckDigest            string
	Broker                     kindBroker
}

const roleProfileNamespace = "legion"

const (
	roleProfileOverlayPath = "/etc/legion-role-profile/overlay.yml"
	roleProfileModelsPath  = "/home/legion/.omp/profiles/legion/agent/models.yml"
)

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

var kindSmallResources = map[string]string{"cpu": "2", "cpu_request": "100m", "memory": "3Gi", "memory_request": "512Mi"}

func writeRoleProfileConfig(t testing.TB, f roleProfileFile) string {
	t.Helper()
	file := map[string]any{
		"project":                        f.Project,
		"port":                           f.Port,
		"bind":                           f.Bind,
		"postgres_dsn":                   f.DSN,
		"state_dir":                      f.StateDir,
		"daemon_url":                     f.DaemonURL,
		"operator_token_file":            f.OperatorTokenFile,
		"envoy_url":                      f.EnvoyURL,
		"envoy_token_file":               f.EnvoyTokenFile,
		"dispatch_url":                   f.DispatchURL,
		"dispatch_token_broker":          true,
		"nats_urls":                      f.NatsURLs,
		"scoped_nats_intake":             true,
		"nats_daemon_service_token_file": serviceTokenFile(t),
		"controller":                     "daemon",
		"instructions":                   f.Instructions,
		"admission_cap":                  10,
		"worker_boot_timeout_seconds":    600,
		"worker_wakes_per_minute":        0,
		"projects":                       map[string]any{f.Project: map[string]any{}},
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

func loadRoleProfileConfig(t testing.TB, path string) config.Config {
	t.Helper()
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load %s as `legion start` does: %v", path, err)
	}
	return cfg
}
