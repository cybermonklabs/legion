package daemon

// Scratch probe (not for merge): loads the legion.yaml that TestTheGatewayClassMarkLive
// writes (writeGatewayClassKindConfig, which sets runtime.kubernetes.idle_release at
// gateway_class_kind_test.go:77) with config.Load, as that live test does at
// gateway_class_live_test.go:200, with stand-in values in place of the kind cluster's.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestProbeIdleReleaseGatewayClassKindConfigLoads(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	token := filepath.Join(dir, "broker-token")
	for file, body := range map[string]string{kubeconfig: "apiVersion: v1\nkind: Config\n", token: "placeholder-broker-token\n"} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := writeGatewayClassKindConfig(t, filepath.Join(dir, "daemon"), gatewayClassKindFile{
		project: "GWMARK", namespace: "legion", dsn: "postgres://legion@127.0.0.1:5432/legion", host: "127.0.0.1",
		image:      "ghcr.io/cybermonklabs/legion-worker@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		kubeconfig: kubeconfig, kubeContext: "kind-probe", natsURL: "nats://127.0.0.1:4222",
		dispatchURL: "http://127.0.0.1:18072", envoyURL: "http://127.0.0.1:18073",
		broker: kindBroker{URL: "https://broker.internal.example", TokenFile: token},
	})
	cfg, err := config.Load(path, nil)
	if err != nil {
		t.Fatalf("load %s as `legion start` does: %v", path, err)
	}
	const head = "setting runtime.kubernetes.idle_release changes nothing: "
	for _, w := range cfg.Warnings {
		if strings.HasPrefix(w, head) {
			t.Logf("warning: %s", w)
			return
		}
	}
	t.Fatalf("Warnings = %q, want one that begins %q", cfg.Warnings, head)
}
