package main

import (
	"log/slog"
	"testing"
)

// The binary compacts as Oh My Pi does by default: its shake keeps the newest 16,000 tokens intact
// and clears nothing unless it frees 4,000 tokens, and its soft compaction keeps the newest 20,000
// tokens word for word. A driver built with none of these clears every output a shake covers and
// keeps no tail.
func TestTheBinaryCompactsWithOhMyPisDefaults(t *testing.T) {
	token := writeFile(t, "token", "secret\n")
	models := writeFile(t, "models.yaml", `providers:
  mock:
    api: anthropic-messages
    base_url: http://127.0.0.1:1
    token_file: `+token+`
    account: test
    api_version: "2023-06-01"
roles:
  default: [mock/mock-model]
`)
	f := driverFlags{routeFlags: routeFlags{modelsFile: models, agentsDir: t.TempDir()}}
	cfg, err := f.config(nil, nil, nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ShakeProtectTokens != 16000 || cfg.ShakeMinSavings != 4000 || cfg.KeepRecentTokens != 20000 {
		t.Fatalf("the binary's driver protects %d tokens from a shake, needs %d freed and keeps %d after a soft compaction; want 16000, 4000 and 20000",
			cfg.ShakeProtectTokens, cfg.ShakeMinSavings, cfg.KeepRecentTokens)
	}
}
