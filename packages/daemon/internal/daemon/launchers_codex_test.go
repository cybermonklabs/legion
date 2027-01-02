package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestCodexTmuxBootNeedsItsToolsAndTheTokenFileOfTheGateway(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	token := filepath.Join(dir, "gateway-token")
	cfg := config.Config{
		StateDir:       dir,
		WorkerBackends: map[claim.Role]runtime.Backend{claim.RoleReviewer: runtime.BackendCodex},
		Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneEnv: map[string]string{
			"LEGION_CODEX_BASE_URL": "https://models.example/v1", "LEGION_CODEX_MODEL": "codex-example",
			"LEGION_CODEX_TOKEN_FILE": token,
		}}},
	}
	env := map[string]string{"PATH": dir}
	lookup := func(name string) (string, bool) { value, ok := env[name]; return value, ok }
	getenv := func(name string) string { return env[name] }
	for _, tool := range []string{"codex", "codex-acp", "activate-role"} {
		_, err := resolveLaunchers(cfg, lookup, getenv, false)
		if err == nil || !strings.Contains(err.Error(), "worker_backends runs a role on codex") || !strings.Contains(err.Error(), toolEnv(tool)) {
			t.Fatalf("boot without %s: %v, want a refusal that names worker_backends and %s", tool, err, toolEnv(tool))
		}
		if err := os.WriteFile(filepath.Join(dir, tool), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolveLaunchers(cfg, lookup, getenv, false); err == nil || !strings.Contains(err.Error(), "LEGION_CODEX_TOKEN_FILE") {
		t.Fatalf("boot with no gateway token file under the daemon user: %v", err)
	}
	if err := os.WriteFile(token, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	launchers, err := resolveLaunchers(cfg, lookup, getenv, false)
	if err != nil || launchers[runtime.BackendCodex].launcher == nil {
		t.Fatalf("boot with Codex, its adapter, the skill installer and the token file of the gateway: %v", err)
	}
	boot := &plan{}
	if err := prepareTmux(cfg, slog.New(slog.DiscardHandler), overrides{}, "", tmuxReads{launches: launchers}, boot); err != nil || boot.newRuntime == nil {
		t.Fatalf("prepare the tmux runtime with Codex = %v (a runtime: %t)", err, boot.newRuntime != nil)
	}
	if got := codexGatewayTokenFile(cfg); got != token {
		t.Errorf("the token file of the gateway is %q, want %q for a role on Codex that is not the implementer", got, token)
	}
	var logged strings.Builder
	launchers[runtime.BackendCodex].log(slog.New(slog.NewTextHandler(&logged, nil)))
	for _, tool := range []string{"codex-acp", "activate-role"} {
		if want := filepath.Join(dir, tool); !strings.Contains(logged.String(), want) {
			t.Errorf("the boot logged %q, want %s", logged.String(), want)
		}
	}
}

type paneDataScopeProbe struct{ runtime.Runtime }

func (paneDataScopeProbe) PaneDataDirs(token claim.Token, backend runtime.Backend) []string {
	return []string{filepath.Join("/state", string(backend), string(token))}
}

func TestCodexBackendConfigDoesNotChangeTheLivePaneTranscriptScope(t *testing.T) {
	t.Parallel()
	cfg := config.Config{WorkerBackends: map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendCodex}}
	claimToken := claim.Token("legion-fixture-fixture-1-implementer")
	dirs := paneDataDirs(paneDataScopeProbe{}, cfg)
	live := supervise.Claim{Token: claimToken, Role: claim.RoleImplementer}
	for _, backend := range []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude, runtime.BackendCodex} {
		live.SessionRun.Backend = backend
		if paths := dirs(live); len(paths) != 1 || paths[0] != filepath.Join("/state", string(backend), string(claimToken)) {
			t.Errorf("recorded backend %s: got directories %v", backend, paths)
		}
	}
	live.SessionRun.Backend = ""
	if paths := dirs(live); len(paths) != 1 || paths[0] != filepath.Join("/state/codex", string(claimToken)) {
		t.Errorf("new launch: got directories %v", paths)
	}
}
