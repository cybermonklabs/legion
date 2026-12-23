package memory_test

import (
	"context"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestParseConfigNeedsTheFile: the memory store reads its secrets from the file
// BROKER_MEMORY_SECRETS_FILE names, so a start with none is refused naming it.
func TestParseConfigNeedsTheFile(t *testing.T) {
	_, err := memory.Backend{}.ParseConfig(prefix, func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "BROKER_MEMORY_SECRETS_FILE") {
		t.Fatalf("ParseConfig with no file = %v; want a refusal naming BROKER_MEMORY_SECRETS_FILE", err)
	}
}

// The backend parses the configured file and serves the value it actually holds.
func TestTheBackendOpensItsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory-secrets.json")
	writeFile(t, path, `{"secrets": [{"name": "example/agent-secrets/deel-api-key", "tags": {"owner": "shared", "tier": "agent"}, "value": "v"}]}`)
	b := memory.Backend{}
	env := map[string]string{"BROKER_MEMORY_SECRETS_FILE": path}
	cfg, err := b.ParseConfig(prefix, func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Store() != "memory" || cfg.Prefix() != prefix || !maps.Equal(cfg.Settings(), map[string]string{"memory_secrets_file": path}) {
		t.Fatalf("Config = %s %s %v; want memory, the prefix and the file's path", cfg.Store(), cfg.Prefix(), cfg.Settings())
	}
	opened, err := b.OpenStore(context.Background(), cfg, secretstore.OpenEnv{})
	if err != nil {
		t.Fatal(err)
	}
	if value, err := opened.Store.Read(context.Background(), memory.Source(prefix+"deel-api-key"), secretstore.ReadOptions{}); err != nil || value != "v" {
		t.Fatalf("the opened store reads %d bytes, %v; want the file's value", len(value), err)
	}
}
