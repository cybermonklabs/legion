package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotChainDepthsSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, depths, refusal string
		want                  mergebot.ChainDepths
		depth                 int
	}{
		{name: "trimmed and case-folded entry", depths: " Acme/Widgets = 2 ", want: mergebot.ChainDepths{"acme/widgets": 2}, depth: 2},
		{name: "blank", depths: " ", depth: 1},
		{name: "PostgreSQL integer maximum", depths: "acme/widgets=2147483647", want: mergebot.ChainDepths{"acme/widgets": 2147483647}, depth: 2147483647},
		{name: "zero", depths: "acme/widgets=0", refusal: `entry "acme/widgets=0": the depth must be a whole number of at least 1`},
		{name: "not a number", depths: "acme/widgets=two", refusal: `entry "acme/widgets=two": the depth must be a whole number of at least 1`},
		{name: "above PostgreSQL integer maximum", depths: "acme/widgets=2147483648", refusal: `entry "acme/widgets=2147483648": the depth must be at most 2147483647`},
		{name: "outside window", depths: "acme/other=2", refusal: `entry "acme/other=2": acme/other is not one of the merge window's repositories`},
		{name: "repeated repository", depths: "acme/widgets=2,ACME/Widgets=3", refusal: `entry "ACME/Widgets=3": acme/widgets is named twice`},
		{name: "no equals sign", depths: "acme/widgets", refusal: `entry "acme/widgets": want owner/name=<depth>`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_CHAIN_DEPTHS":  row.depths,
			}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_CHAIN_DEPTHS: "+row.refusal) {
					t.Fatalf("boot error = %v; want chain-depth refusal %q", err, row.refusal)
				}
				t.Log(err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (boot.MergeBotChainDepths == nil) != (row.want == nil) || !maps.Equal(boot.MergeBotChainDepths, row.want) {
				t.Fatalf("boot depths = %#v, want %#v", boot.MergeBotChainDepths, row.want)
			}
			if got := boot.MergeBotChainDepths.Of("acme/widgets"); got != row.depth {
				t.Fatalf("acme/widgets has depth %d, want %d", got, row.depth)
			}
		})
	}
	t.Run("the boot's bot carries the depths", func(t *testing.T) {
		bot := newMergeBot(bootConfig{MergeBotChainDepths: mergebot.ChainDepths{"acme/widgets": 3}}, nil, nil, api.Deps{}, nil)
		if bot.ChainDepths.Of("acme/widgets") != 3 || bot.ChainDepths.Of("acme/gadgets") != 1 {
			t.Fatalf("the bot's depths = %#v; want acme/widgets at 3 and acme/gadgets at 1", bot.ChainDepths)
		}
	})
}
