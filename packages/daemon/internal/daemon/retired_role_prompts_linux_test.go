package daemon

import (
	"maps"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/config"
)

const (
	retiredPromptLine         = "retired-role-prompt-line: the deployment's own job text"
	repositoryImplementerLine = "repository-implementer-line: this repository's own guidance"
)

func bootingOnLegionYAML(extra map[string]any) func(*ownerStepsRig) {
	return func(r *ownerStepsRig) {
		t := r.t
		t.Helper()
		file := map[string]any{
			"project":                        r.cfg.Project,
			"port":                           r.cfg.Port,
			"bind":                           r.cfg.Bind,
			"postgres_dsn":                   r.cfg.PostgresDSN,
			"state_dir":                      r.cfg.StateDir,
			"daemon_url":                     r.cfg.DaemonURL,
			"operator_token_file":            r.cfg.OperatorTokenFile,
			"envoy_url":                      r.cfg.EnvoyURL,
			"dispatch_url":                   r.cfg.DispatchURL,
			"dispatch_token_broker":          r.cfg.DispatchTokenBroker,
			"dispatch_token_file":            r.cfg.DispatchTokenFile,
			"nats_urls":                      r.cfg.NatsURLs,
			"scoped_nats_intake":             true,
			"nats_daemon_service_token_file": r.cfg.NatsDaemonServiceTokenFile,
			"admission_cap":                  r.cfg.AdmissionCap,
			"worker_wakes_per_minute":        0,
			"projects":                       map[string]any{r.cfg.Project: map[string]any{"production_check": config.ProductionCheckOff}},
			"github_apps": map[string]any{
				"implement": map[string]any{"app_id": "1", "private_key": "implement-test-key"},
				"review":    map[string]any{"app_id": "2", "private_key": "review-test-key"},
			},
		}
		if len(r.cfg.Models) > 0 {
			file["models"] = r.cfg.Models
		}
		maps.Copy(file, extra)
		body, err := yaml.Marshal(file)
		if err != nil {
			t.Fatalf("encode the rig's legion.yaml: %v", err)
		}
		path := filepath.Join(t.TempDir(), "legion.yaml")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path, func(string) string { return "" })
		if err != nil {
			t.Fatalf("load the rig's legion.yaml as `legion start` does: %v", err)
		}
		cfg.WorkerStreamPort = 0
		r.cfg = cfg
	}
}
