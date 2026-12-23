package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts/conflictstest"
)

// DISPATCH_MERGE_WINDOW_REPOS as the boot reads it: empty turns the window off; each name is
// trimmed, lowercased and taken once, in the order given. A name the worker would refuse stops
// startup, as does any list beside DISPATCH_NATS_DISABLED=1, since the facts come through NATS.
func TestMergeWindowRepositoriesSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, value string
		natsOff     bool
		want        []string
		wantError   bool
		badEntry    string
	}{
		{name: "off"},
		{name: "repositories", value: " acme/widgets, Acme/Other ,acme/widgets", want: []string{"acme/widgets", "acme/other"}},
		{name: "not owner/name", value: "acme/widgets,not a repository", wantError: true},
		{name: "managed user", value: "Mona-cat_octo/Widgets", want: []string{"mona-cat_octo/widgets"}},
		{name: "leading dot", value: "acme/widgets, Acme/.github", wantError: true, badEntry: `repository "Acme/.github"`},
		{name: "leading hyphen", value: "acme/-widgets", wantError: true, badEntry: `repository "acme/-widgets"`},
		{name: "NATS off", value: "acme/widgets", natsOff: true, wantError: true},
		{name: "NATS off and the window off", natsOff: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			values := map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": row.value, "DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780"}
			if row.natsOff {
				values["DISPATCH_NATS_DISABLED"] = "1"
			}
			boot, err := resolveBootConfig(bootEnvironment(values))
			if (err != nil) != row.wantError {
				t.Fatalf("resolveBootConfig(%q) error = %v, want an error: %t", row.value, err, row.wantError)
			}
			if row.badEntry != "" && !strings.Contains(err.Error(), "DISPATCH_MERGE_WINDOW_REPOS: "+row.badEntry) {
				t.Fatalf("refusal %q does not name the setting and entry %s", err, row.badEntry)
			}
			if err == nil && !slices.Equal(boot.MergeWindowRepos, row.want) {
				t.Fatalf("MergeWindowRepos of %q = %v, want %v", row.value, boot.MergeWindowRepos, row.want)
			}
		})
	}
}

// DISPATCH_MERGE_WINDOW_WORKER_URL as the boot reads it: required beside a repository, an
// absolute http(s) URL with no credential, and kept with no trailing slash; with the window off
// it may be unset.
func TestMergeWindowWorkerURLSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repos, value, want string
		wantError                bool
	}{
		{name: "the window off and no worker"},
		{name: "a worker beside a repository", repos: "acme/widgets", value: " http://merge-window.example:8780/ ", want: "http://merge-window.example:8780"},
		{name: "no worker beside a repository", repos: "acme/widgets", wantError: true},
		{name: "no host", repos: "acme/widgets", value: "http:merge-window:8780", wantError: true},
		{name: "another scheme", repos: "acme/widgets", value: "ftp://merge-window.example", wantError: true},
		{name: "a credential", repos: "acme/widgets", value: "http://user:secret@merge-window.example:8780", wantError: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": row.repos, "DISPATCH_MERGE_WINDOW_WORKER_URL": row.value}))
			if (err != nil) != row.wantError {
				t.Fatalf("resolveBootConfig(%q, %q) error = %v, want an error: %t", row.repos, row.value, err, row.wantError)
			}
			if err == nil && boot.MergeWindowWorkerURL != row.want {
				t.Fatalf("MergeWindowWorkerURL of %q = %q, want %q", row.value, boot.MergeWindowWorkerURL, row.want)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatalf("the refusal %q shows the credential", err)
			}
		})
	}
}

// DISPATCH_MERGE_WINDOW_QUEUE_CAPS as the boot reads it: unset, no repository has a cap; each
// entry names a repository of DISPATCH_MERGE_WINDOW_REPOS, its name compared without regard to
// case, once, with a cap of at least 1, and anything else stops startup, naming the setting and
// the entry.
func TestMergeWindowQueueCapsSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repos, value string
		want               mergewindow.QueueCaps
		refusal            string
	}{
		{name: "unset", repos: "acme/widgets"},
		{name: "a cap for each repository", repos: "acme/widgets,Acme/Gadgets", value: " acme/widgets=6, ACME/gadgets = 10 ", want: mergewindow.QueueCaps{"acme/widgets": 6, "acme/gadgets": 10}},
		{name: "a cap for one repository", repos: "acme/widgets,acme/gadgets", value: "acme/gadgets=10", want: mergewindow.QueueCaps{"acme/gadgets": 10}},
		{name: "a repository the window does not serve", repos: "acme/widgets", value: "acme/other=6",
			refusal: `DISPATCH_MERGE_WINDOW_QUEUE_CAPS: entry "acme/other=6": acme/other is not one of the merge window's repositories`},
		{name: "a cap with the window off", value: "acme/widgets=6",
			refusal: `DISPATCH_MERGE_WINDOW_QUEUE_CAPS: entry "acme/widgets=6": acme/widgets is not one of the merge window's repositories`},
		{name: "a repository named twice", repos: "acme/widgets", value: "acme/widgets=6,acme/widgets=7",
			refusal: `DISPATCH_MERGE_WINDOW_QUEUE_CAPS: entry "acme/widgets=7": acme/widgets is named twice`},
		{name: "a cap of zero", repos: "acme/widgets", value: "acme/widgets=0",
			refusal: `DISPATCH_MERGE_WINDOW_QUEUE_CAPS: entry "acme/widgets=0": the cap must be a whole number of at least 1`},
		{name: "an entry with no cap", repos: "acme/widgets", value: "acme/widgets",
			refusal: `DISPATCH_MERGE_WINDOW_QUEUE_CAPS: entry "acme/widgets": want owner/name=<cap>`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      row.repos,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": row.value,
			}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig(%q) = %v; want the refusal %q", row.value, err, row.refusal)
				}
				return
			}
			if err != nil || !maps.Equal(boot.MergeWindowQueueCaps, row.want) {
				t.Fatalf("MergeWindowQueueCaps of %q = %v, %v; want %v", row.value, boot.MergeWindowQueueCaps, err, row.want)
			}
		})
	}
}

// DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS as the boot reads it: unset, no repository has a
// running holder; each entry names a repository of DISPATCH_MERGE_WINDOW_REPOS, its name compared
// without regard to case, once, with a Go duration of at least a minute, and anything else stops
// startup, naming the setting and the entry.
func TestMergeWindowRunningHolderLimitsSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repos, value string
		want               mergewindow.RunningHolderLimits
		refusal            string
	}{
		{name: "unset", repos: "acme/widgets"},
		{name: "a limit for each repository", repos: "acme/widgets,Acme/Gadgets", value: " acme/widgets=90m, ACME/gadgets = 2h ",
			want: mergewindow.RunningHolderLimits{"acme/widgets": 90 * time.Minute, "acme/gadgets": 2 * time.Hour}},
		{name: "a repository the window does not serve", repos: "acme/widgets", value: "acme/other=90m",
			refusal: `DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: entry "acme/other=90m": acme/other is not one of the merge window's repositories`},
		{name: "a limit with the window off", value: "acme/widgets=90m",
			refusal: `DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: entry "acme/widgets=90m": acme/widgets is not one of the merge window's repositories`},
		{name: "a repository named twice", repos: "acme/widgets", value: "acme/widgets=90m,acme/widgets=1h",
			refusal: `DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: entry "acme/widgets=1h": acme/widgets is named twice`},
		{name: "a limit under a minute", repos: "acme/widgets", value: "acme/widgets=30s",
			refusal: `DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: entry "acme/widgets=30s": the limit must be a Go duration of at least 1m`},
		{name: "a limit that is no duration", repos: "acme/widgets", value: "acme/widgets=90",
			refusal: `DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: entry "acme/widgets=90": the limit must be a Go duration of at least 1m`},
		{name: "an entry with no limit", repos: "acme/widgets", value: "acme/widgets",
			refusal: `DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: entry "acme/widgets": want owner/name=<limit>`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":                 row.repos,
				"DISPATCH_MERGE_WINDOW_WORKER_URL":            "http://merge-window.example:8780",
				"DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS": row.value,
			}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig(%q) = %v; want the refusal %q", row.value, err, row.refusal)
				}
				return
			}
			if err != nil || !maps.Equal(boot.MergeWindowRunningHolderLimits, row.want) {
				t.Fatalf("MergeWindowRunningHolderLimits of %q = %v, %v; want %v", row.value, boot.MergeWindowRunningHolderLimits, err, row.want)
			}
		})
	}
}

// DISPATCH_MERGE_BOT_MODES as the boot reads it: unset, every repository's merge bot is off; each
// entry names a repository of DISPATCH_MERGE_WINDOW_REPOS, its name compared without regard to
// case, once, with the mode off, print, stage, drain or land, and anything else stops startup, naming the setting and
// the entry.
func TestMergeBotModesSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repos, value string
		want               mergebot.Modes
		refusal            string
	}{
		{name: "unset", repos: "acme/widgets"},
		{name: "print for one repository", repos: "acme/widgets,acme/gadgets", value: " Acme/Widgets = print ", want: mergebot.Modes{"acme/widgets": mergebot.ModePrint}},
		{name: "stage", repos: "acme/widgets", value: "acme/widgets=stage", want: mergebot.Modes{"acme/widgets": mergebot.ModeStage}},
		{name: "land", repos: "acme/widgets", value: "acme/widgets=land", want: mergebot.Modes{"acme/widgets": mergebot.ModeLand}},
		{name: "drain", repos: "acme/widgets", value: "acme/widgets=drain", want: mergebot.Modes{"acme/widgets": mergebot.ModeDrain}},
		{name: "a mode for each repository", repos: "acme/widgets,acme/gadgets", value: "acme/widgets=print,acme/gadgets=off",
			want: mergebot.Modes{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff}},
		{name: "a repository the window does not serve", repos: "acme/widgets", value: "acme/other=print",
			refusal: `DISPATCH_MERGE_BOT_MODES: entry "acme/other=print": acme/other is not one of the merge window's repositories`},
		{name: "a mode with the window off", value: "acme/widgets=print",
			refusal: `DISPATCH_MERGE_BOT_MODES: entry "acme/widgets=print": acme/widgets is not one of the merge window's repositories`},
		{name: "a mode the bot does not have", repos: "acme/widgets", value: "acme/widgets=act",
			refusal: `DISPATCH_MERGE_BOT_MODES: entry "acme/widgets=act": the mode must be off, print, stage, drain or land`},
		{name: "a repository named twice", repos: "acme/widgets", value: "acme/widgets=print,acme/widgets=off",
			refusal: `DISPATCH_MERGE_BOT_MODES: entry "acme/widgets=off": acme/widgets is named twice`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      row.repos,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_BOT_MODES":         row.value,
				"DISPATCH_MERGE_BOT_GROUP_SIZES":   "acme/widgets=4",
			}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig(%q) = %v; want the refusal %q", row.value, err, row.refusal)
				}
				return
			}
			if err != nil || !maps.Equal(boot.MergeBotModes, row.want) {
				t.Fatalf("MergeBotModes of %q = %v, %v; want %v", row.value, boot.MergeBotModes, err, row.want)
			}
		})
	}
}

// DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID as the boot reads
// them: both unset, no approval check, so every repository is in review mode; both set, the
// check's name and the App whose run of it counts. One without the other, an App id that is not a
// positive whole number or is above GraphQL's Int, the name of the window's own check run, and
// either one with no repository in DISPATCH_MERGE_WINDOW_REPOS stop startup, naming the settings.
func TestMergeWindowApprovalCheckSetting(t *testing.T) {
	t.Parallel()
	const prefix = "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: "
	for _, row := range []struct {
		name, repos, check, app string
		want                    mergewindow.ApprovalCheck
		refusal                 string
	}{
		{name: "unset", repos: "acme/widgets"},
		{name: "a check and its App", repos: "acme/widgets", check: " dispatch-approval ", app: " 123456 ", want: mergewindow.ApprovalCheck{Name: "dispatch-approval", AppID: 123456}},
		{name: "a check with no App", repos: "acme/widgets", check: "dispatch-approval",
			refusal: prefix + `the approval check "dispatch-approval" has no App id: set both or neither`},
		{name: "an App with no check", repos: "acme/widgets", app: "123456",
			refusal: prefix + `the App id "123456" has no approval check: set both or neither`},
		{name: "an App id that is not a whole number", repos: "acme/widgets", check: "dispatch-approval", app: "app-1",
			refusal: prefix + `the App id "app-1" is not a positive whole number`},
		{name: "an App id of zero", repos: "acme/widgets", check: "dispatch-approval", app: "0",
			refusal: prefix + `the App id "0" is not a positive whole number`},
		{name: "an App id above GraphQL's Int", repos: "acme/widgets", check: "dispatch-approval", app: "2147483648",
			refusal: prefix + `the App id "2147483648" is above 2147483647, the most GitHub's GraphQL Int holds`},
		{name: "the window's own check run", repos: "acme/widgets", check: checknames.MergeWindowCheck, app: "123456",
			refusal: prefix + `the approval check "merge-window" is the merge window's own check run`},
		{name: "a check and its App with the window off", check: "dispatch-approval", app: "123456",
			refusal: prefix + "set while the merge window serves no repository"},
		{name: "a check alone with the window off", check: "dispatch-approval",
			refusal: prefix + `the approval check "dispatch-approval" has no App id: set both or neither`},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":           row.repos,
				"DISPATCH_MERGE_WINDOW_WORKER_URL":      "http://merge-window.example:8780",
				"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":  row.check,
				"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": row.app,
			}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig(%q, %q) = %v; want the refusal %q", row.check, row.app, err, row.refusal)
				}
				return
			}
			if err != nil || boot.MergeWindowApprovalCheck != row.want {
				t.Fatalf("MergeWindowApprovalCheck of %q, %q = %+v, %v; want %+v", row.check, row.app, boot.MergeWindowApprovalCheck, err, row.want)
			}
		})
	}
}

func TestMergeWindowRepositoryRule(t *testing.T) {
	t.Parallel()
	conflictstest.RepositoryRule(t, func(t *testing.T, repo, want string) {
		got, err := mergeWindowRepos(settingValues{
			"DISPATCH_MERGE_WINDOW_REPOS": {value: repo},
		}, false)
		if want == "" {
			if err == nil || !strings.Contains(err.Error(), `repository "`+repo+`"`) {
				t.Fatalf("refusal for %q = %v, want error naming the entry", repo, err)
			}
		} else if err != nil || !slices.Equal(got, []string{want}) {
			t.Fatalf("repositories for %q = %q, %v; want [%q]", repo, got, err, want)
		}
	})
}
