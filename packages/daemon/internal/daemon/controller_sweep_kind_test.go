//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
)

const controllerSweepKindProject = "CSWEEP"

var controllerSweepKindStub = []string{"/bin/sh", "-c", "exec sleep infinity", "controller-sweep-stub"}

func writeControllerSweepKindConfig(t *testing.T, dir, dsn, streamHost, image, kubeconfig, kubeContext string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"envoy-token", "operator-token", "dispatch-token"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("placeholder-"+file+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body := fmt.Sprintf(`project: %[1]s
controller: daemon
postgres_dsn: %[2]s
state_dir: %[3]s
bind: %[4]s
daemon_url: http://%[4]s:13370
envoy_url: http://envoy-listener.internal.example:9020
envoy_token_file: ./envoy-token
operator_token_file: ./operator-token
dispatch_url: https://dispatch.internal.example
dispatch_token_file: ./dispatch-token
nats_urls: [nats://nats.internal.example:4222]
worker_boot_timeout_seconds: 300
projects:
  %[1]s: {}
github_apps:
  implement: { app_id: "1", private_key_command: "exit 1" }
  review: { app_id: "2", private_key_command: "exit 1" }
runtime:
  kubernetes:
    namespace: legion
    image: %[5]s
    storage_class: standard
    kubeconfig: %[6]s
    context: %[7]s
    session_store: postgres
    session_dsn_secret: SESSION_DSN
`, controllerSweepKindProject, dsn, filepath.Join(dir, "state"), streamHost, image, kubeconfig, kubeContext)
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func controllerSweepKindRuntime(ctx context.Context, cfg config.Config, listener *stream.Listener, st *store.Store, githubAPI string, log *slog.Logger,
	leakCheckBuilt func(sandbox.LeakCheckReader)) (runtime.Runtime, error) {
	k := *cfg.Runtime.Kubernetes
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, err
	}
	if cfg.LeakCheck, err = liveLeakCheckSetting(); err != nil {
		return nil, err
	}
	rc, err := kubeClient(k)
	if err != nil {
		return nil, err
	}
	opts, err := rigSandboxOptions(cfg, k, project, lookup(nil), log)
	if err != nil {
		return nil, fmt.Errorf("sandboxOptions: %w", err)
	}
	opts.Agent = controllerSweepKindStub
	repos := newRepositories(cfg.Project, ghrepo.Renames{})
	return sandboxRuntime(rc, &opts, repos.servesRepository, repos.serving, ghrepo.Renames{}, appauth.NewInstalled(), appauth.NewLeftOut(), nil, githubAPI, &memoryGuardKills{}, &volumeTrimReports{}, leakCheckBuilt)(ctx, listener, listener.Addr(), outboxTokens{}, roleApps(planRoleOf(st)), nil, st, noRepositories, nil)
}

func controllerSweepKindSpec(project, bootToken, prompt string) runtime.SpawnSpec {
	return runtime.SpawnSpec{
		Claim: claim.ControllerToken(project), Project: project, Role: claim.RoleController, Generation: 1, BootToken: bootToken,
		Env: map[string]string{}, Secrets: map[string]string{"ENVOY_TOKEN": "placeholder-envoy-token"},
		Prompt:       runtime.PromptParts{RolePromptPaths: []string{prompt}},
		PhaseCommits: runtime.PhaseCommits{Known: true, Commits: false},
	}
}
