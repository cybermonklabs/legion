package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// DISPATCH_MERGE_BOT_STAGING_CHECKS reaches boot and the bot as a list for each repository it
// names, and refuses a repository outside the window, one named twice, an empty list, a name
// twice or blank, a check Dispatch posts itself, and a value that is no JSON object.
func TestMergeBotStagingChecksSetting(t *testing.T) {
	t.Parallel()
	t.Run("normalized names reach boot and the bot", func(t *testing.T) {
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{
			"DISPATCH_MERGE_WINDOW_REPOS":       "acme/widgets,acme/gadgets",
			"DISPATCH_MERGE_WINDOW_WORKER_URL":  "http://merge-window.example:8780",
			"DISPATCH_MERGE_BOT_STAGING_CHECKS": `{" Acme/Widgets ": ["ci", "test (1)"]}`,
		}))
		want := mergebot.StagingCheckLists{"acme/widgets": {"ci", "test (1)"}}
		if err != nil || !maps.EqualFunc(boot.MergeBotStagingChecks, want, slices.Equal) {
			t.Fatalf("boot staging checks = %v, %v; want %v", boot.MergeBotStagingChecks, err, want)
		}
		if bot := newMergeBot(boot, nil, nil, core.Deps{}, nil, mergeBotWriter{}, nil); !maps.EqualFunc(bot.StagingChecks, want, slices.Equal) {
			t.Fatalf("the bot's staging checks = %v; want %v", bot.StagingChecks, want)
		}
	})
	for _, row := range []struct {
		name, lists, refusal string
	}{
		{name: "unset"},
		{name: "not json", lists: "acme/widgets=ci", refusal: "want a JSON object from owner/name to a list of check names"},
		{name: "outside window", lists: `{"acme/other": ["ci"]}`, refusal: `entry "acme/other": acme/other is not one of the merge window's repositories`},
		{name: "repeated repository", lists: `{"acme/widgets": ["ci"], "ACME/Widgets": ["ci"]}`, refusal: `acme/widgets is named twice`},
		{name: "empty list", lists: `{"acme/widgets": []}`, refusal: `entry "acme/widgets": the list names no check`},
		{name: "repeated check", lists: `{"acme/widgets": ["ci", "ci"]}`, refusal: `entry "acme/widgets": check ci is named twice`},
		{name: "blank check", lists: `{"acme/widgets": [" ci"]}`, refusal: `entry "acme/widgets": check name " ci" is blank or has spaces at an end`},
		{name: "dispatch's own check", lists: `{"acme/widgets": ["ci", "merge-bot"]}`, refusal: `entry "acme/widgets": Dispatch posts the check merge-bot itself`},
		{name: "the verdict App's check", lists: `{"acme/widgets": ["ci", "legion-verdict"]}`, refusal: `entry "acme/widgets": Dispatch posts the check legion-verdict itself`},
		{name: "merge order by its name", lists: `{"acme/widgets": ["ci", "Legion merge order"]}`, refusal: `entry "acme/widgets": Dispatch posts the check Legion merge order itself`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":       "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL":  "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_STAGING_CHECKS": row.lists,
			}))
			if row.refusal == "" {
				if err != nil || len(boot.MergeBotStagingChecks) != 0 {
					t.Fatalf("boot staging checks = %v, %v; want none", boot.MergeBotStagingChecks, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_STAGING_CHECKS: ") || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("boot error = %v; want the staging checks refusal %q", err, row.refusal)
			}
		})
	}
}

// DISPATCH_MERGE_BOT_CHECK_WAIT reaches boot and the bot as a duration, 10 minutes where unset,
// and refuses a value that is no duration, zero or less, or so long that both waits outlast the
// stall of a completed staging run.
func TestMergeBotCheckWaitSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, wait, refusal string
		want                time.Duration
	}{
		{name: "unset", want: mergebot.CheckWait},
		{name: "set", wait: " 4m ", want: 4 * time.Minute},
		{name: "not a duration", wait: "ten", refusal: "want a duration such as 10m"},
		{name: "zero", wait: "0s", refusal: "must be above zero and shorter than 15m0s"},
		{name: "half the stall", wait: "15m", refusal: "must be above zero and shorter than 15m0s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_CHECK_WAIT":    row.wait,
			}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), "DISPATCH_MERGE_BOT_CHECK_WAIT: ") || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("boot error = %v; want the check wait refusal %q", err, row.refusal)
				}
				return
			}
			if err != nil || boot.MergeBotCheckWait != row.want {
				t.Fatalf("boot check wait = %s, %v; want %s", boot.MergeBotCheckWait, err, row.want)
			}
			if bot := newMergeBot(boot, nil, nil, core.Deps{}, nil, mergeBotWriter{}, nil); bot.CheckWait != row.want {
				t.Fatalf("the bot's check wait = %s; want %s", bot.CheckWait, row.want)
			}
		})
	}
}
