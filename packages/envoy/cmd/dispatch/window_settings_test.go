package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts/conflictstest"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
)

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
		{name: "a cap with a leading plus", repos: "acme/widgets", value: "acme/widgets=+6",
			refusal: `DISPATCH_MERGE_WINDOW_QUEUE_CAPS: entry "acme/widgets=+6": the cap must be a whole number of at least 1`},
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
		{name: "drain with its drain id", repos: "acme/widgets", value: "acme/widgets=drain:rollback-1", want: mergebot.Modes{"acme/widgets": "drain:rollback-1"}},
		{name: "drain with no drain id", repos: "acme/widgets", value: "acme/widgets=drain",
			refusal: `DISPATCH_MERGE_BOT_MODES: entry "acme/widgets=drain"`},
		{name: "a mode for each repository", repos: "acme/widgets,acme/gadgets", value: "acme/widgets=print,acme/gadgets=off",
			want: mergebot.Modes{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff}},
		{name: "a repository the window does not serve", repos: "acme/widgets", value: "acme/other=print",
			refusal: `DISPATCH_MERGE_BOT_MODES: entry "acme/other=print": acme/other is not one of the merge window's repositories`},
		{name: "a mode with the window off", value: "acme/widgets=print",
			refusal: `DISPATCH_MERGE_BOT_MODES: entry "acme/widgets=print": acme/widgets is not one of the merge window's repositories`},
		{name: "a mode the bot does not have", repos: "acme/widgets", value: "acme/widgets=act",
			refusal: `DISPATCH_MERGE_BOT_MODES: entry "acme/widgets=act"`},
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

func TestMergeWindowApprovalCheckSetting(t *testing.T) {
	t.Parallel()
	const prefix = "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID: "
	appIDRefusal := func(value string) string {
		return fmt.Sprintf("DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID=%q (expected a GitHub App id from 1 to 2147483647, the most GitHub's GraphQL Int holds)", value)
	}
	for _, row := range []struct {
		name, repos, check, app string
		want                    mergewindow.ApprovalCheck
		refusal                 string
	}{
		{name: "unset", repos: "acme/widgets"},
		{name: "a check and its App", repos: "acme/widgets", check: " dispatch-approval ", app: " 123456 ", want: mergewindow.ApprovalCheck{Name: "dispatch-approval", AppID: 123456}},
		{name: "the greatest App id GraphQL's Int holds", repos: "acme/widgets", check: "dispatch-approval", app: "2147483647", want: mergewindow.ApprovalCheck{Name: "dispatch-approval", AppID: 2147483647}},
		{name: "a check with no App", repos: "acme/widgets", check: "dispatch-approval",
			refusal: prefix + `the approval check "dispatch-approval" has no App id: set both or neither`},
		{name: "an App with no check", repos: "acme/widgets", app: "123456",
			refusal: prefix + `the App id 123456 has no approval check: set both or neither`},
		{name: "an App id that is not a whole number", repos: "acme/widgets", check: "dispatch-approval", app: "app-1",
			refusal: appIDRefusal("app-1")},
		{name: "an App id of zero", repos: "acme/widgets", check: "dispatch-approval", app: "0",
			refusal: appIDRefusal("0")},
		{name: "an App id with a leading plus", repos: "acme/widgets", check: "dispatch-approval", app: "+123456",
			refusal: appIDRefusal("+123456")},
		{name: "an App id above GraphQL's Int", repos: "acme/widgets", check: "dispatch-approval", app: "2147483648",
			refusal: appIDRefusal("2147483648")},
		{name: "the window's own check run", repos: "acme/widgets", check: checknames.MergeWindowCheck, app: "123456",
			refusal: prefix + `the approval check "merge-window" is the merge window's own check run`},
		{name: "the window's own check run by its other name", repos: "acme/widgets", check: checknames.MergeOrderCheck, app: "123456",
			refusal: prefix + `the approval check "Legion merge order" is the merge window's own check run`},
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

// DISPATCH_VERIFICATION_REPOS is read into bootConfig.VerificationRepos by
// verification.ParseRepoEntries against the window's repositories, and boot couples it to none of
// the window's approval-check settings (spec R23): either is set without the other. Where
// DISPATCH_MERGE_WINDOW_REPOS is itself refused, each entry's form is still checked
// (verification.CheckRepoEntries): startup stops at the first refusal, the window's, as it does for
// every setting, and `config check` names both settings, the entry's refusal beside the window's.
// Mutant: no entry check beside a refused window list (config check names the window alone).
func TestVerificationRepositoriesSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, window, repos, check, app string
		want                            verification.RepoEntries
		refusal                         string
	}{
		{name: "unset"},
		{name: "blank", repos: " \t "},
		{name: "an entry", repos: "Acme/Widgets=WIDG", want: verification.RepoEntries{{Repo: "acme/widgets", Project: "WIDG"}}},
		{name: "an entry beside the approval check", repos: "acme/widgets=WIDG", check: checknames.DispatchVerificationCheck, app: "5341305",
			want: verification.RepoEntries{{Repo: "acme/widgets", Project: "WIDG"}}},
		{name: "the approval check with no entry", check: checknames.DispatchVerificationCheck, app: "5341305"},
		{name: "a repository outside the window", repos: "acme/other=OTHER",
			refusal: `DISPATCH_VERIFICATION_REPOS: entry "acme/other=OTHER": repository "acme/other" is not in DISPATCH_MERGE_WINDOW_REPOS`},
		{name: "an empty entry", repos: "acme/widgets=WIDG,",
			refusal: `DISPATCH_VERIFICATION_REPOS: entry "" must be owner/name=PROJECT`},
		{name: "a malformed entry beside a refused window list", window: "acme/-widgets", repos: "acme/widgets=widg",
			refusal: `DISPATCH_VERIFICATION_REPOS: entry "acme/widgets=widg": "widg" is not a Dispatch project key`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			window := row.window
			if window == "" {
				window = "acme/widgets"
			}
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":           window,
				"DISPATCH_MERGE_WINDOW_WORKER_URL":      "http://merge-window.example:8780",
				"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":  row.check,
				"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": row.app,
				"DISPATCH_VERIFICATION_REPOS":           row.repos,
			}))
			if row.window != "" {
				if err == nil || !strings.HasPrefix(err.Error(), "DISPATCH_MERGE_WINDOW_REPOS: ") || strings.Contains(err.Error(), "DISPATCH_VERIFICATION_REPOS") {
					t.Fatalf("resolveBootConfig with the window list %q = %v; want the window's refusal alone", row.window, err)
				}
				_, _, problems := collectConfig(bootEnvironment(map[string]string{
					"DISPATCH_MERGE_WINDOW_REPOS":      window,
					"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
					"DISPATCH_VERIFICATION_REPOS":      row.repos,
				}), nil)
				var windowRefused, entryRefused bool
				for _, problem := range problems {
					windowRefused = windowRefused || problem.Name == "DISPATCH_MERGE_WINDOW_REPOS"
					entryRefused = entryRefused || problem.Name == "DISPATCH_VERIFICATION_REPOS" && strings.Contains(problem.err.Error(), row.refusal)
				}
				if !windowRefused || !entryRefused {
					t.Fatalf("config check of %q beside the window list %q = %+v; want DISPATCH_MERGE_WINDOW_REPOS and the refusal %q", row.repos, row.window, problems, row.refusal)
				}
				return
			}
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig(%q) = %v; want the refusal %q", row.repos, err, row.refusal)
				}
				return
			}
			if err != nil || !slices.Equal(boot.VerificationRepos, row.want) {
				t.Fatalf("VerificationRepos of %q = %+v, %v; want %+v", row.repos, boot.VerificationRepos, err, row.want)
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
