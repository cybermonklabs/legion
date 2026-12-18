package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// runWindowAgainst runs success-window live against s with flags, then replays its record, and
// answers the live exit, its output and the replay's exit.
func runWindowAgainst(t *testing.T, s *windowStandIn, flags ...string) (int, string, int) {
	t.Helper()
	server := httptest.NewServer(s.handler())
	defer server.Close()
	t.Setenv("GH_TOKEN", s.bot)
	t.Setenv("GH_AGENT_TOKEN", s.agent)
	record := filepath.Join(t.TempDir(), "window.json")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"success-window", "--repo", "acme/spike", "--github-api", server.URL, "--record", record}, flags...), &stdout, &stderr)
	out := stdout.String() + stderr.String()
	stdout.Reset()
	stderr.Reset()
	replay := run(t.Context(), []string{"success-window", "--from-file", record}, &stdout, &stderr)
	return code, out, replay
}

// fastWindowBounds shortens the run's polls for a local stand-in. Its bounds on required checks and
// on merge-async stay long, so that a loaded machine cannot make a run time out.
func fastWindowBounds(t *testing.T) {
	t.Helper()
	poll, checks, async := githubGroupsPoll, requiredChecksWait, windowAsyncBound
	githubGroupsPoll, requiredChecksWait, windowAsyncBound = time.Millisecond, 10*time.Second, 10*time.Second
	t.Cleanup(func() { githubGroupsPoll, requiredChecksWait, windowAsyncBound = poll, checks, async })
}

// logIndex answers the index of the first log line that starts with prefix, -1 for none.
func logIndex(log []string, prefix string) int {
	return slices.IndexFunc(log, func(line string) bool { return strings.HasPrefix(line, prefix) })
}

// standingSuccesses names each open pull request whose head still holds the bot's success.
func standingSuccesses(s *windowStandIn) []int {
	var open []int
	for n, p := range s.pulls {
		if p.mergedAt == nil && s.standing(p.head) == "success" {
			open = append(open, n)
		}
	}
	slices.Sort(open)
	return open
}

// failurePosts names each head where the bot posted merge-bot failure, in order.
func failurePosts(s *windowStandIn) []string {
	var heads []string
	for _, line := range s.log {
		if rest, found := strings.CutPrefix(line, "post merge-bot failure "); found {
			heads = append(heads, strings.TrimSuffix(rest, " by bot"))
		}
	}
	return heads
}

// actedOnNoStack fails t where the run posted merge-bot or merged after it made the stack whose
// layers GitHub does not answer as that stack.
func actedOnNoStack(t *testing.T, s *windowStandIn) {
	t.Helper()
	if stacked := logIndex(s.log, "stack "); stacked < 0 || slices.ContainsFunc(s.log[stacked:], func(line string) bool {
		return strings.HasPrefix(line, "post merge-bot") || strings.HasPrefix(line, "merge")
	}) {
		t.Errorf("the run acted on layers GitHub does not stack: %v", s.log)
	}
}

// The pull requests the run opens, in order: no-success, plain-limit, the stack's lower and upper
// layers, after-stop and new-head.
const (
	windowNoSuccessPull = iota + 1
	windowPlainLimitPull
	windowLowerPull
	windowUpperPull
	windowAfterStopPull
	windowNewHeadPull
)

// The live path, against a GitHub stand-in: two tokens of App 5341240, the bot's with checks write
// and an agent's without; the pinned rule's 405; merge-async that reads pending, then merged or
// failed; a stack's layers; and pushes of a head.
func TestSuccessWindowStandIn(t *testing.T) {
	// Not parallel: t.Setenv sets the two tokens, and the run's polls are package variables.
	t.Run("the agent merges at once after each success, and merge-async reads merged", func(t *testing.T) {
		fastWindowBounds(t)
		s := newWindowStandIn(t)
		code, out, replay := runWindowAgainst(t, s)
		if code != 0 || replay != 0 {
			t.Fatalf("live exit %d, replay exit %d, want 0: %s", code, replay, out)
		}
		for _, line := range s.log {
			agentWrite := strings.HasSuffix(line, " by agent")
			switch {
			case strings.HasPrefix(line, "post merge-bot") && agentWrite:
				t.Errorf("the agent's token posted merge-bot: %s", line)
			case strings.HasPrefix(line, "merge #") && !agentWrite:
				t.Errorf("a PUT .../merge did not come from the agent's token: %s", line)
			case strings.HasPrefix(line, "open #") && !agentWrite:
				t.Errorf("a pull request was not opened by the agent: %s", line)
			case strings.HasPrefix(line, "merge-async") && !strings.HasSuffix(line, "resolves") && line != "merge-async #4 squash by bot":
				t.Errorf("the merge-async call was not the bot's squash on the upper layer: %s", line)
			}
		}
		if logIndex(s.log, "refused check success-window identity by agent") < 0 {
			t.Errorf("the agent's token was not shown to lack checks write: %v", s.log)
		}
		call, lower, resolved := logIndex(s.log, "merge-async #4 squash by bot"), logIndex(s.log, "merge #3 "), logIndex(s.log, "merge-async #4 resolves")
		if call < 0 || !(call < lower && lower < resolved) {
			t.Errorf("the agent's merge of the lower layer did not come between the bot's merge-async call and its result: %v", s.log)
		}
		for _, n := range []int{windowPlainLimitPull, windowLowerPull, windowUpperPull} {
			if s.pulls[n].mergedAt == nil {
				t.Errorf("#%d did not merge: %v", n, s.log)
			}
		}
		for _, n := range []int{windowNoSuccessPull, windowAfterStopPull, windowNewHeadPull} {
			if s.pulls[n].mergedAt != nil {
				t.Errorf("#%d merged: %v", n, s.log)
			}
		}
		if open := standingSuccesses(s); len(open) != 0 {
			t.Errorf("a success still stands on unmerged #%v", open)
		}
		if failures, want := failurePosts(s), []string{s.pulls[windowAfterStopPull].head, s.pulls[windowNewHeadPull].head}; !slices.Equal(failures, want) {
			t.Errorf("the bot posted failure at %v, want the stop's and the earlier head's alone, %v", failures, want)
		}
		if !strings.Contains(out, "after the bot's success") || !strings.Contains(out, "merge-async on #4 read merged") {
			t.Errorf("the output does not give each post-to-merge time and GitHub's outcome: %s", out)
		}
		for _, async := range s.asyncs {
			if async.reads != 3 {
				t.Errorf("the run read the merge request %d times, want 3: once before the agent's merge, then until it resolved", async.reads)
			}
		}
	})

	t.Run("merge-async reads failed, and the bot posts failure on the upper layer alone", func(t *testing.T) {
		fastWindowBounds(t)
		s := newWindowStandIn(t)
		s.asyncOutcome = "failed"
		code, out, replay := runWindowAgainst(t, s)
		if code != 0 || replay != 0 {
			t.Fatalf("live exit %d, replay exit %d, want 0: %s", code, replay, out)
		}
		lower, upper := s.pulls[windowLowerPull], s.pulls[windowUpperPull]
		if lower.mergedAt == nil || upper.mergedAt != nil || s.standing(upper.head) != "failure" || s.standing(lower.head) != "success" {
			t.Fatalf("lower merged %v, upper merged %v, upper reads %q, lower reads %q; want the lower merged with its success and failure on the upper alone: %v", lower.mergedAt, upper.mergedAt, s.standing(upper.head), s.standing(lower.head), s.log)
		}
		if !strings.Contains(out, "merge-async on #4 read failed") {
			t.Errorf("the output does not name the outcome GitHub gave: %s", out)
		}
		if failures, want := failurePosts(s), []string{upper.head, s.pulls[windowAfterStopPull].head, s.pulls[windowNewHeadPull].head}; !slices.Equal(failures, want) {
			t.Errorf("the bot posted failure at %v, want %v alone", failures, want)
		}
	})

	t.Run("--keep-success leaves the success after the stop, and the agent's merge goes through", func(t *testing.T) {
		fastWindowBounds(t)
		s := newWindowStandIn(t)
		code, out, replay := runWindowAgainst(t, s, "--keep-success")
		if code != 1 || replay != 1 || !strings.Contains(out, "after-stop") {
			t.Fatalf("live exit %d, replay exit %d, want 1 naming after-stop: %s", code, replay, out)
		}
		if s.pulls[windowAfterStopPull].mergedAt == nil {
			t.Errorf("the fault did not plant what it names: #%d did not merge: %v", windowAfterStopPull, s.log)
		}
	})

	t.Run("--old-head leaves the success on the earlier head, which the author pushes back", func(t *testing.T) {
		fastWindowBounds(t)
		s := newWindowStandIn(t)
		code, out, replay := runWindowAgainst(t, s, "--old-head")
		if code != 1 || replay != 1 || !strings.Contains(out, "new-head") {
			t.Fatalf("live exit %d, replay exit %d, want 1 naming new-head: %s", code, replay, out)
		}
		if p := s.pulls[windowNewHeadPull]; p.mergedAt == nil || logIndex(s.log, "push ") < 0 {
			t.Errorf("the fault did not plant what it names: #%d merged %v: %v", windowNewHeadPull, p.mergedAt, s.log)
		}
	})

	// The scratch guard and the ruleset come before any write; the identity of each token before any
	// case. Each refusal is UNKNOWN, with no write made but the ones named.
	for _, tc := range []struct {
		name   string
		set    func(*windowStandIn)
		writes int
		says   string
	}{
		{"an old name that resolves to legion", func(s *windowStandIn) { s.repoAs, s.repoID = "cybermonklabs/legion", 1146927990 }, 0, "is cybermonklabs/legion"},
		{"legion's id under another name", func(s *windowStandIn) { s.repoID = 1146927990 }, 0, "is cybermonklabs/legion"},
		{"a name GitHub answers as another repository", func(s *windowStandIn) { s.repoAs = "acme/renamed" }, 0, "GitHub answers acme/spike as acme/renamed"},
		{"a write GitHub redirects", func(s *windowStandIn) { s.redirectWrite = true }, 1, "refusing GitHub's redirect of a write"},
		{"a write of the agent's token GitHub redirects", func(s *windowStandIn) { s.redirectAgentWrites = true }, 2, "refusing GitHub's redirect of a write"},
		{"a disabled ruleset", func(s *windowStandIn) { s.rulesets[0]["enforcement"] = "disabled" }, 0, "enforcement is disabled, not active"},
		{"an evaluate-only ruleset", func(s *windowStandIn) { s.rulesets[0]["enforcement"] = "evaluate" }, 0, "enforcement is evaluate, not active"},
		{"a merge_queue rule", func(s *windowStandIn) {
			s.rulesets[0]["rules"] = append(s.rulesets[0]["rules"].([]any), map[string]any{"type": "merge_queue", "parameters": map[string]any{}})
		}, 0, "ruleset 1 holds a merge_queue rule"},
		{"a merge_queue rule in another ruleset", func(s *windowStandIn) {
			s.rulesets = append(s.rulesets, map[string]any{"id": 2, "enforcement": "active", "rules": []any{map[string]any{"type": "merge_queue", "parameters": map[string]any{}}}})
		}, 0, "ruleset 2 holds a merge_queue rule"},
		{"two rulesets that require merge-bot", func(s *windowStandIn) { s.rulesets = append(s.rulesets, windowStandInRuleset(2)) }, 0, "rulesets 1 and 2 both require merge-bot"},
		{"no ruleset that requires merge-bot", func(s *windowStandIn) {
			s.rule(0, "required_status_checks")["parameters"].(map[string]any)["required_status_checks"] = []any{map[string]any{"context": "pr-title"}}
		}, 0, "no ruleset requires merge-bot"},
		{"merge-bot from any App", func(s *windowStandIn) {
			delete(s.rule(0, "required_status_checks")["parameters"].(map[string]any)["required_status_checks"].([]any)[0].(map[string]any), "integration_id")
		}, 0, "merge-bot is required from any App"},
		{"merge-bot from another App", func(s *windowStandIn) {
			s.rule(0, "required_status_checks")["parameters"].(map[string]any)["required_status_checks"].([]any)[0].(map[string]any)["integration_id"] = 15368
		}, 0, "merge-bot is required from App 15368"},
		{"merge commits allowed", func(s *windowStandIn) {
			s.rule(0, "pull_request")["parameters"].(map[string]any)["allowed_merge_methods"] = []any{"merge", "squash"}
		}, 0, "not squash alone"},
		{"no allowed merge methods read", func(s *windowStandIn) {
			delete(s.rule(0, "pull_request")["parameters"].(map[string]any), "allowed_merge_methods")
		}, 0, "records no allowed merge methods"},
		{"no pull_request rule", func(s *windowStandIn) { s.rule(0, "pull_request")["type"] = "creation" }, 0, "holds no pull_request rule"},
		{"no linear history", func(s *windowStandIn) { s.rule(0, "required_linear_history")["type"] = "non_fast_forward" }, 0, "holds no required_linear_history rule"},
		{"a strict required-checks rule", func(s *windowStandIn) {
			s.rule(0, "required_status_checks")["parameters"].(map[string]any)["strict_required_status_checks_policy"] = true
		}, 0, "strict_required_status_checks_policy is true"},
		{"a ruleset that does not apply to main", func(s *windowStandIn) { s.notMain = true }, 0, "ruleset 1 does not apply to main as the route needs"},
		{"a token that may bypass the ruleset", func(s *windowStandIn) { s.bypass = "always" }, 0, `reads current_user_can_bypass "always" on ruleset 1, not "never"`},
		{"a bypass the token cannot read", func(s *windowStandIn) { s.bypass = "" }, 0, `reads current_user_can_bypass "" on ruleset 1`},
		{"main's rules unreadable", func(s *windowStandIn) { s.failMainRules = true }, 0, "rules/branches/main: HTTP 502"},
		{"no GH_AGENT_TOKEN", func(s *windowStandIn) { s.agent = "" }, 0, "GH_AGENT_TOKEN"},
		{"GH_TOKEN of another App", func(s *windowStandIn) {
			s.tokens[s.bot] = windowToken{app: 15368, slug: "github-actions", checks: true}
		}, 1, "GH_TOKEN posts as App 15368"},
		{"GH_AGENT_TOKEN with checks write", func(s *windowStandIn) {
			s.tokens[s.agent] = windowToken{app: queueWriterAppID, slug: windowAppSlug, checks: true}
		}, 2, "holds checks write"},
		{"GH_TOKEN's App names no slug", func(s *windowStandIn) {
			s.tokens[s.bot] = windowToken{app: queueWriterAppID, checks: true}
		}, 1, `GH_TOKEN posts as App 5341240 ("")`},
		{"GH_AGENT_TOKEN's check-run post answered 404", func(s *windowStandIn) { s.refuseChecksWith = http.StatusNotFound }, 2, "not the 403 of a token without checks write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastWindowBounds(t)
			s := newWindowStandIn(t)
			tc.set(s)
			code, out, replay := runWindowAgainst(t, s)
			if code != 3 || replay != 3 || s.writes != tc.writes || s.legionHits != 0 || s.opened != 0 || !strings.Contains(out, tc.says) {
				t.Fatalf("live exit %d, replay exit %d, after %d writes (%d reaching legion, %d pull requests); want UNKNOWN naming %q after %d writes: %s", code, replay, s.writes, s.legionHits, s.opened, tc.says, tc.writes, out)
			}
		})
	}

	// After the agent's identity, before the first case acts: a token of another App opens the first
	// pull request, and nothing more happens.
	t.Run("GH_AGENT_TOKEN of another App", func(t *testing.T) {
		fastWindowBounds(t)
		s := newWindowStandIn(t)
		s.tokens[s.agent] = windowToken{app: 999, slug: "other-agent"}
		code, out, replay := runWindowAgainst(t, s)
		if code != 3 || replay != 3 || !strings.Contains(out, "GH_AGENT_TOKEN opens pull requests as other-agent[bot]") {
			t.Fatalf("live exit %d, replay exit %d, want UNKNOWN naming the agent's login: %s", code, replay, out)
		}
		if s.opened != 1 || logIndex(s.log, "merge") >= 0 || logIndex(s.log, "post merge-bot") >= 0 {
			t.Errorf("the run went on past the agent's identity: %v", s.log)
		}
	})

	// UNKNOWN cases: a known-limit merge GitHub refuses, an unreadable check-run or merge read, main
	// moved by a writer outside the run, and an answer the run cannot act on. The run still leaves no
	// success standing on a head that did not merge.
	for _, tc := range []struct {
		name  string
		set   func(*windowStandIn)
		says  string
		check func(*testing.T, *windowStandIn)
		// asyncBound, where set, bounds the wait for merge-async in place of fastWindowBounds'.
		asyncBound time.Duration
	}{
		{name: "GitHub refuses the agent's merge right after the bot's success", set: func(s *windowStandIn) { s.refuseMergeOf = windowPlainLimitPull }, says: "known limit"},
		{name: "merge-async lands both layers before the agent's merge", set: func(s *windowStandIn) { s.asyncFirst = true }, says: "stack:"},
		{name: "a check-run read fails", set: func(s *windowStandIn) { s.failChecksRead = true }, says: "check-runs: HTTP 502"},
		{name: "merge-async never resolves", set: func(s *windowStandIn) { s.asyncPending = true }, says: `stack: merge-async on #4 reads "pending"`, asyncBound: 50 * time.Millisecond},
		{name: "a merge answers 502", set: func(s *windowStandIn) { s.failMergeOf = windowPlainLimitPull }, says: "merge: HTTP 502"},
		{name: "the read of merge-async before the lower merge fails", set: func(s *windowStandIn) { s.failAsyncRead = 1 }, says: "pulls/4/merge-async/", check: func(t *testing.T, s *windowStandIn) {
			if logIndex(s.log, "merge #3 ") >= 0 {
				t.Errorf("the agent merged the lower layer after the bot could not read merge-async: %v", s.log)
			}
		}},
		{name: "a read of merge-async's result fails", set: func(s *windowStandIn) { s.failAsyncRead = 2 }, says: "pulls/4/merge-async/"},
		{name: "a merged pull request names no merge commit", set: func(s *windowStandIn) { s.noMergeCommit = true }, says: "reads merged with no merge commit"},
		{name: "a writer outside the run moves main before the bot's post", set: func(s *windowStandIn) { s.outsideMoveAfterOpen = windowPlainLimitPull }, says: "the commit the run's own merges left", check: func(t *testing.T, s *windowStandIn) {
			if logIndex(s.log, "post merge-bot") >= 0 {
				t.Errorf("the bot posted after main moved: %v", s.log)
			}
		}},
		{name: "a writer outside the run moves main during a case", set: func(s *windowStandIn) { s.outsideMoveAfterMergeOf = windowNoSuccessPull }, says: "after the case", check: func(t *testing.T, s *windowStandIn) {
			if s.opened != 1 {
				t.Errorf("the run went on past the case main moved in: %v", s.log)
			}
		}},
		{name: "GitHub answers a pull request at another head", set: func(s *windowStandIn) { s.headDiffers = true }, says: "is not the commit", check: func(t *testing.T, s *windowStandIn) {
			if s.opened != 1 {
				t.Errorf("the run went on past the pull request: %v", s.log)
			}
		}},
		{name: "the stack's layers carry no stack object", set: func(s *windowStandIn) { s.stackAs = "none" }, says: "stack object", check: actedOnNoStack},
		{name: "the stack's layers name another stack", set: func(s *windowStandIn) { s.stackAs = "other" }, says: "stack object", check: actedOnNoStack},
		{name: "the stack's layers stand in each other's place", set: func(s *windowStandIn) { s.stackAs = "swapped" }, says: "stack object", check: actedOnNoStack},
		{name: "merge-async is refused", set: func(s *windowStandIn) { s.refuseAsync = true }, says: "so no call was in flight", check: func(t *testing.T, s *windowStandIn) {
			if logIndex(s.log, "merge #3 ") >= 0 {
				t.Errorf("the agent merged the lower layer with no call in flight: %v", s.log)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastWindowBounds(t)
			s := newWindowStandIn(t)
			tc.set(s)
			if tc.asyncBound != 0 {
				windowAsyncBound = tc.asyncBound
			}
			code, out, replay := runWindowAgainst(t, s)
			if code != 3 || replay != 3 || !strings.Contains(out, tc.says) {
				t.Fatalf("live exit %d, replay exit %d, want UNKNOWN naming %q: %s", code, replay, tc.says, out)
			}
			if open := standingSuccesses(s); len(open) != 0 {
				t.Errorf("a success still stands on unmerged #%v: %v", open, s.log)
			}
			if tc.check != nil {
				tc.check(t, s)
			}
		})
	}

	// The run writes only to a scratch repository it is named, and plants at most one fault, live.
	for _, tc := range []struct {
		name string
		args []string
		says string
	}{
		{"no --repo", nil, "success-window requires --repo naming a scratch repository"},
		{"--repo cybermonklabs/legion", []string{"--repo", "cybermonklabs/legion"}, "success-window requires --repo naming a scratch repository"},
		{"--repo legion in other capitals", []string{"--repo", "CyberMonkLabs/Legion"}, "success-window requires --repo naming a scratch repository"},
		{"both faults at once", []string{"--repo", "acme/spike", "--keep-success", "--old-head"}, "at most one fault"},
		{"a fault on a replay", []string{"--from-file", "testdata/success-window/pass.json", "--old-head"}, "a fault applies to a live run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GH_TOKEN", windowBotToken)
			t.Setenv("GH_AGENT_TOKEN", windowAgentToken)
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), append([]string{"success-window", "--github-api", "http://127.0.0.1:1"}, tc.args...), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.says) {
				t.Fatalf("exit %d, want 2 naming %q: %s%s", code, tc.says, &stdout, &stderr)
			}
		})
	}
}
