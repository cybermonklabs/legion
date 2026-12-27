package codexacp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pinnedCodex(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("LEGION_TEST_CODEX")
	if binary == "" {
		if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
			t.Fatal("the test target did not supply the pinned Codex executable")
		}
		t.Skip("set LEGION_TEST_CODEX to the native Codex binary from .codex-pin")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

const noPluginCatalogue = "HTTPS_PROXY=http://127.0.0.1:9"

//nolint:paralleltest // It starts Codex, and a process that is being started shares each launch lock that a test beside it has open.
func TestPreparePinnedNative(t *testing.T) {
	codex := pinnedCodex(t)
	root := t.TempDir()
	home, checkout := filepath.Join(root, "7"), filepath.Join(root, "checkout")
	market := filepath.Join(home, "marketplace.x")
	plugin := filepath.Join(market, "plugins", "codex-envoy")
	for _, dir := range []string{
		filepath.Join(plugin, ".codex-plugin"), filepath.Join(plugin, "hooks"), filepath.Join(market, ".agents", "plugins"),
		filepath.Join(checkout, ".codex"), filepath.Join(checkout, ".git"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	started := filepath.Join(root, "started")
	hook := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "echo hook >> " + started}}}
	hooks, err := json.Marshal(map[string]any{"hooks": map[string]any{
		"SessionStart": []any{hook}, "SessionEnd": []any{hook}, "PostToolUse": []any{hook}, "Stop": []any{hook},
	}})
	if err != nil {
		t.Fatal(err)
	}
	marketplace := filepath.Join(market, ".agents", "plugins", "marketplace.json")
	for path, body := range map[string]string{
		filepath.Join(home, "config.toml"): fmt.Sprintf(`model = "gpt-5.5"
model_provider = "legion"
approval_policy = "never"
check_for_update_on_startup = false
[model_providers.legion]
name = "none"
base_url = "http://127.0.0.1:9/v1"
wire_api = "responses"
requires_openai_auth = false
[mcp_servers.legion]
command = "/bin/sh"
args = ["-c", "echo role-server >> %s; cat > /dev/null"]
`, started),
		filepath.Join(plugin, ".codex-plugin", "plugin.json"): `{"name":"codex-envoy","version":"1.0.0","description":"fixture"}`,
		filepath.Join(plugin, "hooks", "hooks.json"):          string(hooks),
		filepath.Join(checkout, ".codex", "config.toml"):      "developer_instructions = \"from the checkout\"\n",
		marketplace: `{"name":"legion","plugins":[{"name":"codex-envoy","policy":{"authentication":"ON_INSTALL","installation":"AVAILABLE"},"source":{"source":"local","path":"./plugins/codex-envoy"}}]}`,
	} {
		writeFixture(t, path, body)
	}
	cfg := Config{
		Codex: codex, Dir: checkout, Marketplace: marketplace, Title: "Legion tester · WIDGETS-7",
		Env:        []string{noPluginCatalogue, "PATH=" + os.Getenv("PATH"), "HOME=" + root, "CODEX_HOME=" + home, "LEGION_CODEX_FRESH_GENERATION=7"},
		ThreadFile: filepath.Join(home, "thread-7.json"),
	}
	prepared, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}
	if ran, err := os.ReadFile(started); !os.IsNotExist(err) {
		t.Errorf("the short run started worker processes or hooks: %q, %v", ran, err)
	}
	config, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(config), "trusted_hash"); got != 4 {
		t.Errorf("Codex holds %d trusted hooks, want the plugin's 4:\n%s", got, config)
	}
	if strings.Contains(string(config), `trust_level = "trusted"`) {
		t.Errorf("Codex trusts the checkout:\n%s", config)
	}

	original := cfg.ThreadFile
	data, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	var marker threadMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		t.Fatal(err)
	}
	cfg.ThreadFile = filepath.Join(home, "thread-8.json")
	cfg.ResumeMarker, cfg.ResumeThreadID, cfg.ResumeTranscript = original, marker.ThreadID, marker.TranscriptPath
	again, err := Prepare(t.Context(), cfg)
	if err != nil {
		t.Fatalf("prepare the next generation: %v", err)
	}
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}
	if again.ThreadID != prepared.ThreadID {
		t.Fatalf("the next generation is bound to %s, want %s", again.ThreadID, prepared.ThreadID)
	}

	native, err := startNative(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := native.call("initialize", map[string]any{
		"clientInfo": map[string]string{"name": "legion", "version": "1"}, "capabilities": map[string]bool{"experimentalApi": true},
	}); err != nil {
		t.Fatal(err)
	}
	opened, err := native.call("thread/resume", map[string]any{
		"threadId": marker.ThreadID, "path": marker.TranscriptPath, "excludeTurns": true,
		"config": map[string]any{"mcp_servers.legion.enabled": false},
	})
	if err := native.stop(); err != nil {
		t.Error(err)
	}
	if err != nil || !strings.Contains(string(opened), marker.ThreadID) {
		t.Fatalf("the previous release's request for the prepared thread = %s, %v", opened, err)
	}
}
