package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotMigrationsSetting(t *testing.T) {
	t.Parallel()
	t.Run("legion's value reaches boot and the bot", func(t *testing.T) {
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{
			"DISPATCH_MERGE_WINDOW_REPOS":      "cybermonklabs/legion,acme/gadgets",
			"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
			"DISPATCH_MERGE_BOT_MIGRATIONS":    `{" Cybermonklabs/Legion": {"dir": "packages/envoy/internal/dispatch/store/migrations", "number": "^\\d{14}_"}}`,
		}))
		want := mergebot.Migrations{"cybermonklabs/legion": {Dir: "packages/envoy/internal/dispatch/store/migrations", Number: `^\d{14}_`}}
		if err != nil || !maps.Equal(boot.MergeBotMigrations, want) {
			t.Fatalf("boot migrations = %v, %v; want %v", boot.MergeBotMigrations, err, want)
		}
		if bot := newMergeBot(boot, nil, nil, core.Deps{}, nil, mergeBotWriter{}, nil); !maps.Equal(bot.Migrations, want) {
			t.Fatalf("the bot's migrations = %v; want %v", bot.Migrations, want)
		}
	})
	for _, row := range []struct {
		name, migrations, refusal string
	}{
		{name: "unset"},
		{name: "outside window", migrations: `{"acme/other": {"dir": "db", "number": "^\\d+_"}}`, refusal: `entry "acme/other": acme/other is not one of the merge window's repositories`},
		{name: "repeated repository", migrations: `{"acme/widgets": {"dir": "db", "number": "^\\d+_"}, "ACME/Widgets": {"dir": "db", "number": "^\\d+_"}}`, refusal: `entry "ACME/Widgets": acme/widgets is named twice`},
		{name: "a pattern that matches an empty name", migrations: `{"acme/widgets": {"dir": "db", "number": ".*"}}`, refusal: `entry "acme/widgets": the number pattern ".*": it matches an empty name`},
		{name: "the entries form", migrations: `acme/widgets=db`, refusal: `want a JSON object`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_MIGRATIONS":    row.migrations,
			}))
			if row.refusal == "" {
				if err != nil || len(boot.MergeBotMigrations) != 0 {
					t.Fatalf("boot migrations = %v, %v; want none", boot.MergeBotMigrations, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_MIGRATIONS: "+row.refusal) {
				t.Fatalf("boot error = %v; want the migrations refusal %q", err, row.refusal)
			}
		})
	}
}
