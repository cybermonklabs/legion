package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// DISPATCH_MERGE_BOT_STACKS reaches the boot and the bot the boot makes, its names trimmed and
// lowercased; blank names no repository, and an entry that is not one of the merge window's
// repositories, a repository named twice or an empty entry refuses the start, naming the setting
// and the entry.
func TestMergeBotStacksSetting(t *testing.T) {
	t.Parallel()
	t.Run("normalized names reach boot and the bot", func(t *testing.T) {
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{
			"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets,acme/gadgets",
			"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
			"DISPATCH_MERGE_BOT_STACKS":        " Acme/Widgets ",
		}))
		want := mergebot.Stacks{"acme/widgets": true}
		if err != nil || !maps.Equal(boot.MergeBotStacks, want) {
			t.Fatalf("boot stacks = %v, %v; want %v", boot.MergeBotStacks, err, want)
		}
		if bot := newMergeBot(boot, nil, nil, api.Deps{}, nil, mergeBotWriter{}); !maps.Equal(bot.Stacks, want) {
			t.Fatalf("the bot's stacks = %v; want %v", bot.Stacks, want)
		}
	})
	for _, row := range []struct {
		name, stacks, refusal string
	}{
		{name: "unset"},
		{name: "outside window", stacks: "acme/other", refusal: `entry "acme/other": acme/other is not one of the merge window's repositories`},
		{name: "repeated repository", stacks: "acme/widgets,ACME/Widgets", refusal: `entry "ACME/Widgets": acme/widgets is named twice`},
		{name: "empty entry", stacks: "acme/widgets,", refusal: `entry "": want owner/name`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_STACKS":        row.stacks,
			}))
			if row.refusal == "" {
				if err != nil || len(boot.MergeBotStacks) != 0 {
					t.Fatalf("boot stacks = %v, %v; want none", boot.MergeBotStacks, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_STACKS: "+row.refusal) {
				t.Fatalf("boot error = %v; want stacks refusal %q", err, row.refusal)
			}
			t.Log(err)
		})
	}
}
