package sandbox

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAClaudeLaunchCarriesTheSameSettingsFreshAndResumed(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.ClaudeSettings = claudelaunch.Settings{APIKeyCommand: "cat /var/run/model-key/key", PermissionMode: "bypassPermissions"}
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"apiKeyHelper": "cat /var/run/model-key/key",
		"permissions":  map[string]any{"defaultMode": "bypassPermissions"},
		"env":          map[string]any{"CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH": "65536"},
	}
	for name, spec := range map[string]runtime.SpawnSpec{"a first launch": claudeWorkerSpec(t), "a resume": claudeResumeSpec(t)} {
		raw, carried := launcherCommand(launchOf(t, r, spec), r).Files[claudeSettingsFile]
		if !carried {
			t.Errorf("%s carries no %s", name, claudeSettingsFile)
			continue
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(raw), &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s carries the settings %s (%v), want %v", name, raw, err, want)
		}
	}
	if raw, carried := launcherCommand(launchOf(t, r, workerSpec(t)), r).Files[claudeSettingsFile]; carried {
		t.Errorf("an Oh My Pi launch carries the Claude Code settings %s", raw)
	}
}

func TestAClaudeStartPutsTheLaunchsSettingsWhereClaudeCodeReadsThem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stateHome, private, seen := filepath.Join(dir, "state's", "tester"), filepath.Join(dir, "private's"), filepath.Join(dir, "seen.json")
	configDir := filepath.Join(stateHome, "claude")
	settings := filepath.Join(configDir, claudelaunch.SettingsFile)
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	setup := []string{"/bin/sh", "-c", `echo '{"model":"set by the setup command"}' >"$0"`, settings}
	agent := []string{"/bin/sh", "-c", `cp -- "$0" "$1"`, settings, seen}
	for _, launch := range []struct {
		generation uint64
		settings   string
	}{
		{3, `{"apiKeyHelper":"cat /run/first","permissions":{"defaultMode":"bypassPermissions"}}`},
		{4, `{"apiKeyHelper":"cat /run/second"}`},
	} {
		if err := os.WriteFile(filepath.Join(private, claudeSettingsFile), []byte(launch.settings), 0o600); err != nil {
			t.Fatal(err)
		}
		argv := startArgv(stateHome, launch.generation, nil, configDir, setup, agent, 1)
		install := claudeCodeBlock(stateHome, launch.generation, 1)
		if !strings.Contains(argv[2], install) {
			t.Fatalf("the start script installs Claude Code by no block this test can leave out:\n%s", argv[2])
		}
		script := strings.Replace(argv[2], install, "", 1)
		argv[2] = strings.ReplaceAll(script, generationDir(launch.generation)+"/", strings.ReplaceAll(private, "'", `'\''`)+"/")
		if out, err := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...).CombinedOutput(); err != nil || len(out) != 0 {
			t.Fatalf("generation %d's start: %v\n%s", launch.generation, err, out)
		}
		if got, err := os.ReadFile(seen); err != nil || string(got) != launch.settings {
			t.Errorf("generation %d's Claude Code starts with the settings %q (%v), want its own launch's %q", launch.generation, got, err, launch.settings)
		}
		if entries, err := os.ReadDir(configDir); err != nil || len(entries) != 1 {
			t.Errorf("generation %d's start leaves %v in %s (%v), want the settings alone", launch.generation, entries, configDir, err)
		}
	}
}
