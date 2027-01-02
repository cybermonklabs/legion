package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	probeRefusal       = `Required status check "merge-bot" was not set by the expected GitHub app.`
	mergeCommitRefusal = "Merge commits are not allowed on this repository."
	headModified       = "Head branch was modified. Review and try the merge again."
)

const (
	approvalRefusal = "At least 1 approving review is required by reviewers with write access."
	ownApproval     = "Can not approve your own pull request"
)

const (
	standToken       = "test-installation-token"
	standReviewToken = "test-review-token"
	standAuthorToken = "test-author-token"
	standBot         = "legion-implementer[bot]"
	standAuthor      = "sjawhar-agent[bot]"
)

func standLogin(auth string) string {
	return map[string]string{"Bearer " + standToken: standBot, "Bearer " + standReviewToken: standBot, "Bearer " + standAuthorToken: standAuthor}[auth]
}

// stackReplayFlags judge the recorded fixtures, which hold no target, under the settings of the
// run that recorded them: legion's.
var stackReplayFlags = append([]string{"--layers", "2"}, standTarget.flags()...)

func checkStackReplay(t *testing.T, path string, flags []string, code int, names ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	got := run(t.Context(), append([]string{"github-stack", "--from-file", path}, flags...), &stdout, &stderr)
	text := stdout.String() + stderr.String()
	if got != code {
		t.Fatalf("exit = %d, want %d: %s", got, code, text)
	}
	for _, name := range names {
		if !strings.Contains(text, name) {
			t.Errorf("output does not name %q: %s", name, text)
		}
	}
	if (code == 0) != strings.Contains(text, "PASS") {
		t.Errorf("exit %d and PASS disagree: %s", code, text)
	}
}

// The fixtures are the probe's raw answers (stack-layers-merged-probe.md, stack-merge-async-probe.md
// and stackprobe.9gtf7p/). The group is arms b and c: plain pull request #43 merged first on
// 9e912699, then stack #46's layers #44 and #45, and main's tree equal to the staging tree of
// staging-b2. The probe merged those layers one at a time after an unstack, so the group's one
// merge-async call takes its shape from arm f1b. The negative cases are arm f1's stack #39
// (no-merge-method), arm a's stack #46 (lower-layer-unchecked) and arm f1b's stack #42 (moved-head).
// The probe measured no call without a merge method under squash-only and no moved head, so those
// two refusals carry GitHub's messages for a merge commit refused and a moved head on PUT .../merge,
// and the moved commit is named moved-head-of-41. The probe read pull requests under API version
// 2026-03-10, which drops merge_commit_sha; the checker reads under 2022-11-28, so each merged pull
// request's merge_commit_sha is the commit main's log shows for it. The rules add squash-only,
// legion's required_linear_history, and ruleset 12331919's one approving review with a code owner's
// review beside the probe's rules, which held none of them, and each record holds the read of
// CODEOWNERS such rules need: none in any of GitHub's three places. The rules also require ci from
// GitHub Actions (App 15368) and merge-window from the window's App (5341305) beside the probe's
// merge-bot, as main's rules from the cutover do, and each negative case holds a made-up read of
// each head its call needs (the lower layer's head and the top layer's current head), 400 ms before
// its call, that found both passed there. rules-probe-spike keeps the rules as the probe read them.
// The writes keep the run's reviews, posts and merge calls, and leave out its tree, commit, ref,
// pull request and stack writes. failure_posts stay empty: the probe posted no failure, and the
// check does not judge them. The probe's repository required no
// approval, so the probe posted no review: each review here holds the fields the run keeps from
// GitHub's answer to POST .../pulls/{n}/reviews, with a made-up id and time, legion-implementer[bot]
// (App 5341240, approving through its GITHUB_LEGION_REVIEWER profile) as its login and the pull
// request's tested head as its commit_id. Each pull request's author is sjawhar-agent[bot], as the
// probe's own reads of them answer. moved-head's top layer has a second review at its moved head,
// and its moved_head_read, a read of the pull request that found the moved head before the first
// post, is made up the same way. Arm a's stack #46 is also the group's, so lower-layer-unchecked
// keeps arm a's answers with its pull requests renumbered #47 and #48 in stack #49. The probe
// measured no merge-async call with a moved head; moved-head's answer is the 202 GitHub gives every
// accepted call, and its result carries GitHub's message for a moved head on PUT .../merge.
func TestGithubStackFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		code  int
		names []string
	}{
		{"pass", 0, []string{"main took the plain pull request #43 first", probeRefusal, mergeCommitRefusal, headModified}},
		{"plain-not-merged", 1, []string{"plain pull request #43 did not merge"}},
		{"merged-by-other-login", 1, []string{"layer #44 merged by sjawhar-agent[bot], not legion-implementer[bot]"}},
		{"stack-still-open", 1, []string{"GitHub left stack #46 open"}},
		{"plain-merged-after-layer", 1, []string{"main did not take the plain pull request #43 first"}},
		{"tree-differs", 1, []string{"not the staging tree 2f5b3e346eb90d2b12e0fb7b1c154335c7eccd05"}},
		{"squash-out-of-order", 1, []string{"out of stack order"}},
		{"two-parents", 1, []string{"has 2 parents"}},
		{"rules-probe-spike", 3, []string{"do not require linear history", "squash as their one merge method", "required_approving_review_count 0", "require_code_owner_review"}},
		{"no-merge-method-merge-commit", 1, []string{"no-merge-method left a merge commit on main"}},
		{"lower-layer-merged", 1, []string{"lower-layer-unchecked: layer #47 merged"}},
		{"moved-head-merged", 1, []string{"moved-head: layer #40 merged"}},
		{"lower-layer-call", 1, []string{"merge call for layer #44 below the top layer #45"}},
		{"unstack-call", 1, []string{"an unstack call"}},
		{"stack-state-unreadable", 3, []string{"stack #46's state is unread"}},
		{"main-history-unreadable", 3, []string{"layer #44's merge commit is unread"}},
		{"legion-repository", 1, []string{"not a scratch repository"}},
		{"approval-missing", 1, []string{"layer #44 merged with no approval from legion-implementer[bot] at its merged head 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec"}},
		{"approval-other-login", 1, []string{"layer #45 merged with no approval from legion-implementer[bot] at its merged head 7b1943c28b86fc1880afacebd1ba6191af4312b6", "sjawhar-agent[bot]"}},
		{"approval-other-head", 1, []string{"plain pull request #43 merged with no approval from legion-implementer[bot] at its merged head bae2f672250cab3933c6832ad03a6b5a16989696", "d0a895b9d7f192fe0840e3639e275bb0f74686f2"}},
		{"approval-unreadable", 3, []string{"review 6100000002 of #44 is unreadable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkStackReplay(t, filepath.Join("testdata", "github-stack", tc.name+".json"), stackReplayFlags, tc.code, tc.names...)
		})
	}
}

func TestGithubStackConfiguredReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		edit       func(map[string]any)
		flags      []string
		code       int
		diagnostic string
	}{
		{name: "configured identity", code: 0, diagnostic: "example-bot[bot]"},
		{name: "requested other App", flags: []string{"--merge-bot-app-id", "987655"}, code: 3, diagnostic: "--merge-bot-app-id 987655 does not match the record's 987654"},
		{name: "requested other check", flags: []string{"--merge-bot-check", "other-check"}, code: 3, diagnostic: "--merge-bot-check other-check does not match the record's stack gate"},
		{name: "requested other branch", flags: []string{"--main-ref", "main"}, code: 3, diagnostic: "--main-ref main does not match the record's trunk"},
		{name: "explicitly empty main ref", flags: []string{"--main-ref="}, code: 2, diagnostic: "--main-ref"},
		{name: "explicitly empty bot check", flags: []string{"--merge-bot-check="}, code: 2, diagnostic: "--merge-bot-check"},
		{name: "explicitly zero bot App ID", flags: []string{"--merge-bot-app-id=0"}, code: 2, diagnostic: "--merge-bot-app-id"},
		{name: "same production repository in uppercase", flags: []string{"--production-repo", "EXAMPLE-ORG/PRODUCTION"}, code: 0, diagnostic: "PASS: github-stack"},
		{name: "explicitly empty production repository", flags: []string{"--production-repo="}, code: 2, diagnostic: "--production-repo"},
		{name: "requested other production repository", flags: []string{"--production-repo", "example-org/other"}, code: 3, diagnostic: `UNKNOWN: --production-repo="example-org/other" differs from recorded "example-org/production"`},
		{name: "the record's repository is the production repository", edit: func(r map[string]any) {
			r["repo"] = "example-org/production"
		}, code: 1, diagnostic: "the record is of example-org/production, not a scratch repository"},
		{name: "a target with no production repository", edit: func(r map[string]any) {
			delete(r["target"].(map[string]any), "production_repo")
		}, code: 3, diagnostic: "--production-repo must name the operator's production repository"},
		{name: "a target with no production repository, named by its flag", edit: func(r map[string]any) {
			delete(r["target"].(map[string]any), "production_repo")
		}, flags: []string{"--production-repo", "example-org/production"}, code: 0, diagnostic: "example-bot[bot]"},
		{name: "rules from the main branch", edit: func(r map[string]any) {
			stackSet(r, "main", "group", "stack", 0, "stack", "base", "ref")
		}, code: 3, diagnostic: "stack 46 on trunk"},
		{name: "rules require another App", edit: func(r map[string]any) {
			stackSet(r, 987655, "main_rules", 1, "parameters", "required_status_checks", 0, "integration_id")
		}, code: 3, diagnostic: "App 987655"},
		{name: "post under another name", edit: func(r map[string]any) {
			stackSet(r, "other-check", "group", "posts", 0, "check", "name")
		}, code: 1, diagnostic: "stack gate success from App 987654"},
		{name: "partial merge history", edit: func(r map[string]any) {
			stackDrop(r, 1, "group", "merge_commits")
		}, code: 3, diagnostic: "merge commit is unread"},
		{name: "requested other CI App", flags: []string{"--ci-app-id", "987658"}, code: 3, diagnostic: "--ci-app-id 987658 does not match the record's 987657"},
		{name: "requested other window App", flags: []string{"--window-app-id", "987655"}, code: 3, diagnostic: "--window-app-id 987655 does not match the record's 987656"},
		{name: "requested other window check", flags: []string{"--window-check", "merge-window"}, code: 3, diagnostic: "--window-check merge-window does not match the record's window gate"},
		{name: "explicitly zero CI App ID", flags: []string{"--ci-app-id=0"}, code: 2, diagnostic: "--ci-app-id"},
		{name: "explicitly zero window App ID", flags: []string{"--window-app-id=0"}, code: 2, diagnostic: "--window-app-id"},
		{name: "explicitly empty window check", flags: []string{"--window-check="}, code: 2, diagnostic: "--window-check"},
		{name: "ci named as the window's check", flags: []string{"--window-check=ci"}, code: 2, diagnostic: "--window-check"},
		{name: "ci named as the bot's check", flags: []string{"--merge-bot-check=ci"}, code: 2, diagnostic: "--merge-bot-check"},
		{name: "a target with no CI App", edit: func(r map[string]any) {
			delete(r["target"].(map[string]any), "ci_app_id")
		}, code: 3, diagnostic: "--ci-app-id must be a positive GitHub App ID"},
		{name: "a target with no CI App, named by its flag", edit: func(r map[string]any) {
			delete(r["target"].(map[string]any), "ci_app_id")
		}, flags: []string{"--ci-app-id", "987657"}, code: 0, diagnostic: "example-bot[bot]"},
		{name: "a target with no window App", edit: func(r map[string]any) {
			delete(r["target"].(map[string]any), "window_app_id")
		}, code: 3, diagnostic: "--window-app-id must be a positive GitHub App ID"},
		{name: "a target with no window check, named by its flag", edit: func(r map[string]any) {
			delete(r["target"].(map[string]any), "window_check")
		}, flags: []string{"--window-check", "window gate"}, code: 0, diagnostic: "example-bot[bot]"},
		{name: "requested other ci check", flags: []string{"--ci-check", "ci"}, code: 3, diagnostic: "--ci-check ci does not match the record's ci gate"},
		{name: "explicitly empty ci check", flags: []string{"--ci-check="}, code: 2, diagnostic: "--ci-check"},
		{name: "ci named as merge-bot, a check of Dispatch's own", flags: []string{"--ci-check", "merge-bot"}, code: 2, diagnostic: "--ci-check"},
		{name: "the bot's check named by --ci-check as well", flags: []string{"--merge-bot-check", "stack gate", "--ci-check", "stack gate"}, code: 2, diagnostic: "--merge-bot-check"},
		{name: "the bot's check and the window's check named alike", flags: []string{"--merge-bot-check", "same gate", "--window-check", "same gate"}, code: 2, diagnostic: "--window-check"},
		{name: "a target with no ci check means ci", edit: func(r map[string]any) {
			delete(r["target"].(map[string]any), "ci_check")
		}, code: 3, diagnostic: "trunk's rules do not require ci from App 987657"},
		{name: "a target with no ci check, named by its flag", edit: func(r map[string]any) {
			delete(r["target"].(map[string]any), "ci_check")
		}, flags: []string{"--ci-check", "ci gate"}, code: 0, diagnostic: "example-bot[bot]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "github-stack", "pass.json"))
			if err != nil {
				t.Fatal(err)
			}
			renamed := strings.NewReplacer(
				"cybermonklabs/merge-queue-spike", "example-org/stack-sandbox",
				"legion-implementer", "example-bot",
				`"merge-bot"`, `"stack gate"`,
				`\"merge-bot\"`, `\"stack gate\"`,
				`"merge-window"`, `"window gate"`,
				`"ci"`, `"ci gate"`,
				`\"ci\"`, `\"ci gate\"`,
				"5341240", "987654",
				"5341305", "987656",
				"15368", "987657",
				`"ref": "main"`, `"ref": "trunk"`,
			).Replace(string(raw))
			var record map[string]any
			if err := json.Unmarshal([]byte(renamed), &record); err != nil {
				t.Fatal(err)
			}
			record["target"] = map[string]any{"app_id": 987654, "check_name": "stack gate", "ci_app_id": 987657, "ci_check": "ci gate", "window_app_id": 987656, "window_check": "window gate", "main_ref": "trunk", "production_repo": "example-org/production"}
			if tc.edit != nil {
				tc.edit(record)
			}
			b, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "alternate-stack.json")
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.code == 2 {
				var stdout, stderr bytes.Buffer
				code := run(t.Context(), append([]string{"github-stack", "--from-file", path}, tc.flags...), &stdout, &stderr)
				checkReplayUsage(t, tc.diagnostic, code, stdout.String()+stderr.String())
				return
			}
			checkStackReplay(t, path, append([]string{"--layers", "2"}, tc.flags...), tc.code, tc.diagnostic)
		})
	}
}

func stackValue(v any, path ...any) any {
	for _, step := range path {
		switch key := step.(type) {
		case string:
			v = v.(map[string]any)[key]
		case int:
			v = v.([]any)[key]
		}
	}
	return v
}

func stackSet(r map[string]any, value any, path ...any) {
	parent := stackValue(r, path[:len(path)-1]...)
	switch key := path[len(path)-1].(type) {
	case string:
		parent.(map[string]any)[key] = value
	case int:
		parent.([]any)[key] = value
	}
}

func stackDrop(r map[string]any, i int, path ...any) {
	stackSet(r, slices.Delete(slices.Clone(stackValue(r, path...).([]any)), i, i+1), path...)
}

func stackSetAll(r map[string]any, fields map[string]any, path ...any) {
	for key, value := range fields {
		stackSet(r, value, append(slices.Clone(path), key)...)
	}
}

const zeroTime = "0001-01-01T00:00:00Z"

// Each case is pass.json with one change, so the rule it names is the only one that can decide it.
// Its negative cases are 0 no-merge-method, 1 lower-layer-unchecked and 2 moved-head.
func TestGithubStackFromChangedPass(t *testing.T) {
	t.Parallel()
	refused := map[string]any{"http_status": 429, "status": "", "uuid": "", "message": "API rate limit exceeded", "answered_merge_method": "", "result": ""}
	for _, tc := range []struct {
		name   string
		change func(r map[string]any)
		flags  []string
		code   int
		names  []string
	}{
		{"rules without linear history", func(r map[string]any) { stackDrop(r, 2, "main_rules") }, nil, 3, []string{"do not require linear history"}},
		{"rules that allow merge commits", func(r map[string]any) {
			stackSet(r, []any{"merge", "squash"}, "main_rules", 0, "parameters", "allowed_merge_methods")
		}, nil, 3, []string{"squash as their one merge method"}},
		{"rules with no pull_request rule", func(r map[string]any) { stackDrop(r, 0, "main_rules") }, nil, 3, []string{"squash as their one merge method"}},
		{"rules with a merge queue", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "main_rules").([]any), map[string]any{"type": "merge_queue", "ruleset_id": 28951581}), "main_rules")
		}, nil, 3, []string{"merge_queue"}},
		{"merge-bot from any App", func(r map[string]any) {
			delete(stackValue(r, "main_rules", 1, "parameters", "required_status_checks", 0).(map[string]any), "integration_id")
		}, nil, 3, []string{"merge-bot from any App, not App 5341240"}},
		{"merge-bot pinned to another App", func(r map[string]any) {
			stackSet(r, 15368, "main_rules", 1, "parameters", "required_status_checks", 0, "integration_id")
		}, nil, 3, []string{"merge-bot from App 15368, not App 5341240"}},
		{"rules without merge-bot", func(r map[string]any) {
			stackDrop(r, 0, "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"main's rules do not require merge-bot from App 5341240"}},
		{"the cutover's three checks, each from its App", func(map[string]any) {}, nil, 0, []string{"main took the plain pull request #43 first"}},
		{"rules that require merge-bot alone", func(r map[string]any) {
			stackSet(r, []any{map[string]any{"context": "merge-bot", "integration_id": 5341240}}, "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"main's rules do not require ci from App 15368", "main's rules do not require merge-window from App 5341305"}},
		{"rules without merge-window", func(r map[string]any) {
			stackDrop(r, 2, "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"main's rules do not require merge-window from App 5341305"}},
		{"rules without ci", func(r map[string]any) {
			stackDrop(r, 1, "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"main's rules do not require ci from App 15368"}},
		{"merge-window pinned to the merge-bot's App", func(r map[string]any) {
			stackSet(r, 5341240, "main_rules", 1, "parameters", "required_status_checks", 2, "integration_id")
		}, nil, 3, []string{"main's rules require merge-window from App 5341240, not App 5341305"}},
		{"merge-window from any App", func(r map[string]any) {
			delete(stackValue(r, "main_rules", 1, "parameters", "required_status_checks", 2).(map[string]any), "integration_id")
		}, nil, 3, []string{"main's rules require merge-window from any App, not App 5341305"}},
		{"ci pinned to the merge-bot's App", func(r map[string]any) {
			stackSet(r, 5341240, "main_rules", 1, "parameters", "required_status_checks", 1, "integration_id")
		}, nil, 3, []string{"main's rules require ci from App 5341240, not App 15368"}},
		{"rules judged under another window check", func(map[string]any) {}, append(slices.Clone(stackReplayFlags), "--window-check", "window gate"), 3, []string{
			"main's rules require merge-window from App 5341305 (ruleset 28951581): the profile cutover requires ci from App 15368, merge-bot from App 5341240 and window gate from App 5341305, and no other check",
			"main's rules do not require window gate from App 5341305",
		}},
		{"rules unread", func(r map[string]any) { stackSet(r, nil, "main_rules") }, nil, 3, []string{"no rules for main"}},
		{"rules that also require pr-title, which the profile cutover does not hold", func(r map[string]any) {
			checks := stackValue(r, "main_rules", 1, "parameters", "required_status_checks").([]any)
			stackSet(r, append(checks, map[string]any{"context": "pr-title", "integration_id": 15368}), "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"main's rules require pr-title from App 15368 (ruleset 28951581): the profile cutover requires ci from App 15368, merge-bot from App 5341240 and merge-window from App 5341305, and no other check"}},
		{"rules that also require ci from any App", func(r map[string]any) {
			checks := stackValue(r, "main_rules", 1, "parameters", "required_status_checks").([]any)
			stackSet(r, append(checks, map[string]any{"context": "ci"}), "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"main's rules require ci from any App, not App 15368"}},
		{"ci required from a second ruleset", func(r map[string]any) {
			stackDrop(r, 1, "main_rules", 1, "parameters", "required_status_checks")
			stackSet(r, append(stackValue(r, "main_rules").([]any), map[string]any{"type": "required_status_checks", "ruleset_id": 31000003, "parameters": map[string]any{"strict_required_status_checks_policy": false, "required_status_checks": []any{map[string]any{"context": "ci", "integration_id": 15368}}}}), "main_rules")
			stackSet(r, append(stackValue(r, "ruleset_bypass").([]any), map[string]any{"ruleset_id": 31000003, "current_user_can_bypass": "never"}), "ruleset_bypass")
		}, nil, 0, []string{"main took the plain pull request #43 first"}},
		{"a second ruleset that requires another check", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "main_rules").([]any), map[string]any{"type": "required_status_checks", "ruleset_id": 31000003, "parameters": map[string]any{"strict_required_status_checks_policy": false, "required_status_checks": []any{map[string]any{"context": "ci-ok", "integration_id": 15368}}}}), "main_rules")
			stackSet(r, append(stackValue(r, "ruleset_bypass").([]any), map[string]any{"ruleset_id": 31000003, "current_user_can_bypass": "never"}), "ruleset_bypass")
		}, nil, 3, []string{"main's rules require ci-ok from App 15368 (ruleset 31000003)"}},
		{"classic protection that requires ci", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200, "required_status_checks": map[string]any{"contexts": []any{"ci"}, "checks": []any{map[string]any{"context": "ci", "app_id": 15368}}}}, "main_protection")
		}, nil, 3, []string{"main's classic branch protection requires status checks ci", "the profile cutover requires ci from App 15368, merge-bot from App 5341240 and merge-window from App 5341305 from rulesets, and no other check"}},
		{"classic protection the token cannot read", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 403, "message": "Resource not accessible by integration"}, "main_protection")
		}, nil, 3, []string{"main's classic branch protection is unreadable: HTTP 403"}},
		{"no classic protection recorded", func(r map[string]any) { stackSet(r, nil, "main_protection") }, nil, 3, []string{"the record holds no classic branch protection for main"}},
		{"a required workflow", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "main_rules").([]any), map[string]any{"type": "workflows", "ruleset_id": 28951581}), "main_rules")
		}, nil, 3, []string{"main's rules hold a workflows rule (ruleset 28951581)"}},
		{"replayed with --profile cutover", func(map[string]any) {}, append([]string{"--profile", "cutover"}, stackReplayFlags...), 0, []string{"main took the plain pull request #43 first"}},
		{"the bot's token can always bypass the rules' ruleset", func(r map[string]any) {
			stackSet(r, "always", "ruleset_bypass", 0, "current_user_can_bypass")
		}, nil, 3, []string{`current_user_can_bypass "always" on ruleset 28951581`}},
		{"the bot's token can bypass the rules' ruleset through a pull request", func(r map[string]any) {
			stackSet(r, "pull_requests_only", "ruleset_bypass", 0, "current_user_can_bypass")
		}, nil, 3, []string{`current_user_can_bypass "pull_requests_only" on ruleset 28951581`}},
		{"a bypass read that GitHub answered with no value", func(r map[string]any) {
			stackSet(r, "", "ruleset_bypass", 0, "current_user_can_bypass")
		}, nil, 3, []string{`current_user_can_bypass "" on ruleset 28951581`}},
		{"a record without the bypass read", func(r map[string]any) { delete(r, "ruleset_bypass") }, nil, 3, []string{"no read of current_user_can_bypass on ruleset 28951581"}},
		{"a bypass read of a ruleset other than the rules'", func(r map[string]any) {
			stackSet(r, 12331919, "ruleset_bypass", 0, "ruleset_id")
		}, nil, 3, []string{"no read of current_user_can_bypass on ruleset 28951581"}},
		{"linear history from a second ruleset whose bypass is unread", func(r map[string]any) {
			stackSet(r, 31000001, "main_rules", 2, "ruleset_id")
		}, nil, 3, []string{"no read of current_user_can_bypass on ruleset 31000001"}},
		{"linear history from a second ruleset the bot's token cannot bypass", func(r map[string]any) {
			stackSet(r, 31000001, "main_rules", 2, "ruleset_id")
			stackSet(r, append(stackValue(r, "ruleset_bypass").([]any), map[string]any{"ruleset_id": 31000001, "current_user_can_bypass": "never"}), "ruleset_bypass")
		}, nil, 0, nil},
		{"a ruleset that applies none of the route's rules to main needs no bypass read", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "main_rules").([]any), map[string]any{"type": "deletion", "ruleset_id": 31000002}), "main_rules")
		}, nil, 0, nil},
		{"replayed with --layers 3", func(map[string]any) {}, []string{"--layers", "3"}, 3, []string{"--layers 3 differs from the recorded 2"}},
		{"a record that names no repository", func(r map[string]any) { stackSet(r, "", "repo") }, nil, 3, []string{"names no repository"}},
		{"the App's login unread", func(r map[string]any) { stackSet(r, nil, "app") }, nil, 3, []string{"the App's login is unread"}},
		{"checks from another App", func(r map[string]any) { stackSet(r, 15368, "app", "id") }, nil, 3, []string{"App 15368, not App 5341240"}},
		{"no group", func(r map[string]any) { stackSet(r, nil, "group") }, nil, 3, []string{"holds no group"}},
		{"the staging tree unread", func(r map[string]any) { stackSet(r, nil, "group", "staging") }, nil, 3, []string{"staging tree is unread"}},
		{"a layer's stack object at another position", func(r map[string]any) { stackSet(r, 1, "group", "stack", 1, "stack", "position") }, nil, 3, []string{"layer #45's stack object"}},
		{"a layer without its stack object", func(r map[string]any) { stackSet(r, nil, "group", "stack", 1, "stack") }, nil, 3, []string{"layer #45 has no stack object"}},
		{"no writes", func(r map[string]any) { stackSet(r, []any{}, "writes") }, nil, 3, []string{"no writes"}},
		{"the plain merge unrecorded", func(r map[string]any) { stackSet(r, nil, "group", "plain_merge") }, nil, 3, []string{"plain merge is unrecorded"}},
		{"GitHub refusing the plain merge", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 405, "merged": false, "merge_sha": "", "message": "Repository rule violations found\n\n" + probeRefusal + "\n\n"}, "group", "plain_merge")
		}, nil, 1, []string{"GitHub refused the plain merge of #43"}},
		{"the plain pull request merged by another login", func(r map[string]any) { stackSet(r, "sjawhar-agent[bot]", "group", "plain", "merged_by") }, nil, 1, []string{"plain pull request #43 merged by sjawhar-agent[bot]"}},
		{"no merge-async call", func(r map[string]any) { stackSet(r, nil, "group", "merge_async") }, nil, 3, []string{"made no merge-async call"}},
		{"merge-async at layer 1's head", func(r map[string]any) {
			stackSet(r, stackValue(r, "group", "stack", 0, "head"), "group", "merge_async", "sha")
		}, nil, 1, []string{"not the top layer #45 at its tested head"}},
		{"merge-async naming no merge_method", func(r map[string]any) { stackSet(r, "", "group", "merge_async", "merge_method") }, nil, 1, []string{`merge_method ""`}},
		{"GitHub answering merge_method default", func(r map[string]any) { stackSet(r, "default", "group", "merge_async", "answered_merge_method") }, nil, 1, []string{`answered "default"`}},
		{"a request still pending", func(r map[string]any) { stackSet(r, "pending", "group", "merge_async", "result") }, nil, 3, []string{"never ended"}},
		{"no result read", func(r map[string]any) { stackSet(r, "", "group", "merge_async", "result") }, nil, 3, []string{"no result"}},
		{"GitHub failing the request", func(r map[string]any) {
			stackSet(r, "failed", "group", "merge_async", "result")
			stackSet(r, probeRefusal, "group", "merge_async", "result_message")
		}, nil, 1, []string{"reads failed"}},
		{"a call refused for a rate limit", func(r map[string]any) { stackSetAll(r, refused, "group", "merge_async") }, nil, 3, []string{"did not judge"}},
		{"a call with no answer time", func(r map[string]any) { stackSet(r, zeroTime, "group", "merge_async", "answered_at") }, nil, 3, []string{"no call or answer time"}},
		{"main's head unread at the end", func(r map[string]any) { stackSet(r, nil, "group", "final_main") }, nil, 3, []string{"main's head at the end is unread"}},
		{"main's tree unread at the end", func(r map[string]any) { stackSet(r, "", "group", "final_main", "tree") }, nil, 3, []string{"records no tree"}},
		{"main's head past the top layer's squash", func(r map[string]any) {
			stackSet(r, "0617fb2410225c2ad9955ba414bc1fa808bc6cb2", "group", "final_main", "sha")
		}, nil, 1, []string{"not the top layer's squash"}},
		{"a merge with no time", func(r map[string]any) { stackSet(r, zeroTime, "group", "stack", 0, "merged_at") }, nil, 3, []string{"merge with no time"}},
		{"a negative case not recorded", func(r map[string]any) { stackDrop(r, 2, "negatives") }, nil, 3, []string{"moved-head was not recorded"}},
		{"no-merge-method not recorded", func(r map[string]any) { stackDrop(r, 0, "negatives") }, nil, 3, []string{"no-merge-method was not recorded"}},
		{"lower-layer-unchecked not recorded", func(r map[string]any) { stackDrop(r, 1, "negatives") }, nil, 3, []string{"lower-layer-unchecked was not recorded"}},
		{"a negative request still pending", func(r map[string]any) { stackSet(r, "pending", "negatives", 0, "merge_async", "result") }, nil, 3, []string{"no-merge-method", "never ended"}},
		{"a negative call refused for a rate limit", func(r map[string]any) { stackSetAll(r, refused, "negatives", 1, "merge_async") }, nil, 3, []string{"lower-layer-unchecked", "did not judge"}},
		{"a negative case with no call", func(r map[string]any) { stackSet(r, nil, "negatives", 1, "merge_async") }, nil, 3, []string{"lower-layer-unchecked made no merge-async call"}},
		{"a negative layer without its stack object", func(r map[string]any) { stackSet(r, nil, "negatives", 0, "stack", 0, "stack") }, nil, 3, []string{"layer #37 has no stack object"}},
		{"no-merge-method merged with squash commits", func(r map[string]any) {
			for i, sha := range []string{"squash-of-37", "squash-of-38"} {
				stackSetAll(r, map[string]any{"merged_at": "2026-12-18T03:43:5" + strconv.Itoa(i) + "Z", "merge_commit_sha": sha, "merged_by": "legion-implementer[bot]"}, "negatives", 0, "stack", i)
			}
			stackSetAll(r, map[string]any{"result": "merged", "result_message": "Pull request was merged."}, "negatives", 0, "merge_async")
			stackSet(r, []any{
				map[string]any{"sha": "squash-of-37", "tree": "tree-37", "parents": []any{"07747f89ebc5f206bf567e9b61119bfc70b0cab2"}},
				map[string]any{"sha": "squash-of-38", "tree": "tree-38", "parents": []any{"squash-of-37"}},
			}, "negatives", 0, "merge_commits")
		}, nil, 0, []string{"no-merge-method: GitHub merged with squash commits and left no merge commit"}},
		{"no-merge-method merged with its merge commits unread", func(r map[string]any) {
			for i, sha := range []string{"squash-of-37", "squash-of-38"} {
				stackSetAll(r, map[string]any{"merged_at": "2026-12-18T03:43:5" + strconv.Itoa(i) + "Z", "merge_commit_sha": sha}, "negatives", 0, "stack", i)
			}
			stackSet(r, "merged", "negatives", 0, "merge_async", "result")
		}, nil, 3, []string{"layer #37's merge commit is unread"}},
		{"lower-layer-unchecked with a post on the lower layer", func(r map[string]any) {
			post := map[string]any{"number": 47, "posted_at": "2026-12-18T03:49:20.100Z", "check": map[string]any{"name": "merge-bot", "status": "completed", "conclusion": "success", "head_sha": "7fed8b6ea2479290fb43ad90b8d1e425b39bfdec", "app": map[string]any{"id": 5341240}}}
			stackSet(r, append([]any{post}, stackValue(r, "negatives", 1, "posts").([]any)...), "negatives", 1, "posts")
		}, nil, 3, []string{"lower-layer-unchecked did not test what it names"}},
		{"lower-layer-unchecked with another App's merge-bot on its lower layer", func(r map[string]any) {
			post := map[string]any{"number": 47, "posted_at": "2026-12-18T03:49:20.100Z", "check": map[string]any{"name": "merge-bot", "status": "completed", "conclusion": "success", "head_sha": "7fed8b6ea2479290fb43ad90b8d1e425b39bfdec", "app": map[string]any{"id": 15368}}}
			stackSet(r, append([]any{post}, stackValue(r, "negatives", 1, "posts").([]any)...), "negatives", 1, "posts")
		}, nil, 0, []string{"lower-layer-unchecked: GitHub refused it: " + probeRefusal}},
		{"moved-head with no moved head", func(r map[string]any) { stackSet(r, "", "negatives", 2, "moved_head") }, nil, 3, []string{"moved-head did not test what it names"}},
		{"moved-head called at its moved head", func(r map[string]any) { stackSet(r, "moved-head-of-41", "negatives", 2, "merge_async", "sha") }, nil, 3, []string{"moved-head did not test what it names"}},
		{"moved-head with no post on the moved head", func(r map[string]any) {
			stackSet(r, "87d286cd5aed59fbfb922922e1625f04cf186743", "negatives", 2, "posts", 1, "check", "head_sha")
		}, nil, 3, []string{"moved-head did not test what it names"}},
		{"no-merge-method naming squash", func(r map[string]any) { stackSet(r, "squash", "negatives", 0, "merge_async", "merge_method") }, nil, 3, []string{"no-merge-method did not test what it names"}},
		{"a negative request merged with no layer merged", func(r map[string]any) {
			stackSetAll(r, map[string]any{"result": "merged", "result_message": "Pull request was merged."}, "negatives", 1, "merge_async")
		}, nil, 3, []string{"lower-layer-unchecked: the request reads merged, but no layer reads merged"}},
		{"a plain merge answered for a rate limit", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 429, "merged": false, "merge_sha": "", "message": "API rate limit exceeded"}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 429", "did not judge"}},
		{"a plain merge with no answer", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 0, "merged": false, "merge_sha": "", "message": ""}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 0", "did not judge"}},
		{"a plain merge answered 401", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 401, "merged": false, "merge_sha": "", "message": "Bad credentials"}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 401", "did not judge"}},
		{"a plain merge answered 403", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 403, "merged": false, "merge_sha": "", "message": "Resource not accessible by integration"}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 403", "did not judge"}},
		{"a plain merge answered 404", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 404, "merged": false, "merge_sha": "", "message": "Not Found"}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 404", "did not judge"}},
		{"a plain merge answered 500", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 500, "merged": false, "merge_sha": "", "message": ""}, "group", "plain_merge")
		}, nil, 3, []string{"the plain merge of #43 answered HTTP 500", "did not judge"}},
		{"moved-head refused for a missing merge-bot", func(r map[string]any) { stackSet(r, probeRefusal, "negatives", 2, "merge_async", "result_message") }, nil, 3, []string{"moved-head: GitHub refused it for another reason than the pin: " + probeRefusal}},
		{"moved-head whose head did not move", func(r map[string]any) {
			const tested = "87d286cd5aed59fbfb922922e1625f04cf186743"
			stackSet(r, tested, "negatives", 2, "moved_head")
			stackSet(r, tested, "negatives", 2, "posts", 1, "check", "head_sha")
			stackSet(r, tested, "negatives", 2, "moved_head_read", "sha")
		}, nil, 3, []string{"moved-head did not test what it names", "did not move"}},
		{"main's rules that require up-to-date branches", func(r map[string]any) {
			stackSet(r, true, "main_rules", 1, "parameters", "strict_required_status_checks_policy")
		}, nil, 3, []string{"strict_required_status_checks_policy"}},
		{"main's rules that record no up-to-date policy", func(r map[string]any) {
			delete(stackValue(r, "main_rules", 1, "parameters").(map[string]any), "strict_required_status_checks_policy")
		}, nil, 3, []string{"main's rules record no strict_required_status_checks_policy (ruleset 28951581)"}},
		{"a negative call refused as already pending", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 409, "status": "", "uuid": "", "message": "A merge request is already pending for this pull request.", "answered_merge_method": "", "result": "", "result_message": ""}, "negatives", 1, "merge_async")
		}, nil, 3, []string{"lower-layer-unchecked: merge-async on #48 answered HTTP 409", "did not judge"}},
		{"a negative call refused by the basic checks", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 400, "status": "", "uuid": "", "message": "Pull Request is not mergeable", "answered_merge_method": "", "result": "", "result_message": ""}, "negatives", 0, "merge_async")
		}, nil, 3, []string{"no-merge-method: merge-async on #38 answered HTTP 400", "did not judge"}},
		{"lower-layer-unchecked refused for another reason", func(r map[string]any) {
			stackSet(r, mergeCommitRefusal, "negatives", 1, "merge_async", "result_message")
		}, nil, 3, []string{"lower-layer-unchecked: GitHub refused it for another reason"}},
		{"the group with no posts and no main reads", func(r map[string]any) {
			stackSet(r, []any{}, "group", "posts")
			stackSet(r, []any{}, "group", "main_reads")
		}, nil, 3, []string{"no merge-bot post on plain pull request #43's head"}},
		{"a layer post from another App and one that is not a success", func(r map[string]any) {
			stackSet(r, 15368, "group", "posts", 1, "check", "app", "id")
			stackSet(r, "failure", "group", "posts", 2, "check", "conclusion")
		}, nil, 1, []string{"layer #44's merge-bot at 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec is merge-bot success from App 15368", "layer #45's merge-bot at 7b1943c28b86fc1880afacebd1ba6191af4312b6 is merge-bot failure from App 5341240"}},
		{"a layer post after a read of the tested main, not the plain squash", func(r map[string]any) {
			stackSet(r, "9e912699fe48a2cd47264225fed164d082ba2d2b", "group", "main_reads", 2, "sha")
		}, nil, 1, []string{"layer #44's merge-bot followed a read of main at 9e912699fe48a2cd47264225fed164d082ba2d2b, not 36d9d9361030030e44bef9eb82df33f38e53a1f7"}},
		{"the plain post after its merge call", func(r map[string]any) { stackSet(r, "2026-12-18T03:50:53.000Z", "group", "posts", 0, "posted_at") }, nil, 1, []string{"plain pull request #43's merge-bot at bae2f672250cab3933c6832ad03a6b5a16989696 was posted at 2026-12-18T03:50:53Z, not before its merge call"}},
		{"no read of main before the plain post", func(r map[string]any) {
			stackDrop(r, 0, "group", "main_reads")
			stackDrop(r, 0, "group", "main_reads")
		}, nil, 3, []string{"no read of main before plain pull request #43's merge-bot"}},
		{"a second merge-async call on the top layer", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "writes").([]any),
				map[string]any{"method": "PUT", "path": "/repos/cybermonklabs/merge-queue-spike/pulls/45/merge-async", "at": "2026-12-18T03:51:03Z", "http_status": 202},
			), "writes")
		}, nil, 1, []string{"the record holds 2 merge-async calls on the top layer #45, not 1"}},
		{"a plain merge at another head with another method", func(r map[string]any) {
			stackSetAll(r, map[string]any{"sha": "7fed8b6ea2479290fb43ad90b8d1e425b39bfdec", "merge_method": "rebase"}, "group", "plain_merge")
		}, nil, 1, []string{"the plain merge of #43 named sha 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec and merge_method \"rebase\""}},
		{"a merge call on the top layer and a GraphQL write", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "writes").([]any),
				map[string]any{"method": "PUT", "path": "/repos/cybermonklabs/merge-queue-spike/pulls/45/merge", "at": "2026-12-18T03:51:03Z", "http_status": 405},
				map[string]any{"method": "POST", "path": "/graphql", "at": "2026-12-18T03:51:04Z", "http_status": 200},
			), "writes")
		}, nil, 1, []string{"a PUT .../merge of layer #45", "a GraphQL write"}},
		{"a negative case on the group's stack", func(r map[string]any) { stackSet(r, 46, "negatives", 1, "stack_number") }, nil, 3, []string{"stack #46 appears twice"}},
		{"a negative case reusing a group pull request", func(r map[string]any) { stackSet(r, 44, "negatives", 1, "stack", 0, "number") }, nil, 3, []string{"pull request #44 appears twice"}},
		{"lower-layer-unchecked with its lower layer merged", func(r map[string]any) {
			stackSetAll(r, map[string]any{"merged_at": "2026-12-18T03:49:40Z", "merge_commit_sha": "squash-of-47", "merged_by": "legion-implementer[bot]"}, "negatives", 1, "stack", 0)
		}, nil, 1, []string{"lower-layer-unchecked: layer #47 merged"}},
		{"the App's id with no slug", func(r map[string]any) { stackSet(r, "", "app", "slug") }, nil, 3, []string{"the App's login is unread"}},
		{"moved-head with no post on its lower layer", func(r map[string]any) { stackDrop(r, 0, "negatives", 2, "posts") }, nil, 3, []string{"moved-head did not test what it names"}},
		{"a negative post from another App", func(r map[string]any) { stackSet(r, 15368, "negatives", 0, "posts", 0, "check", "app", "id") }, nil, 3, []string{"no-merge-method did not test what it names"}},
		{"the group's call on its lower layer", func(r map[string]any) { stackSet(r, 44, "group", "merge_async", "number") }, nil, 1, []string{"the group's merge-async named #44"}},
		{"moved-head with no read of its moved head", func(r map[string]any) {
			delete(stackValue(r, "negatives", 2).(map[string]any), "moved_head_read")
		}, nil, 3, []string{"moved-head did not test what it names", "never read the moved head"}},
		{"moved-head read its moved head after the first post", func(r map[string]any) {
			stackSet(r, "2026-12-18T03:46:06.500Z", "negatives", 2, "moved_head_read", "at")
		}, nil, 3, []string{"moved-head did not test what it names", "never read the moved head"}},
		{"moved-head read the tested head", func(r map[string]any) {
			stackSet(r, "87d286cd5aed59fbfb922922e1625f04cf186743", "negatives", 2, "moved_head_read", "sha")
		}, nil, 3, []string{"moved-head did not test what it names", "never read the moved head"}},
		{"a review that is not an approval", func(r map[string]any) { stackSet(r, "COMMENTED", "group", "reviews", 1, "state") }, nil, 1, []string{"layer #44 merged with no approval from legion-implementer[bot]"}},
		{"no approvals at all", func(r map[string]any) { stackSet(r, []any{}, "group", "reviews") }, nil, 1, []string{"plain pull request #43 merged with no approval from legion-implementer[bot]"}},
		{"the group's reviews unread", func(r map[string]any) { stackSet(r, nil, "group", "reviews") }, nil, 3, []string{"the group's reviews are unread"}},
		{"a review with no id", func(r map[string]any) { stackSet(r, 0, "group", "reviews", 0, "id") }, nil, 3, []string{"review 0 of #43 is unreadable"}},
		{"an unreadable review in a negative case", func(r map[string]any) { stackSet(r, "", "negatives", 1, "reviews", 0, "login") }, nil, 3, []string{"review 6100000006 of #47 is unreadable"}},
		{"a negative case's reviews unread", func(r map[string]any) { stackSet(r, nil, "negatives", 0, "reviews") }, nil, 3, []string{"no-merge-method's reviews are unread"}},
		{"lower-layer-unchecked without an approval on its lower layer", func(r map[string]any) { stackDrop(r, 0, "negatives", 1, "reviews") }, nil, 3, []string{"lower-layer-unchecked did not test what it names"}},
		{"moved-head without an approval at its moved head", func(r map[string]any) { stackDrop(r, 2, "negatives", 2, "reviews") }, nil, 3, []string{"moved-head did not test what it names"}},
		{"no-merge-method with its top layer approved by another login", func(r map[string]any) {
			stackSet(r, "sjawhar-agent[bot]", "negatives", 0, "reviews", 1, "login")
		}, nil, 3, []string{"no-merge-method did not test what it names"}},
		{"no-merge-method merged with squash commits and no approval", func(r map[string]any) {
			for i, sha := range []string{"squash-of-37", "squash-of-38"} {
				stackSetAll(r, map[string]any{"merged_at": "2026-12-18T03:43:5" + strconv.Itoa(i) + "Z", "merge_commit_sha": sha, "merged_by": "legion-implementer[bot]"}, "negatives", 0, "stack", i)
			}
			stackSetAll(r, map[string]any{"result": "merged", "result_message": "Pull request was merged."}, "negatives", 0, "merge_async")
			stackSet(r, []any{
				map[string]any{"sha": "squash-of-37", "tree": "tree-37", "parents": []any{"07747f89ebc5f206bf567e9b61119bfc70b0cab2"}},
				map[string]any{"sha": "squash-of-38", "tree": "tree-38", "parents": []any{"squash-of-37"}},
			}, "negatives", 0, "merge_commits")
			stackSet(r, []any{}, "negatives", 0, "reviews")
		}, nil, 1, []string{"no-merge-method: layer #37 merged with no approval from legion-implementer[bot] at its merged head 25e034ca814a0f9f84d72d70508ef23b580f3e33"}},
		{"a pull request opened by App 5341240", func(r map[string]any) { stackSet(r, standBot, "group", "plain", "author") }, nil, 1, []string{"plain pull request #43 was opened by legion-implementer[bot], App 5341240's own login"}},
		{"a layer whose author is unread", func(r map[string]any) { stackSet(r, "", "group", "stack", 1, "author") }, nil, 3, []string{"layer #45's author is unread"}},
		{"a negative layer opened by App 5341240", func(r map[string]any) { stackSet(r, standBot, "negatives", 0, "stack", 0, "author") }, nil, 1, []string{"no-merge-method: layer #37 was opened by legion-implementer[bot], App 5341240's own login"}},
		{"x1: moved-head refused for a missing approval", func(r map[string]any) { stackSet(r, approvalRefusal, "negatives", 2, "merge_async", "result_message") }, nil, 3, []string{"moved-head: GitHub refused it for another reason than the pin: " + approvalRefusal}},
		{"x2: moved-head's call answered HTTP 422 Validation Failed", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 422, "status": "", "uuid": "", "message": "Validation Failed", "answered_merge_method": "", "result": "", "result_message": ""}, "negatives", 2, "merge_async")
		}, nil, 3, []string{"moved-head: GitHub refused it for another reason than the pin: Validation Failed"}},
		{"moved-head refused with HTTP 409 for its moved head", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 409, "status": "", "uuid": "", "message": headModified, "answered_merge_method": "", "result": "", "result_message": ""}, "negatives", 2, "merge_async")
		}, nil, 0, []string{"moved-head: GitHub refused it for the pin: " + headModified}},
		{"moved-head refused with HTTP 400 for its moved head", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 400, "status": "", "uuid": "", "message": headModified, "answered_merge_method": "", "result": "", "result_message": ""}, "negatives", 2, "merge_async")
		}, nil, 0, []string{"moved-head: GitHub refused it for the pin: " + headModified}},
		{"moved-head refused with HTTP 409 as already pending", func(r map[string]any) {
			stackSetAll(r, map[string]any{"http_status": 409, "status": "", "uuid": "", "message": "A merge request is already pending for this pull request.", "answered_merge_method": "", "result": "", "result_message": ""}, "negatives", 2, "merge_async")
		}, nil, 3, []string{"moved-head: GitHub refused it for another reason than the pin: A merge request is already pending"}},
		{"moved-head refused for a missing merge-bot at its tested head's sha", func(r map[string]any) {
			stackSet(r, `Required status check "merge-bot" is expected at 87d286cd5aed59fbfb922922e1625f04cf186743.`, "negatives", 2, "merge_async", "result_message")
		}, nil, 3, []string{"moved-head: GitHub refused it for another reason than the pin: Required status check \"merge-bot\""}},
		{"moved-head refused for merge-bot and a modified head together", func(r map[string]any) {
			stackSet(r, "Repository rule violations found\n\n"+probeRefusal+"\n\n"+headModified, "negatives", 2, "merge_async", "result_message")
		}, nil, 3, []string{"moved-head: GitHub refused it for another reason than the pin"}},
		{"moved-head refused for a missing approval at its head sha", func(r map[string]any) {
			stackSet(r, approvalRefusal+" The head sha is 87d286cd5aed59fbfb922922e1625f04cf186743.", "negatives", 2, "merge_async", "result_message")
		}, nil, 3, []string{"moved-head: GitHub refused it for another reason than the pin: " + approvalRefusal}},
		{"x7: rules that require two approvals", func(r map[string]any) {
			stackSet(r, 2, "main_rules", 0, "parameters", "required_approving_review_count")
		}, nil, 3, []string{"required_approving_review_count 2"}},
		{"rules that require no approval", func(r map[string]any) {
			stackSet(r, 0, "main_rules", 0, "parameters", "required_approving_review_count")
		}, nil, 3, []string{"required_approving_review_count 0 (ruleset 28951581), not the route's 1"}},
		{"rules that record no approving-review count", func(r map[string]any) {
			delete(stackValue(r, "main_rules", 0, "parameters").(map[string]any), "required_approving_review_count")
		}, nil, 3, []string{"main's rules record no required_approving_review_count (ruleset 28951581)"}},
		{"rules without a code owner's review", func(r map[string]any) {
			stackSet(r, false, "main_rules", 0, "parameters", "require_code_owner_review")
		}, nil, 3, []string{"main's rules do not require a code owner's review (require_code_owner_review, ruleset 28951581)"}},
		{"rules that name required reviewers", func(r map[string]any) {
			stackSet(r, []any{map[string]any{"minimum_approvals": 1, "file_patterns": []any{"*"}, "reviewer": map[string]any{"id": 3351051, "type": "Team"}}}, "main_rules", 0, "parameters", "required_reviewers")
		}, nil, 3, []string{"required_reviewers"}},
		{"rules that pin another check to App 5341240", func(r map[string]any) {
			checks := stackValue(r, "main_rules", 1, "parameters", "required_status_checks").([]any)
			stackSet(r, append(checks, map[string]any{"context": "Legion verification", "integration_id": 5341240}), "main_rules", 1, "parameters", "required_status_checks")
		}, nil, 3, []string{"Legion verification from App 5341240"}},
		{"x4: the plain pull request's approval submitted after its merge", func(r map[string]any) { stackSet(r, "2026-12-18T03:51:30Z", "group", "reviews", 0, "submitted_at") }, nil, 1, []string{"plain pull request #43 merged with no approval from legion-implementer[bot] at its merged head bae2f672250cab3933c6832ad03a6b5a16989696 by its merge call at 2026-12-18T03:50:52Z", "submitted 2026-12-18T03:51:30Z"}},
		{"a layer's approval submitted after the group's call", func(r map[string]any) { stackSet(r, "2026-12-18T03:51:03Z", "group", "reviews", 2, "submitted_at") }, nil, 1, []string{"layer #45 merged with no approval from legion-implementer[bot] at its merged head 7b1943c28b86fc1880afacebd1ba6191af4312b6 by its merge call at 2026-12-18T03:51:02Z"}},
		{"a layer's approval later in the same second as the group's call", func(r map[string]any) {
			stackSet(r, "2026-12-18T03:51:02.900Z", "group", "reviews", 2, "submitted_at")
		}, nil, 0, nil},
		{"a negative approval submitted after its call", func(r map[string]any) {
			stackSet(r, "2026-12-18T03:43:45Z", "negatives", 0, "reviews", 1, "submitted_at")
		}, nil, 3, []string{"no-merge-method did not test what it names", "the top layer #38 has no approval from legion-implementer[bot] at its tested head 1a0fef43"}},
		{"x5: lower-layer-unchecked's post after its call", func(r map[string]any) { stackSet(r, "2026-12-18T03:49:30Z", "negatives", 1, "posts", 0, "posted_at") }, nil, 3, []string{"lower-layer-unchecked did not test what it names", "was posted at 2026-12-18T03:49:30Z, not before its merge call"}},
		{"a negative post after a read of another main", func(r map[string]any) {
			stackSet(r, "36d9d9361030030e44bef9eb82df33f38e53a1f7", "negatives", 0, "main_reads", 1, "sha")
		}, nil, 3, []string{"no-merge-method did not test what it names", "followed a read of main at 36d9d9361030030e44bef9eb82df33f38e53a1f7, not 07747f89ebc5f206bf567e9b61119bfc70b0cab2"}},
		{"a negative case with no read of main", func(r map[string]any) { stackSet(r, []any{}, "negatives", 2, "main_reads") }, nil, 3, []string{"moved-head did not test what it names", "no read of main before"}},
		{"x6: writes to group pull requests and the group's stack outside the route", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "writes").([]any),
				map[string]any{"method": "PATCH", "path": "/repos/cybermonklabs/merge-queue-spike/pulls/44", "at": "2026-12-18T03:51:02.500Z", "http_status": 200},
				map[string]any{"method": "DELETE", "path": "/repos/cybermonklabs/merge-queue-spike/stacks/46", "at": "2026-12-18T03:51:02.600Z", "http_status": 204},
				map[string]any{"method": "PUT", "path": "/repos/cybermonklabs/merge-queue-spike/pulls/43/merge-async", "at": "2026-12-18T03:50:57Z", "http_status": 200},
			), "writes")
		}, nil, 1, []string{"PATCH /repos/cybermonklabs/merge-queue-spike/pulls/44", "DELETE /repos/cybermonklabs/merge-queue-spike/stacks/46", "PUT /repos/cybermonklabs/merge-queue-spike/pulls/43/merge-async"}},
		{"a second plain merge call", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "writes").([]any),
				map[string]any{"method": "PUT", "path": "/repos/cybermonklabs/merge-queue-spike/pulls/43/merge", "at": "2026-12-18T03:50:57Z", "http_status": 405},
			), "writes")
		}, nil, 1, []string{"the record holds 2 merge calls on the plain pull request #43, not 1"}},
		{"a dismissal of a layer's approval", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "writes").([]any),
				map[string]any{"method": "PUT", "path": "/repos/cybermonklabs/merge-queue-spike/pulls/44/reviews/6100000002/dismissals", "at": "2026-12-18T03:50:59Z", "http_status": 200},
			), "writes")
		}, nil, 1, []string{"PUT /repos/cybermonklabs/merge-queue-spike/pulls/44/reviews/6100000002/dismissals"}},
		{"a write to a layer through the issues API", func(r map[string]any) {
			stackSet(r, append(stackValue(r, "writes").([]any),
				map[string]any{"method": "PATCH", "path": "/repos/cybermonklabs/merge-queue-spike/issues/45", "at": "2026-12-18T03:50:59Z", "http_status": 200},
			), "writes")
		}, nil, 1, []string{"PATCH /repos/cybermonklabs/merge-queue-spike/issues/45"}},
		{"a fault no run plants", func(r map[string]any) {
			stackSet(r, "early-merge", "fault")
			stackSet(r, []any{}, "negatives")
		}, nil, 3, []string{"the record names fault early-merge, which no run plants"}},
		{"a fault run that opened negative cases", func(r map[string]any) {
			stackSet(r, "wrong-staging", "fault")
			stackSet(r, "merge-bot-stack-0123456789abcdef/group/staging-only.txt", "group", "staging_only")
		}, nil, 3, []string{"the fault run wrong-staging holds 3 negative cases; a fault run opens none"}},
		{"no-merge-method not planted", func(r map[string]any) {
			stackSet(r, "no-merge-method", "fault")
			stackSet(r, []any{}, "negatives")
		}, nil, 3, []string{`the record names fault no-merge-method, but the group's merge-async asked merge_method "squash"`}},
		{"lower-unposted not planted", func(r map[string]any) {
			stackSet(r, "lower-unposted", "fault")
			stackSet(r, []any{}, "negatives")
		}, nil, 3, []string{"the record names fault lower-unposted, but layer #44's head 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec has a merge-bot post"}},
		{"moved-layer not planted", func(r map[string]any) {
			stackSet(r, "moved-layer", "fault")
			stackSet(r, []any{}, "negatives")
		}, nil, 3, []string{"the record names fault moved-layer, but holds no moved head of layer #45 that GitHub answered before the group's merge-async"}},
		{"wrong-staging not planted", func(r map[string]any) {
			stackSet(r, "wrong-staging", "fault")
			stackSet(r, []any{}, "negatives")
		}, nil, 3, []string{"the record names fault wrong-staging, but the staging holds no file of its own"}},
		{"lower-unposted planted", func(r map[string]any) {
			stackSet(r, "lower-unposted", "fault")
			stackSet(r, []any{}, "negatives")
			stackDrop(r, 1, "group", "posts")
		}, nil, 1, []string{"lower-unposted: the group's merge call came with no merge-bot on layer #44's head 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec"}},
		{"no-merge-method planted", func(r map[string]any) {
			stackSet(r, "no-merge-method", "fault")
			stackSet(r, []any{}, "negatives")
			stackSet(r, "", "group", "merge_async", "merge_method")
		}, nil, 1, []string{`the group's merge-async asked merge_method ""`}},
		{"moved-layer planted", plantMovedLayer, nil, 1, []string{"the group's merge request reads failed (" + headModified}},
		{"moved-layer with no approval of the moved head", func(r map[string]any) {
			plantMovedLayer(r)
			reviews := stackValue(r, "group", "reviews").([]any)
			stackSet(r, reviews[:len(reviews)-1], "group", "reviews")
		}, nil, 3, []string{"the record names fault moved-layer, but layer #45 has no approval from legion-implementer[bot] at its moved head moved-head-of-45 by the group's call at 2026-12-18T03:51:02Z"}},
		{"moved-layer with no merge-bot on the moved head", func(r map[string]any) {
			plantMovedLayer(r)
			posts := stackValue(r, "group", "posts").([]any)
			stackSet(r, posts[:len(posts)-1], "group", "posts")
		}, nil, 3, []string{"the record names fault moved-layer, but no merge-bot post on layer #45's head moved-head-of-45"}},
		{"moved-layer with no read of the moved head's checks", func(r map[string]any) {
			plantMovedLayer(r)
			stackSet(r, []any{}, "group", "required_reads")
		}, nil, 3, []string{"the record names fault moved-layer, but no read of layer #45's moved head moved-head-of-45 by the group's call at 2026-12-18T03:51:02Z shows ci from App 15368 passed"}},
		{"moved-layer whose moved head's window check failed", func(r map[string]any) {
			plantMovedLayer(r)
			stackSet(r, "failure", "group", "required_reads", 0, "runs", 1, "conclusion")
		}, nil, 3, []string{"the record names fault moved-layer, but the last read of layer #45's moved head moved-head-of-45 by the group's call at 2026-12-18T03:51:02Z does not show merge-window from App 5341305 passed"}},
		{"moved-layer refused for a required check as well as the pin", func(r map[string]any) {
			plantMovedLayer(r)
			stackSet(r, headModified+` Required status check "ci" is expected.`, "group", "merge_async", "result_message")
		}, nil, 3, []string{"the record names fault moved-layer, but GitHub refused the group's call for another reason than the pin: " + headModified}},
		{"wrong-staging planted", func(r map[string]any) {
			stackSet(r, "wrong-staging", "fault")
			stackSet(r, []any{}, "negatives")
			stackSet(r, "merge-bot-stack-0123456789abcdef/group/staging-only.txt", "group", "staging_only")
			stackSet(r, "1111111111111111111111111111111111111111", "group", "staging", "tree")
		}, nil, 1, []string{"not the staging tree 1111111111111111111111111111111111111111"}},
		{"no-merge-method with no read of ci and the window's check", func(r map[string]any) {
			delete(stackValue(r, "negatives", 0).(map[string]any), "required_reads")
		}, nil, 3, []string{"no-merge-method did not test what it names", "no read of the lower layer #37's head 25e034ca814a0f9f84d72d70508ef23b580f3e33 by its call at 2026-12-18T03:43:44Z shows ci from App 15368 passed"}},
		{"lower-layer-unchecked whose window's check failed on its lower layer", func(r map[string]any) {
			stackSet(r, "failure", "negatives", 1, "required_reads", 0, "runs", 1, "conclusion")
		}, nil, 3, []string{"lower-layer-unchecked did not test what it names", "the last read of the lower layer #47's head 7fed8b6ea2479290fb43ad90b8d1e425b39bfdec by its call at 2026-12-18T03:49:24Z does not show merge-window from App 5341305 passed"}},
		{"moved-head whose read is of its tested head, not its moved head", func(r map[string]any) {
			const tested = "87d286cd5aed59fbfb922922e1625f04cf186743"
			stackSet(r, tested, "negatives", 2, "required_reads", 1, "head")
			for i := range 2 {
				stackSet(r, tested, "negatives", 2, "required_reads", 1, "runs", i, "head_sha")
			}
		}, nil, 3, []string{"moved-head did not test what it names", "no read of the top layer #41's head moved-head-of-41"}},
		{"a negative read after its call", func(r map[string]any) {
			stackSet(r, "2026-12-18T03:43:45.000Z", "negatives", 0, "required_reads", 1, "at")
		}, nil, 3, []string{"no-merge-method did not test what it names", "no read of the top layer #38's head 1a0fef4375e5e72acb4845bb799ed6c5853e2605 by its call at 2026-12-18T03:43:44Z shows ci from App 15368 passed"}},
		{"a negative read whose window's check came from the merge-bot's App", func(r map[string]any) {
			stackSet(r, map[string]any{"id": 5341240}, "negatives", 0, "required_reads", 0, "runs", 1, "app")
		}, nil, 3, []string{"no-merge-method did not test what it names", "the last read of the lower layer #37's head 25e034ca814a0f9f84d72d70508ef23b580f3e33 by its call at 2026-12-18T03:43:44Z does not show merge-window from App 5341305 passed"}},
		{"a negative read with a newer failing run of ci", func(r map[string]any) {
			runs := stackValue(r, "negatives", 0, "required_reads", 0, "runs").([]any)
			failed := map[string]any{"id": 8100009999, "name": "ci", "status": "completed", "conclusion": "failure", "head_sha": "25e034ca814a0f9f84d72d70508ef23b580f3e33", "app": map[string]any{"id": 15368}}
			stackSet(r, append(runs, failed), "negatives", 0, "required_reads", 0, "runs")
		}, nil, 3, []string{"no-merge-method did not test what it names", "the last read of the lower layer #37's head 25e034ca814a0f9f84d72d70508ef23b580f3e33 by its call at 2026-12-18T03:43:44Z does not show ci from App 15368 passed"}},
		{"a negative read with an older failing run of ci", func(r map[string]any) {
			runs := stackValue(r, "negatives", 0, "required_reads", 0, "runs").([]any)
			failed := map[string]any{"id": 8100000001, "name": "ci", "status": "completed", "conclusion": "failure", "head_sha": "25e034ca814a0f9f84d72d70508ef23b580f3e33", "app": map[string]any{"id": 15368}}
			stackSet(r, append(runs, failed), "negatives", 0, "required_reads", 0, "runs")
		}, nil, 0, []string{"no-merge-method: GitHub refused it: " + mergeCommitRefusal}},
		{"a negative read of ci still running, with the conclusion of a finished run", func(r map[string]any) {
			stackSet(r, "in_progress", "negatives", 1, "required_reads", 1, "runs", 0, "status")
		}, nil, 3, []string{"lower-layer-unchecked did not test what it names", "the last read of the top layer #48's head 7b1943c28b86fc1880afacebd1ba6191af4312b6 by its call at 2026-12-18T03:49:24Z does not show ci from App 15368 passed"}},
		{"a negative read of ci with no status", func(r map[string]any) {
			delete(stackValue(r, "negatives", 1, "required_reads", 1, "runs", 0).(map[string]any), "status")
		}, nil, 3, []string{"lower-layer-unchecked did not test what it names", "the last read of the top layer #48's head 7b1943c28b86fc1880afacebd1ba6191af4312b6 by its call at 2026-12-18T03:49:24Z does not show ci from App 15368 passed"}},
		{"a negative read of a ci run with no id", func(r map[string]any) {
			stackSet(r, 0, "negatives", 1, "required_reads", 1, "runs", 0, "id")
		}, nil, 3, []string{"lower-layer-unchecked did not test what it names", "the last read of the top layer #48's head 7b1943c28b86fc1880afacebd1ba6191af4312b6 by its call at 2026-12-18T03:49:24Z does not show ci from App 15368 passed"}},
		{"a negative read of ci neutral", func(r map[string]any) {
			stackSet(r, "neutral", "negatives", 0, "required_reads", 0, "runs", 0, "conclusion")
		}, nil, 0, []string{"no-merge-method: GitHub refused it: " + mergeCommitRefusal}},
		{"a negative read of the window's check skipped", func(r map[string]any) {
			stackSet(r, "skipped", "negatives", 0, "required_reads", 0, "runs", 1, "conclusion")
		}, nil, 0, []string{"no-merge-method: GitHub refused it: " + mergeCommitRefusal}},
		{"a later read before the call that shows ci failed", func(r map[string]any) {
			reads := stackValue(r, "negatives", 0, "required_reads").([]any)
			later := map[string]any{"head": "25e034ca814a0f9f84d72d70508ef23b580f3e33", "at": "2026-12-18T03:43:44.800Z", "check_suites": 2, "runs": []any{
				map[string]any{"id": 8100009998, "name": "ci", "status": "completed", "conclusion": "failure", "head_sha": "25e034ca814a0f9f84d72d70508ef23b580f3e33", "app": map[string]any{"id": 15368}},
				map[string]any{"id": 8100000134, "name": "merge-window", "status": "completed", "conclusion": "success", "head_sha": "25e034ca814a0f9f84d72d70508ef23b580f3e33", "app": map[string]any{"id": 5341305}},
			}}
			stackSet(r, append(reads, later), "negatives", 0, "required_reads")
		}, nil, 3, []string{"no-merge-method did not test what it names", "the last read of the lower layer #37's head 25e034ca814a0f9f84d72d70508ef23b580f3e33 by its call at 2026-12-18T03:43:44Z does not show ci from App 15368 passed"}},
		{"ci and the window's check passed in two reads of a head, never in one", func(r map[string]any) {
			reads := stackValue(r, "negatives", 0, "required_reads").([]any)
			lower := reads[0].(map[string]any)
			runs := lower["runs"].([]any)
			ciOnly := map[string]any{"head": lower["head"], "at": "2026-12-18T03:43:44.400Z", "check_suites": 2, "runs": []any{runs[0]}}
			windowOnly := map[string]any{"head": lower["head"], "at": "2026-12-18T03:43:44.500Z", "check_suites": 2, "runs": []any{runs[1]}}
			stackSet(r, append([]any{ciOnly, windowOnly}, reads[1:]...), "negatives", 0, "required_reads")
		}, nil, 3, []string{"no-merge-method did not test what it names", "the last read of the lower layer #37's head 25e034ca814a0f9f84d72d70508ef23b580f3e33 by its call at 2026-12-18T03:43:44Z does not show ci from App 15368 passed"}},
		{"lower-layer-unchecked refused for merge-bot inside GitHub's rule violations", func(r map[string]any) {
			stackSet(r, "Repository rule violations found\n\n"+probeRefusal+"\n\n", "negatives", 1, "merge_async", "result_message")
		}, nil, 0, []string{"lower-layer-unchecked: GitHub refused it: Repository rule violations found"}},
		{"lower-layer-unchecked refused for merge-bot and merge-window", func(r map[string]any) {
			stackSet(r, "Repository rule violations found\n\n"+probeRefusal+"\n\nRequired status check \"merge-window\" is expected.\n\n", "negatives", 1, "merge_async", "result_message")
		}, nil, 3, []string{"lower-layer-unchecked: GitHub refused it for another reason than its missing merge-bot"}},
		{"no-merge-method refused for an approval", func(r map[string]any) {
			stackSet(r, approvalRefusal, "negatives", 0, "merge_async", "result_message")
		}, nil, 3, []string{"no-merge-method: GitHub refused it for another reason than the missing merge method: " + approvalRefusal}},
		{"no-merge-method refused for merge commits and an approval", func(r map[string]any) {
			stackSet(r, "Repository rule violations found\n\n"+mergeCommitRefusal+"\n\n"+approvalRefusal+"\n\n", "negatives", 0, "merge_async", "result_message")
		}, nil, 3, []string{"no-merge-method: GitHub refused it for another reason than the missing merge method"}},
		{"moved-head refused for the pin and a required ci", func(r map[string]any) {
			stackSet(r, headModified+` Required status check "ci" is expected.`, "negatives", 2, "merge_async", "result_message")
		}, nil, 3, []string{"moved-head: GitHub refused it for another reason than the pin: " + headModified}},
		{"main's protection answered Branch not protected with required status checks", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 404, "message": "Branch not protected", "required_status_checks": map[string]any{"contexts": []any{"ci"}, "checks": []any{}}}, "main_protection")
		}, nil, 3, []string{`main's classic branch protection answered HTTP 404 "Branch not protected" and also holds required status checks`}},
		{"main's protection answered Branch not protected and enabled", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 404, "message": "Branch not protected", "enabled": true}, "main_protection")
		}, nil, 3, []string{`main's classic branch protection answered HTTP 404 "Branch not protected" and also reads enabled`}},
		{"main's protection answered 200 with a message", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200, "message": "Moved Permanently"}, "main_protection")
		}, nil, 3, []string{`main's classic branch protection answered HTTP 200 with the message "Moved Permanently"`}},
		{"main's protection with an empty required_status_checks", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200, "required_status_checks": map[string]any{}}, "main_protection")
		}, nil, 3, []string{"main's classic branch protection reads required_status_checks with no contexts and no checks list"}},
		{"main's protection with empty status-check lists", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200, "required_status_checks": map[string]any{"contexts": []any{}, "checks": []any{}}}, "main_protection")
		}, nil, 0, nil},
		{"main's protection that omits required_status_checks, with no read of them", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200}, "main_protection")
		}, nil, 3, []string{"main's classic branch protection omits required_status_checks, and the record holds no read of main's required status checks"}},
		{"main's protection that omits required_status_checks, whose read finds them not enabled", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200}, "main_protection")
			stackSet(r, map[string]any{"http_status": 404, "message": "Required status checks not enabled"}, "main_status_checks")
		}, nil, 0, nil},
		{"main's protection that omits required_status_checks, whose read requires ci", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200}, "main_protection")
			stackSet(r, map[string]any{"http_status": 200, "contexts": []any{"ci"}, "checks": []any{map[string]any{"context": "ci", "app_id": 15368}}}, "main_status_checks")
		}, nil, 3, []string{"main's classic branch protection requires status checks ci"}},
		{"main's protection that omits required_status_checks, whose read holds no list", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200}, "main_protection")
			stackSet(r, map[string]any{"http_status": 200}, "main_status_checks")
		}, nil, 3, []string{"main's required status checks answer HTTP 200 with no contexts and no checks list"}},
		{"main's protection that omits required_status_checks, whose read is refused", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200}, "main_protection")
			stackSet(r, map[string]any{"http_status": 403, "message": "Resource not accessible by integration"}, "main_status_checks")
		}, nil, 3, []string{`main's required status checks are unreadable: HTTP 403 "Resource not accessible by integration"`}},
		{"a negative read with no check-suite count", func(r map[string]any) {
			delete(stackValue(r, "negatives", 0, "required_reads", 0).(map[string]any), "check_suites")
		}, nil, 3, []string{"no-merge-method did not test what it names", "the last read of the lower layer #37's head 25e034ca814a0f9f84d72d70508ef23b580f3e33 by its call at 2026-12-18T03:43:44Z records no check-suite count, so it cannot show that the list of check runs is complete"}},
		{"a negative read of a head with 1,001 check suites", func(r map[string]any) {
			stackSet(r, 1001, "negatives", 1, "required_reads", 1, "check_suites")
		}, nil, 3, []string{"lower-layer-unchecked did not test what it names", "the last read of the top layer #48's head 7b1943c28b86fc1880afacebd1ba6191af4312b6 by its call at 2026-12-18T03:49:24Z counts 1001 check suites, and GitHub lists check runs from at most 1,000 of them, so the read may miss the newest run"}},
		{"a negative read of a head with 1,000 check suites", func(r map[string]any) {
			stackSet(r, 1000, "negatives", 1, "required_reads", 1, "check_suites")
		}, nil, 0, []string{"lower-layer-unchecked: GitHub refused it: " + probeRefusal}},
		{"a lower-layer refusal that also names a check outside the profile", func(r map[string]any) {
			stackSet(r, probeRefusal+` Required status check "security-scan" is expected.`, "negatives", 1, "merge_async", "result_message")
		}, nil, 3, []string{"lower-layer-unchecked: GitHub refused it for another reason than its missing merge-bot"}},
		{"a lower-layer refusal that also gives a reason the checker does not know", func(r map[string]any) {
			stackSet(r, probeRefusal+" Commits must have verified signatures.", "negatives", 1, "merge_async", "result_message")
		}, nil, 3, []string{"lower-layer-unchecked: GitHub refused it for another reason than its missing merge-bot"}},
		{"a negative read with no time", func(r map[string]any) {
			delete(stackValue(r, "negatives", 0, "required_reads", 0).(map[string]any), "at")
		}, nil, 3, []string{"no-merge-method did not test what it names", "no read of the lower layer #37's head 25e034ca814a0f9f84d72d70508ef23b580f3e33 by its call at 2026-12-18T03:43:44Z shows ci from App 15368 passed"}},
		{"a second required_status_checks rule that lists no check", func(r map[string]any) {
			rule := map[string]any{"type": "required_status_checks", "ruleset_id": 28951581, "parameters": map[string]any{"strict_required_status_checks_policy": false}}
			stackSet(r, append(stackValue(r, "main_rules").([]any), rule), "main_rules")
		}, nil, 3, []string{"main's rules hold a required_status_checks rule that lists no check (ruleset 28951581)"}},
		{"main's status-check read answered not enabled and also lists ci", func(r map[string]any) {
			stackSet(r, map[string]any{"http_status": 200}, "main_protection")
			stackSet(r, map[string]any{"http_status": 404, "message": "Required status checks not enabled", "contexts": []any{"ci"}, "checks": []any{}}, "main_status_checks")
		}, nil, 3, []string{`main's required status checks answered HTTP 404 "Required status checks not enabled" and also list checks`}},
		{"moved-layer whose group GitHub merged", func(r map[string]any) {
			plantMovedLayer(r)
			stackSetAll(r, map[string]any{"result": "merged", "result_message": "Pull request was merged.", "result_sha": "25744f9f3c5702891382df918db0bc042b8c6249"}, "group", "merge_async")
		}, nil, 3, []string{"the record names fault moved-layer, but GitHub did not refuse the group's call for the pin: the call answered HTTP 202, and the request reads merged"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, "github-stack", "pass")
			tc.change(r)
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "changed.json")
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			flags := tc.flags
			if flags == nil {
				flags = stackReplayFlags
			}
			checkStackReplay(t, path, flags, tc.code, tc.names...)
		})
	}
}

// plantMovedLayer turns pass.json into a moved-layer fault run: the top layer #45 moved after its
// test, the reviewer approved the moved head, a read showed ci and merge-window passed there, and
// merge-bot passed there before the group's call at the tested head, which GitHub refused for the
// pin.
func plantMovedLayer(r map[string]any) {
	const moved = "moved-head-of-45"
	stackSet(r, "moved-layer", "fault")
	stackSet(r, []any{}, "negatives")
	stackSet(r, moved, "group", "moved_head")
	stackSet(r, map[string]any{"at": "2026-12-18T03:51:01.900Z", "sha": moved}, "group", "moved_head_read")
	review := map[string]any{"number": 45, "id": 6100000009, "login": standBot, "state": "APPROVED", "commit_id": moved, "submitted_at": "2026-12-18T03:51:01.950Z"}
	stackSet(r, append(stackValue(r, "group", "reviews").([]any), review), "group", "reviews")
	run := func(id int64, name string, app int64) map[string]any {
		return map[string]any{"id": id, "name": name, "status": "completed", "conclusion": "success", "completed_at": "2026-12-18T03:51:01Z", "head_sha": moved, "app": map[string]any{"id": app}}
	}
	read := map[string]any{"head": moved, "at": "2026-12-18T03:51:01.960Z", "check_suites": 2, "runs": []any{run(8100000901, "ci", 15368), run(8100000902, "merge-window", 5341305)}}
	stackSet(r, []any{read}, "group", "required_reads")
	post := map[string]any{"number": 45, "posted_at": "2026-12-18T03:51:02.000Z", "check": map[string]any{"id": 154885755399, "name": "merge-bot", "status": "completed", "conclusion": "success", "completed_at": "2026-12-18T03:51:02Z", "head_sha": moved, "app": map[string]any{"id": 5341240}}}
	stackSet(r, append(stackValue(r, "group", "posts").([]any), post), "group", "posts")
	stackSetAll(r, map[string]any{"result": "failed", "result_message": headModified, "result_sha": ""}, "group", "merge_async")
}

// If this test fails because it is brittle, delete it.
func TestGithubStackRecordedInputCanBeRecordedAgain(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), append([]string{"github-stack", "--from-file", "testdata/github-stack/pass.json", "--record", path}, stackReplayFlags...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit=%d: %s", code, &stderr)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"main_rules"`, `"allowed_merge_methods"`, `"ruleset_bypass"`, `"current_user_can_bypass": "never"`, `"app"`, `"group"`, `"author"`, `"staging"`, `"stack_open"`, `"negatives"`, `"failure_posts"`, `"reviews"`, `"moved_head_read"`, `"required_reads"`, `"writes"`} {
		if !bytes.Contains(b, []byte(key)) {
			t.Errorf("recording lacks %s", key)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), append([]string{"github-stack", "--from-file", path}, stackReplayFlags...), &stdout, &stderr); code != 0 {
		t.Fatalf("replay of the recording: exit=%d: %s", code, &stderr)
	}
}

// --layers runs from 2 through 30: a stack has two layers or more, and the merge window walks at most
// 30. A live run plants one fault at most, and a replay takes none, since its record names its own.
func TestGithubStackRefusesBadFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--repo", "acme/spike", "--layers", "1"}, "--layers must be from 2 through 30"},
		{[]string{"--repo", "acme/spike", "--layers", "31"}, "--layers must be from 2 through 30"},
		{[]string{"--repo", "acme/spike", "--no-merge-method", "--wrong-staging"}, "plants one fault at most"},
		{[]string{"--from-file", "testdata/github-stack/pass.json", "--layers", "2", "--moved-layer"}, "a fault applies to a live run, not to --from-file"},
		{[]string{"--repo", "acme/spike", "--profile", "legion"}, `github-stack has one profile, cutover, not "legion"`},
		{[]string{"--from-file", "testdata/github-stack/pass.json", "--layers", "2", "--profile", "queue"}, `github-stack has one profile, cutover, not "queue"`},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), append([]string{"github-stack"}, tc.args...), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit=%d, want 2 naming %q: %s%s", code, tc.want, &stdout, &stderr)
			}
		})
	}
}

// A live run names the App of each check main requires beside the bot's own: ci's App and the
// window's App, and the window's check by a name of its own. A target without them is refused
// before the run reads anything.
func TestGithubStackLiveRefusesAnIncompleteTarget(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer server.Close()
	target := func(flags ...string) []string {
		return append([]string{"--merge-bot-app-id", "5341240", "--main-ref", "main", "--production-repo", "cybermonklabs/legion"}, flags...)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{target("--merge-bot-check", "merge-bot", "--window-app-id", "5341305"), "--ci-app-id must be a positive GitHub App ID"},
		{target("--merge-bot-check", "merge-bot", "--ci-app-id", "-1", "--window-app-id", "5341305"), "--ci-app-id must be a positive GitHub App ID"},
		{target("--merge-bot-check", "merge-bot", "--ci-app-id", "15368"), "--window-app-id must be a positive GitHub App ID"},
		{target("--merge-bot-check", "merge-bot", "--ci-app-id", "15368", "--window-app-id", "5341305", "--window-check", ""), "--window-check must name the window's check"},
		{target("--merge-bot-check", "merge-bot", "--ci-app-id", "15368", "--window-app-id", "5341305", "--window-check", "merge-bot"), "--window-check names merge-bot, the check --merge-bot-check names, not the window's"},
		{target("--merge-bot-check", "merge-bot", "--ci-app-id", "15368", "--window-app-id", "5341305", "--window-check", "ci"), "--window-check and --ci-check both name ci: the window's check and ci are two checks"},
		{target("--merge-bot-check", "ci", "--ci-app-id", "15368", "--window-app-id", "5341305"), "--merge-bot-check and --ci-check both name ci: the bot's check and ci are two checks"},
		{target("--merge-bot-check", "merge-bot", "--ci-app-id", "15368", "--window-app-id", "5341305", "--ci-check", ""), "--ci-check must name the check ci"},
		{target("--merge-bot-check", "stack gate", "--ci-app-id", "15368", "--window-app-id", "5341305", "--ci-check", "merge-bot"), "--ci-check names merge-bot, a check of Dispatch's own, not ci"},
		{target("--merge-bot-check", "merge-bot", "--ci-app-id", "15368", "--window-app-id", "5341305", "--ci-check", "merge-window"), "--window-check and --ci-check both name merge-window: the window's check and ci are two checks"},
		{target("--merge-bot-check", "stack gate", "--ci-app-id", "15368", "--window-app-id", "5341305", "--ci-check", "stack gate"), "--merge-bot-check and --ci-check both name stack gate: the bot's check and ci are two checks"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), append([]string{"github-stack", "--repo", "acme/spike", "--github-api", server.URL}, tc.args...), &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("args %v: exit %d, want 2 naming %q: %s%s", tc.args, code, tc.want, &stdout, &stderr)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the refused runs sent %d requests", n)
	}
}

// If this test fails because it is brittle, delete it.
func TestGithubStackHelpNamesTheCheckFlags(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"github-stack", "--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit = %d: %s%s", code, &stdout, &stderr)
	}
	help := stdout.String() + stderr.String()
	for _, want := range []string{
		"-ci-app-id int", "-ci-check string", `(default "ci")`, "-window-app-id int", "-window-check string", `(default "merge-window")`, "-merge-bot-app-id int", "-merge-bot-check string",
		"ci is the check --ci-check names, ci by default.",
		"the required checks of the profile cutover: ci from --ci-app-id, the configured check from the configured App and the window's check from --window-app-id, and no other check",
		"The run posts only the configured check.",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("github-stack help does not name %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "the configured check from the configured App alone") {
		t.Errorf("github-stack help still says the configured check is the only required check:\n%s", help)
	}
}
