//go:build e2e

package daemon

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

func startFirstMessageRig(t *testing.T, script, name string, more func(*rigOptions)) *rig {
	t.Helper()
	opts := rigOptions{script: script, model: rigModelStandin, dispatch: true,
		listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchSends: true}
	opts.withoutDesignGate = true
	if more != nil {
		more(&opts)
	}
	r := startRig(t, opts)
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": r.cfg.Project, "name": name}, nil)
	return r
}

func firstMessageIssue(t *testing.T, r *rig, title string, legion bool) string {
	t.Helper()
	fields := map[string]any{"project": r.cfg.Project, "title": title}
	if legion {
		fields["labels"] = []string{"legion"}
	}
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", fields, &created)
	if created.Key == "" || !claim.KeyOfProject(r.cfg.Project, created.Key) {
		t.Fatalf("scratch issue %q is not in daemon project %s", created.Key, r.cfg.Project)
	}
	return created.Key
}

func firstMessagePauseRuntime(t *testing.T, r *rig) {
	t.Helper()
	r.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
	}}
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 8, 1
}
