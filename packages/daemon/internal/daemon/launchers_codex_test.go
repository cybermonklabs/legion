package daemon

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestCodexTmuxBootRefusesMissingExecutableAndBundle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config.Config{
		StateDir:       dir,
		WorkerBackends: map[claim.Role]runtime.Backend{claim.RoleImplementer: "codex"},
		Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneEnv: map[string]string{
			"LEGION_CODEX_BASE_URL": "https://models.example/v1", "LEGION_CODEX_MODEL": "codex-example",
			"LEGION_CODEX_TOKEN_FILE": filepath.Join(dir, "gateway-token"),
		}}},
	}
	plugin := filepath.Join(dir, "codex-envoy")
	role := filepath.Join(dir, "claude-envoy")
	env := map[string]string{
		"PATH": dir, "LEGION_BUN_PATH": "/bin/true",
		"LEGION_CODEX_PLUGIN_DIR": plugin, "LEGION_CLAUDE_PLUGIN_DIR": role,
	}
	lookup := func(name string) (string, bool) { value, ok := env[name]; return value, ok }
	getenv := func(name string) string { return env[name] }
	if _, err := resolveLaunchers(cfg, lookup, getenv, false); err == nil || !strings.Contains(err.Error(), "LEGION_CODEX_PATH") {
		t.Fatalf("boot with no executable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveLaunchers(cfg, lookup, getenv, false); err == nil || !strings.Contains(err.Error(), "codex-envoy manifest") {
		t.Fatalf("boot with no bundle: %v", err)
	}
	for _, file := range []string{filepath.Join(plugin, ".codex-plugin", "plugin.json"),
		filepath.Join(plugin, "hooks", "hooks.json"), filepath.Join(plugin, "dist", "envoy-channel.js"),
		filepath.Join(role, "legion", "codex-role-server.js")} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolveLaunchers(cfg, lookup, getenv, false); err == nil || !strings.Contains(err.Error(), "LEGION_CODEX_TOKEN_FILE") {
		t.Fatalf("boot with no gateway token file under the daemon user: %v", err)
	}
	if err := os.WriteFile(cfg.Runtime.Tmux.PaneEnv["LEGION_CODEX_TOKEN_FILE"], []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	launchers, err := resolveLaunchers(cfg, lookup, getenv, false)
	if err != nil || launchers["codex"].launcher == nil {
		t.Fatalf("boot with a Codex executable from PATH and a complete bundle: %v", err)
	}
	boot := &plan{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := prepareTmux(cfg, log, overrides{}, "", tmuxReads{launches: launchers}, boot); err != nil {
		t.Fatalf("prepare normal tmux runtime with Codex: %v", err)
	}
	if boot.newRuntime == nil {
		t.Fatal("normal boot did not install the tmux runtime")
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
