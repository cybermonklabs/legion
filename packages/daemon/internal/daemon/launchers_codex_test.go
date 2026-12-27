package daemon

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestCodexTmuxBootRefusesMissingExecutableAndBundle(t *testing.T) {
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
	role, adapter := filepath.Join(dir, "claude-envoy"), filepath.Join(dir, "codex-acp", "index.js")
	env := map[string]string{
		"PATH": dir, "LEGION_BUN_PATH": "/bin/true",
		"LEGION_CODEX_PLUGIN_DIR": plugin, "LEGION_CLAUDE_PLUGIN_DIR": role, "LEGION_CODEX_ACP_ADAPTER": adapter,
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
	delete(env, "LEGION_CODEX_ACP_ADAPTER")
	if _, err := resolveLaunchers(cfg, lookup, getenv, false); err == nil || !strings.Contains(err.Error(), "LEGION_CODEX_ACP_ADAPTER") {
		t.Fatalf("boot with no adapter named: %v", err)
	}
	env["LEGION_CODEX_ACP_ADAPTER"] = adapter
	for _, file := range []string{filepath.Join(plugin, ".codex-plugin", "plugin.json"),
		filepath.Join(plugin, "hooks", "hooks.json"), filepath.Join(plugin, "dist", "envoy-channel.js"),
		filepath.Join(role, "legion", "codex-role-server.js"), adapter} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolveLaunchers(cfg, lookup, getenv, false); err == nil || !strings.Contains(err.Error(), "missing the architect's Codex agents") {
		t.Fatalf("boot with a bundle that holds no role's agents: %v", err)
	}
	writeCodexRows(t, role)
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

func writeCodexRows(t *testing.T, bundle string) {
	t.Helper()
	for _, row := range runtime.BundleRows {
		for _, kind := range []string{"agents", "skills"} {
			if err := os.MkdirAll(filepath.Join(bundle, "legion", "roles", string(row), "codex", kind), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func codexTmuxBoot(t *testing.T) (config.Config, func(string) (string, bool), func(string) string) {
	t.Helper()
	dir := t.TempDir()
	plugin, role := filepath.Join(dir, "codex-envoy"), filepath.Join(dir, "claude-envoy")
	tokenFile, adapter := filepath.Join(dir, "gateway-token"), filepath.Join(dir, "codex-acp", "index.js")
	cfg := config.Config{
		StateDir: dir,
		Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneEnv: map[string]string{
			"LEGION_CODEX_BASE_URL": "https://models.example/v1", "LEGION_CODEX_MODEL": "codex-example",
			"LEGION_CODEX_TOKEN_FILE": tokenFile,
		}}},
	}
	files := []string{filepath.Join(plugin, ".codex-plugin", "plugin.json"), filepath.Join(plugin, "hooks", "hooks.json"),
		filepath.Join(plugin, "dist", "envoy-channel.js"), filepath.Join(role, "legion", "codex-role-server.js"), tokenFile, adapter}
	for _, file := range append(files, filepath.Join(dir, "codex")) {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("fixture"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeCodexRows(t, role)
	env := map[string]string{
		"PATH": dir, "LEGION_BUN_PATH": "/bin/true",
		"LEGION_CODEX_PLUGIN_DIR": plugin, "LEGION_CLAUDE_PLUGIN_DIR": role, "LEGION_CODEX_ACP_ADAPTER": adapter,
	}
	return cfg, func(name string) (string, bool) { value, ok := env[name]; return value, ok }, func(name string) string { return env[name] }
}

func TestTheCodexLaunchIsResolvedForEveryRoleOnCodex(t *testing.T) {
	for _, tc := range []struct {
		name     string
		backends map[claim.Role]runtime.Backend
		launch   config.ControllerLaunch
	}{
		{"a role an issue's plan defines", map[claim.Role]runtime.Backend{"prober": runtime.BackendCodex}, ""},
		{"the controller", map[claim.Role]runtime.Backend{claim.RoleController: runtime.BackendCodex}, config.ControllerLaunchDaemon},
		{"the architect", map[claim.Role]runtime.Backend{claim.RoleArchitect: runtime.BackendCodex}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, lookup, getenv := codexTmuxBoot(t)
			cfg.WorkerBackends, cfg.ControllerLaunch = tc.backends, tc.launch
			if got := codexGatewayTokenFile(cfg); got != cfg.Runtime.Tmux.PaneEnv["LEGION_CODEX_TOKEN_FILE"] {
				t.Errorf("codexGatewayTokenFile = %q, want the pane environment's gateway token file", got)
			}
			launchers, err := resolveLaunchers(cfg, lookup, getenv, false)
			if err != nil || launchers[runtime.BackendCodex].launcher == nil {
				t.Fatalf("resolveLaunchers with %v on codex: %v", tc.backends, err)
			}
		})
	}
}

func TestACodexPaneNeedsTheKeyCommandOrATokenFile(t *testing.T) {
	const command = "print-gateway-key --audience example"
	for _, tc := range []struct {
		name, command string
		tokenFile     func(present string) string
		refusals      []string
	}{
		{"the key command alone", command, func(string) string { return "" }, nil},
		{"the token file alone", "", func(present string) string { return present }, nil},
		{"both", command, func(present string) string { return present }, nil},
		{"neither", "", func(string) string { return "" }, []string{"model_key_command", "LEGION_CODEX_TOKEN_FILE"}},
		{"the key command beside a token file that is not there", command, func(present string) string { return present + "-absent" },
			[]string{"LEGION_CODEX_TOKEN_FILE", "no such file"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, lookup, getenv := codexTmuxBoot(t)
			cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendCodex}
			cfg.ModelKeyCommand = tc.command
			env := cfg.Runtime.Tmux.PaneEnv
			tokenFile := tc.tokenFile(env["LEGION_CODEX_TOKEN_FILE"])
			env["LEGION_CODEX_TOKEN_FILE"] = tokenFile
			launchers, err := resolveLaunchers(cfg, lookup, getenv, false)
			if len(tc.refusals) > 0 {
				for _, want := range tc.refusals {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("resolveLaunchers = %v, want a refusal naming %s", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			spec := runtime.SpawnSpec{Claim: "legion-omp-legion-43-implementer", Role: claim.RoleImplementer, Backend: runtime.BackendCodex, Generation: 1}
			pane, _, err := launchers[runtime.BackendCodex].launcher.Launch(spec, tmux.Host{StateDir: t.TempDir(), Legion: "/opt/legion/legion"}, "/state/p.md")
			if err != nil {
				t.Fatal(err)
			}
			for part, want := range map[string]bool{command: tc.command != "", env["LEGION_CODEX_TOKEN_FILE"]: true} {
				if strings.Contains(pane, part) != want {
					t.Errorf("the pane's command names %q: %t, want %t", part, !want, want)
				}
			}
		})
	}
}

type paneDataScopeProbe struct{ runtime.Runtime }

func (paneDataScopeProbe) PaneDataDirs(token claim.Token, backend runtime.Backend) []string {
	return []string{filepath.Join("/state", string(backend), string(token))}
}

func TestCodexBackendConfigDoesNotChangeTheLivePaneTranscriptScope(t *testing.T) {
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
