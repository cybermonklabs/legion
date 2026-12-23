//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// TestAnIssuePodGetsOneRepositoryLive writes the proof's legion.yaml and launches two issues'
// roots on sharedCloneLiveRepository: the first as the cache set's first launch, whose launch
// makes the repository cache, and, once that cache is Ready, the second, whose clone is filled
// from the cache (the e2e check cache-second-pod's pod). It writes `<namespace>/<pod>
// <repository>` for the first and `<namespace>/<pod> <repository> <cache Sandbox>` for the second
// to LEGION_E2E_RESULT, one line each, for the script, which reads the clones and the cache in the
// pods.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestAnIssuePodGetsOneRepositoryLive(t *testing.T) {
	fixtureenv.Live(t)
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK", "LEGION_E2E_RESULT"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/shared-clone-kind.sh sets it", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>); the proof runs only on the cluster its script creates", env["LEGION_E2E_KUBE_CONTEXT"])
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()

	path := writeBurstableLiveConfig(t, filepath.Join(env["LEGION_E2E_WORK"], "shared-clone"), "CLONE", env["LEGION_E2E_STREAM_HOST"],
		env["LEGION_E2E_IMAGE"], env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], sharedCloneLiveResources)
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	roots := startLiveRoots(ctx, t, cfg, log, sharedCloneLiveRepository, "master")
	launched := func(issue string) string {
		started := time.Now()
		pod := roots.launch(issue)
		fmt.Printf("ok launched %s/%s for %s on %s in %s: runtimeClassName %s, node %s\n", pod.Namespace, pod.Name, issue, sharedCloneLiveRepository,
			time.Since(started).Round(time.Second), liveString(pod.Spec.RuntimeClassName), pod.Spec.NodeName)
		if liveString(pod.Spec.RuntimeClassName) != "gvisor" {
			t.Errorf("pod %s runs under %q, want gvisor", pod.Name, liveString(pod.Spec.RuntimeClassName))
		}
		return pod.Namespace + "/" + pod.Name
	}
	first := launched("CLONE-1")
	waited := time.Now()
	cache := roots.awaitCache(20 * time.Minute)
	fmt.Printf("ok the repository cache %s of %s is Ready at %s after %s\n", cache.Sandbox, sharedCloneLiveRepository, cache.Address,
		time.Since(waited).Round(time.Second))
	second := launched("CLONE-2")
	result := fmt.Sprintf("%s %s\n%s %s %s\n", first, sharedCloneLiveRepository, second, sharedCloneLiveRepository, cache.Sandbox)
	if err := os.WriteFile(env["LEGION_E2E_RESULT"], []byte(result), 0o600); err != nil {
		t.Fatal(err)
	}
}
