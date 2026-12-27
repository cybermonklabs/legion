package claudelaunch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

func writtenSettings(t *testing.T, dir string, s Settings) map[string]any {
	t.Helper()
	if err := WriteSettings(dir, s, paneuser.Modes{}); err != nil {
		t.Fatalf("WriteSettings(%+v): %v", s, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("settings.json holds %q: %v", raw, err)
	}
	return document
}

func TestWriteSettingsHoldsOnlyWhatIsSetAndTheToolDescriptionLimit(t *testing.T) {
	t.Parallel()
	const command = `gcloud auth print-identity-token --impersonate-service-account="$ACCOUNT" --audiences=example`
	limit := map[string]any{"CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH": "65536"}
	for _, tc := range []struct {
		name     string
		settings Settings
		want     map[string]any
	}{
		{"nothing", Settings{}, map[string]any{"env": limit}},
		{"the key command alone", Settings{APIKeyCommand: command}, map[string]any{"apiKeyHelper": command, "env": limit}},
		{"the permission mode alone", Settings{PermissionMode: "bypassPermissions"},
			map[string]any{"permissions": map[string]any{"defaultMode": "bypassPermissions"}, "env": limit}},
		{"every field", Settings{APIKeyCommand: command, PermissionMode: "bypassPermissions", APIKeyHelperTTL: 90 * time.Second},
			map[string]any{
				"apiKeyHelper": command,
				"permissions":  map[string]any{"defaultMode": "bypassPermissions"},
				"env":          map[string]any{"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "90000", "CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH": "65536"},
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := writtenSettings(t, t.TempDir(), tc.settings); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("settings.json = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWriteSettingsReplacesTheFileWhole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	outside := filepath.Join(t.TempDir(), "outside.json")
	const kept = `{"model":"another-model"}`
	if err := os.WriteFile(outside, []byte(kept), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	writtenSettings(t, dir, Settings{APIKeyCommand: "cat /run/first", PermissionMode: "bypassPermissions", APIKeyHelperTTL: time.Minute})
	got := writtenSettings(t, dir, Settings{APIKeyCommand: "cat /run/second"})
	want := map[string]any{"apiKeyHelper": "cat /run/second", "env": map[string]any{"CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH": "65536"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("settings.json after a second write = %v, want %v and nothing of the first", got, want)
	}
	if body, err := os.ReadFile(outside); err != nil || string(body) != kept {
		t.Errorf("the file a link at settings.json named holds %q (%v), want it as it was", body, err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Errorf("settings.json is %v (%v), want a regular file of mode 0600", info, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("the directory holds %v (%v), want settings.json alone", entries, err)
	}
}
