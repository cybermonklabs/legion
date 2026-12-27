package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
)

func TestTheDeploymentsModelKeyCommandReachesBothRuntimes(t *testing.T) {
	t.Parallel()
	const command = "cat /run/model-key"
	t.Run("kubernetes", func(t *testing.T) {
		t.Parallel()
		cfg := config.Config{Project: "TEST", Projects: map[string]config.Project{"TEST": {}}, ModelKeyCommand: command}
		k := config.Kubernetes{IssueVolume: "20Gi", Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache()}
		opts, err := sandboxOptions(cfg, k, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
		if err != nil || opts.ClaudeSettings.APIKeyCommand != command || opts.ModelKeyCommand != command {
			t.Errorf("the pods' Claude Code settings are %+v and their Codex key command %q (%v), want the key command %q in both",
				opts.ClaudeSettings, opts.ModelKeyCommand, err, command)
		}
	})
	t.Run("tmux", func(t *testing.T) {
		t.Parallel()
		onPath, plugin, stateDir := t.TempDir(), t.TempDir(), t.TempDir()
		executable(t, onPath, "bun")
		executable(t, onPath, "claude")
		for _, file := range capabilities.ClaudePluginFiles() {
			path := filepath.Join(plugin, file)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		read, err := resolveClaude(config.Config{ModelKeyCommand: command},
			lookup(map[string]string{"PATH": onPath, "LEGION_CLAUDE_PLUGIN_DIR": plugin}), nil)
		if err != nil {
			t.Fatal(err)
		}
		spec := runtime.SpawnSpec{Claim: "legion-omp-legion-43-tester", Role: "tester", Backend: runtime.BackendClaude}
		if _, _, err := read.launcher.Launch(spec, tmux.Host{StateDir: stateDir, Legion: "/opt/legion/legion"}, "/state/p.md"); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(tmux.ClaudeConfigDir(stateDir, spec.Claim), "settings.json"))
		var settings map[string]any
		if err != nil || json.Unmarshal(raw, &settings) != nil || settings["apiKeyHelper"] != command {
			t.Errorf("the pane's Claude Code settings are %q (%v), want the key command %q", raw, err, command)
		}
	})
}
