package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/config"
)

func writeConfigFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The server refuses to start on the OpenCode-era user file alone, naming both paths and the move,
// whatever DISPATCH_SERVER_URL and NATS_URLS say.
func TestTheServerRefusesTheOldUserFile(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	oldPath := filepath.Join(home, ".config", "opencode", "envoy.json")
	userPath := filepath.Join(home, ".config", "legion", "envoy.json")
	writeConfigFile(t, oldPath, `{"dispatch": {"serverUrl": "https://old.dispatch.example"}, "natsUrls": ["nats://old:4222"]}`)

	for _, values := range []map[string]string{
		{},
		{"DISPATCH_SERVER_URL": "https://environment.dispatch.example", "NATS_URLS": "nats://environment:4222"},
	} {
		cfg, err := loadEnvoyConfig(envGetter(values), config.LoadOptions{CWD: t.TempDir(), HomeDir: home})
		want := oldPath + " is not read: mkdir -p " + config.ShellQuote(filepath.Dir(userPath)) + " && mv " + config.ShellQuote(oldPath) + " " + config.ShellQuote(userPath)
		if err == nil || err.Error() != want {
			t.Errorf("with %v: got %+v, %v; want the refusal %q", values, cfg, err, want)
		}
	}
}
