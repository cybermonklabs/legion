package daemon

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

var gatewayClassKindRepository = ghrepo.MustParse("octocat/Hello-World")

const gatewayClassKindDefaultBranch = "master"

var gatewayClassKindStub = []string{"/bin/sh", "-c", "exec sleep infinity", "gateway-class-stub"}

const (
	gatewayClassKindPort       = 18070
	gatewayClassKindStreamPort = 18071
)

const markUnneededPrefix = "sandbox runtime: the template already carries the mark the record needs (counter "

type gatewayClassKindFile struct {
	project, namespace, dsn, host, image, kubeconfig, kubeContext, natsURL, dispatchURL, envoyURL string
	broker                                                                                        kindBroker
}

func writeGatewayClassKindConfig(t *testing.T, dir string, f gatewayClassKindFile) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{
		"envoy-token": "placeholder-envoy-token", "operator-token": testOperatorToken,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	leakCheck, err := liveLeakCheckSetting()
	if err != nil {
		t.Fatal(err)
	}
	reservation := map[string]any{
		"cpu": "1", "cpu_request": "100m", "memory": "1Gi", "memory_request": "256Mi",
		"ephemeral_storage": "4Gi", "ephemeral_storage_request": "256Mi",
	}
	file := map[string]any{
		"project": f.project, "controller": string(config.ControllerLaunchDaemon), "postgres_dsn": f.dsn,
		"state_dir": filepath.Join(dir, "state"), "bind": "0.0.0.0", "advertise_host": f.host,
		"port": gatewayClassKindPort, "worker_stream_port": gatewayClassKindStreamPort,
		"daemon_url": fmt.Sprintf("http://%s:%d", f.host, gatewayClassKindPort),
		"envoy_url":  f.envoyURL, "envoy_token_file": "./envoy-token", "operator_token_file": "./operator-token",
		"dispatch_url": f.dispatchURL, "dispatch_token_broker": true,
		"nats_urls": []string{f.natsURL}, "scoped_nats_intake": true, "nats_daemon_service_token_file": serviceTokenFile(t),
		"admission_cap": 12, "admission_p0_bound": 1,
		"worker_wakes_per_minute": 0, "worker_boot_timeout_seconds": 900, "worker_boot_registration_deadline_intervals": 4,
		"gates":      map[string]any{"design": []string{}},
		"leak_check": map[string]any{"repository": leakCheck.Repository.String(), "manifest_sha256": leakCheck.ManifestSHA256},
		"projects":   map[string]any{f.project: map[string]any{}},
		"github_apps": map[string]any{
			"implement": map[string]string{"app_id": "1", "private_key_command": "echo placeholder-private-key"},
			"review":    map[string]string{"app_id": "2", "private_key_command": "echo placeholder-private-key"},
		},
		"runtime": map[string]any{"kubernetes": map[string]any{
			"namespace": f.namespace, "image": f.image, "storage_class": "standard", "issue_volume": "1Gi",
			"kubeconfig": f.kubeconfig, "context": f.kubeContext, "session_store": "postgres", "session_dsn_secret": "SESSION_DSN",
			"idle_release": map[string]int{"idle_minutes": 0},
			"resources": map[string]any{
				"issue": reservation, "controller": reservation,
			},
			"repository_cache": map[string]any{"volume": "1Gi", "resources": reservation},
			"pod":              f.broker.trustedBy(map[string]any{"env": map[string]string{}}),
			"agent_secrets":    f.broker.agentSecrets(),
		}},
	}
	var body bytes.Buffer
	encoder := yaml.NewEncoder(&body)
	encoder.SetIndent(2)
	if err := encoder.Encode(file); err != nil {
		t.Fatalf("encode the proof's legion.yaml: %v", err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatalf("close the proof's legion.yaml encoder: %v", err)
	}
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func gatewayClassKindEdit(afterTemplate, beforeRunning func(context.Context, runtime.GatewayClassTarget)) func(*sandbox.Options) {
	return func(opts *sandbox.Options) {
		opts.Agent = gatewayClassKindStub
		opts.LaunchAfterTemplate, opts.LaunchBeforeRunning = afterTemplate, beforeRunning
	}
}

func gatewayClassKindProbe(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
	return bootprobe.ImageReport{}, nil
}
