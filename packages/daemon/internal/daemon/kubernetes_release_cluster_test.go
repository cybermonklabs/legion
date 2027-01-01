package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// The cluster check a Kubernetes daemon's boot runs (prepareSandbox's plan.clusterCheck) gives the project releaser
// the cluster it read: the UID the cluster gave the Sandbox CRD, a slash, and the daemon's namespace. A release the
// daemon then starts records that cluster.
func TestTheBootsClusterCheckGivesTheReleaserTheClusterItRead(t *testing.T) {
	t.Parallel()
	const uid = "7c1d2e3f-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/sandboxes.agents.x-k8s.io":
			body = map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
				"metadata": map[string]any{"name": "sandboxes.agents.x-k8s.io", "uid": uid},
				"spec":     map[string]any{"versions": []any{map[string]any{"name": "v1beta1", "served": true}}}}
		case "/apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller":
			body = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"name": "agent-sandbox-controller", "namespace": "agent-sandbox-system"},
				"status":   map[string]any{"availableReplicas": 1}}
		case "/apis/agents.x-k8s.io/v1beta1/namespaces/legion/sandboxes":
			body = map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "SandboxList", "metadata": map[string]any{}, "items": []any{}}
		default:
			w.WriteHeader(http.StatusNotFound)
			body = map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(apiServer.Close)
	cfg := kubernetesConfig(t, apiServer.URL)
	cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
	if err := os.WriteFile(cfg.EnvoyTokenFile, []byte("envoy-bearer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))

	p, err := prepare(cfg, quietLogger(), overrides{environ: []string{}})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if p.clusterCheck == nil || p.cluster == nil {
		t.Fatalf("prepare gave the Kubernetes daemon cluster check %t and releaser cluster %t, want both", p.clusterCheck != nil, p.cluster != nil)
	}
	check, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := p.clusterCheck(check); err != nil {
		t.Fatalf("the boot's cluster check answered %v, want the cluster it serves read", err)
	}

	st := openOutboxStore(t, isolatedOutboxPool(t))
	s := &supervision{cfg: cfg, plan: *p, supervisor: &supervisor{}, log: quietLogger()}
	release, _, err := newProjectReleaser(s, st, nil).store.StartProjectRelease(t.Context(), cfg.Project, time.Now, time.Minute)
	if want := uid + "/legion"; err != nil || release.Cluster != want {
		t.Fatalf("the release the booted daemon started recorded cluster %q (%v), want %q: the CRD's UID and the namespace its boot read",
			release.Cluster, err, want)
	}
}
