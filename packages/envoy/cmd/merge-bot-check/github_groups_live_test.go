package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// runGroupsAgainst runs github-groups live against s with flags, then replays its record, and
// answers the live exit, the output of both and the replay's exit.
func runGroupsAgainst(t *testing.T, s *groupsStandIn, flags ...string) (int, string, int) {
	t.Helper()
	return runGroupsAgainstContext(t, t.Context(), s, flags...)
}

func runGroupsAgainstContext(t *testing.T, ctx context.Context, s *groupsStandIn, flags ...string) (int, string, int) {
	t.Helper()
	server := httptest.NewServer(s.handler())
	defer server.Close()
	t.Setenv("GH_TOKEN", "test-installation-token")
	record := filepath.Join(t.TempDir(), "groups.json")
	args := append([]string{"github-groups", "--repo", "acme/spike", "--members", "8", "--github-api", server.URL, "--record", record}, flags...)
	var stdout, stderr bytes.Buffer
	code := run(ctx, args, &stdout, &stderr)
	out := stdout.String() + stderr.String()
	stdout.Reset()
	stderr.Reset()
	replay := run(ctx, []string{"github-groups", "--from-file", record}, &stdout, &stderr)
	return code, out + "\nreplay:\n" + stdout.String() + stderr.String(), replay
}

// fastGroupsBounds shortens the measurement's polls and bounds for a local stand-in.
func fastGroupsBounds(t *testing.T, wait time.Duration) {
	t.Helper()
	poll, checks, groups := githubGroupsPoll, requiredChecksWait, githubGroupsWait
	githubGroupsPoll, requiredChecksWait, githubGroupsWait = 5*time.Millisecond, wait, wait
	t.Cleanup(func() { githubGroupsPoll, requiredChecksWait, githubGroupsWait = poll, checks, groups })
}

// merged answers the numbers of the stand-in's merged pull requests.
func (s *groupsStandIn) merged() []int {
	var out []int
	for _, p := range s.pulls {
		if p.merged {
			out = append(out, p.number)
		}
	}
	return out
}

// postedOn answers the conclusions the checker posted on sha, in order.
func (s *groupsStandIn) postedOn(sha string) []string {
	var out []string
	for _, line := range s.log {
		if rest, ok := strings.CutPrefix(line, "post "+sha+" "); ok {
			out = append(out, rest)
		}
	}
	return out
}

// The scratch repository is judged by the name and id GitHub answers for it, and its ruleset by
// the route's rules, before any write: a name GitHub resolves to cybermonklabs/legion, by full name
// or by id, a name it answers as another repository, and a ruleset that is not active or does not
// hold linear history, squash alone, no merge queue and merge-bot from App 5341240 alone are
// refused with no write made. A write GitHub redirects is never sent on.
func TestGithubGroupsLiveGuardsTheScratchRepository(t *testing.T) {
	for _, tc := range []struct {
		name    string
		set     func(*groupsStandIn)
		message string
	}{
		{"an old name that resolves to legion", func(s *groupsStandIn) { s.repoAs, s.repoID = "cybermonklabs/legion", 1146927990 }, "is cybermonklabs/legion"},
		{"legion's id under another name", func(s *groupsStandIn) { s.repoAs, s.repoID = "acme/spike", 1146927990 }, "is cybermonklabs/legion"},
		{"a name GitHub answers as another repository", func(s *groupsStandIn) { s.repoAs = "acme/renamed" }, "GitHub answers acme/spike as acme/renamed"},
		{"a write GitHub redirects", func(s *groupsStandIn) { s.redirectWrite = true }, "refusing GitHub's redirect of a write"},
		{"a disabled ruleset", func(s *groupsStandIn) { s.ruleset["enforcement"] = "disabled" }, "enforcement is disabled, not active"},
		{"an evaluate-only ruleset", func(s *groupsStandIn) { s.ruleset["enforcement"] = "evaluate" }, "enforcement is evaluate, not active"},
		{"a merge_queue rule", func(s *groupsStandIn) {
			s.ruleset["rules"] = append(s.ruleset["rules"].([]any), map[string]any{"type": "merge_queue", "parameters": map[string]any{"merge_method": "SQUASH"}})
		}, "holds a merge_queue rule"},
		{"a merge queue in another ruleset", func(s *groupsStandIn) { s.queueRuleset = true }, "ruleset 4242 holds a merge_queue rule"},
		{"no linear history", func(s *groupsStandIn) { s.dropRule("required_linear_history") }, "required_linear_history"},
		{"merge commits allowed", func(s *groupsStandIn) {
			s.rule("pull_request")["parameters"].(map[string]any)["allowed_merge_methods"] = []any{"merge", "squash"}
		}, "allowed merge methods are [merge squash], not squash alone"},
		{"merge-bot from any App", func(s *groupsStandIn) { delete(s.requiredCheck("merge-bot"), "integration_id") }, "merge-bot is required from any App"},
		{"merge-bot from another App", func(s *groupsStandIn) { s.requiredCheck("merge-bot")["integration_id"] = 15368 }, "merge-bot is required from App 15368"},
		{"no ruleset requires merge-bot", func(s *groupsStandIn) { s.requiredCheck("merge-bot")["context"] = "something-else" }, "no ruleset requires merge-bot"},
		{"two rulesets require merge-bot", func(s *groupsStandIn) { s.twoMergeBot = true }, "rulesets 12331919 and 4243 both require merge-bot"},
		{"a strict required-checks rule", func(s *groupsStandIn) {
			s.rule("required_status_checks")["parameters"].(map[string]any)["strict_required_status_checks_policy"] = true
		}, "strict_required_status_checks_policy is true"},
		{"a workflow whose sha is not its blob's", func(s *groupsStandIn) { s.workflowSHAWrong = true }, "git blob hash"},
		{"a ruleset that does not apply to main", func(s *groupsStandIn) { s.notMain = true }, "ruleset 12331919 does not apply to main as the route needs"},
		{"a token that may bypass the ruleset", func(s *groupsStandIn) { s.bypass = "always" }, `reads current_user_can_bypass "always" on ruleset 12331919, not "never"`},
		{"a bypass the token cannot read", func(s *groupsStandIn) { s.bypass = "" }, `reads current_user_can_bypass ""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastGroupsBounds(t, 30*time.Second)
			s := newGroupsStandIn(t)
			tc.set(s)
			code, out, _ := runGroupsAgainst(t, s)
			wantWrites := 0
			if s.redirectWrite {
				wantWrites = 1 // the write GitHub answered 307, never sent on
			}
			if code != 3 || s.writes != wantWrites || s.legionHits != 0 || len(s.pulls) != 0 || !strings.Contains(out, tc.message) {
				t.Fatalf("exit %d after %d writes, %d reaching legion, %d pull requests; want UNKNOWN naming %q and no write sent on: %s", code, s.writes, s.legionHits, len(s.pulls), tc.message, out)
			}
		})
	}
}

// --fault takes one of the five planted faults, for a live run alone, and --members runs from 1
// through 50, at least 2 for untested-order; anything else is a usage error. --members defaults to
// the check's 8.
func TestGithubGroupsRefusesBadFlags(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"--fault", "early-merge"}, "--fault must be one of"},
		{[]string{"--members", "0"}, "--members must be from 1 through 50"},
		{[]string{"--members", "51"}, "--members must be from 1 through 50"},
		{[]string{"--members", "1", "--fault", "untested-order"}, "at least 2 for untested-order"},
		{[]string{"--fault", "wrong-staging", "--from-file", "testdata/github-groups/pass.json"}, "a fault applies to a live run, not to --from-file"},
		{[]string{"--help"}, "(default 8)"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"github-groups", "--repo", "acme/spike"}, tc.args...), &stdout, &stderr)
			want := 2
			if tc.args[0] == "--help" {
				want = 0
			}
			if code != want || !strings.Contains(stderr.String(), tc.message) {
				t.Fatalf("exit %d, want %d naming %q: %s%s", code, want, tc.message, &stdout, &stderr)
			}
		})
	}
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"github-groups", "--repo", "acme/spike", "--members", "1", "--fault", "untested-order", "--from-file", "testdata/github-groups/pass.json"}, &stdout, &stderr); code != 2 {
		t.Fatalf("a replay with a bad flag: exit %d: %s%s", code, &stdout, &stderr)
	}
}

// TestGithubGroupsStandIn runs the live path against the GitHub stand-in.
func TestGithubGroupsStandIn(t *testing.T) {
	// The route as the check states it: the staging ref's own workflow posts ci-ok, the bot posts
	// merge-bot on the staging commit, and then for each member in turn it reads main, which must
	// be the staging base or the commit its last merge made, posts merge-bot on the head after that
	// read, and squash-merges at once with the head pinned. Every member reads Merged by the App,
	// main holds one commit with one parent for each, and its tree is the staging tree.
	t.Run("the route lands the group", func(t *testing.T) {
		fastGroupsBounds(t, 30*time.Second)
		s := newGroupsStandIn(t)
		code, out, replay := runGroupsAgainst(t, s)
		if code != 0 || replay != 0 {
			t.Fatalf("live exit %d, replay exit %d, want 0: %s", code, replay, out)
		}
		if len(s.pulls) != 8 || !slices.Equal(s.merged(), []int{1, 2, 3, 4, 5, 6, 7, 8}) || len(s.stagingPushes) != 1 {
			t.Fatalf("pull requests %d, merged %v, staging pushes %d; want 8 merged after one staging", len(s.pulls), s.merged(), len(s.stagingPushes))
		}
		if !regexp.MustCompile(`^automation/merge-bot/github-groups-[0-9a-f]{16}/1$`).MatchString(s.stagingRefs[0]) {
			t.Errorf("staging ref %s, want automation/merge-bot/<group>/1", s.stagingRefs[0])
		}
		staging := s.stagingPushes[0]
		base := s.commits[staging].parents[0]
		history := s.history(base)
		if len(history) != 8 || s.commits[s.main()].tree != s.commits[staging].tree {
			t.Fatalf("main holds %d commits above the staging base and tree %s, staging tree %s", len(history), s.commits[s.main()].tree, s.commits[staging].tree)
		}
		for _, commit := range history {
			if len(commit.parents) != 1 {
				t.Errorf("a commit on main has parents %v", commit.parents)
			}
		}
		for _, title := range s.titles {
			if title != "merge-bot tested tree" {
				t.Errorf("a merge-bot post is titled %q", title)
			}
		}
		for _, p := range s.pulls {
			if posts := s.postedOn(p.head); !slices.Equal(posts, []string{"success"}) {
				t.Errorf("posted %v on merged #%d's head, want one success", posts, p.number)
			}
		}
		// Walk the log: the staging post, then for each merge a read of main at the expected
		// commit, the post on that head, and the merge, with nothing else between.
		want := base
		stagingPosted := false
		for i := 0; i < len(s.log); i++ {
			line := s.log[i]
			if line == "post "+staging+" success" {
				stagingPosted = true
				continue
			}
			if !strings.HasPrefix(line, "read ") || !stagingPosted || i+2 >= len(s.log) {
				continue
			}
			var n, status int
			if _, err := fmt.Sscanf(s.log[i+2], "merge #%d %d", &n, &status); err != nil || status != 200 {
				t.Fatalf("after %q come %q and %q, want a post and a merge", line, s.log[i+1], s.log[i+2])
			}
			p := s.pull(n)
			if line != "read "+want || s.log[i+1] != "post "+p.head+" success" {
				t.Fatalf("#%d merged after %q and %q, want read %s then its post", n, line, s.log[i+1], want)
			}
			want = p.commit
			i += 2
		}
		if !stagingPosted || want != s.main() {
			t.Fatalf("staging posted %v; the walk ended at %s, main is %s: %v", stagingPosted, want, s.main(), s.log)
		}
	})

	// A main without the checker's workflows, or with one changed, gets them through one setup
	// pull request landed by the same route before the group.
	for _, tc := range []struct {
		name string
		set  func(*groupsStandIn)
	}{
		{"missing", func(s *groupsStandIn) { s.workflowsMissing = true }},
		{"different", func(s *groupsStandIn) { s.workflowsDiffer = true }},
	} {
		t.Run("a setup pull request installs workflows "+tc.name, func(t *testing.T) {
			fastGroupsBounds(t, 30*time.Second)
			s := newGroupsStandIn(t)
			tc.set(s)
			code, out, replay := runGroupsAgainst(t, s)
			if code != 0 || replay != 0 || len(s.pulls) != 9 || len(s.merged()) != 9 || len(s.stagingPushes) != 2 {
				t.Fatalf("exit %d replay %d, pull requests %d, merged %v, staging pushes %d: %s", code, replay, len(s.pulls), s.merged(), len(s.stagingPushes), out)
			}
			main := s.files(s.main())
			changed := slices.Sorted(maps.Keys(s.changed(s.pull(1))))
			if main[stagingWorkflowPath] != stagingWorkflowText || main[foreignWorkflowPath] != foreignWorkflowText || len(changed) == 0 || slices.ContainsFunc(changed, func(path string) bool { return !strings.HasPrefix(path, ".github/workflows/merge-bot-check-") }) {
				t.Fatalf("setup pull request #1 changes %v, and main does not hold both workflows exactly", changed)
			}
			if !strings.Contains(out, "setup pull request #1") {
				t.Errorf("the run does not report its setup pull request: %s", out)
			}
		})
	}

	// Each planted fault makes the check fail, live and on replay, naming it.
	for _, tc := range []struct {
		fault, names string
		after        func(*testing.T, *groupsStandIn)
	}{
		{"other-app-success", "was not set by the expected GitHub app", func(t *testing.T, s *groupsStandIn) {
			if p := s.pull(1); p.merged || len(s.postedOn(p.head)) != 0 || len(s.merged()) != 0 || !slices.Contains(s.log, "merge #1 405") {
				t.Fatalf("#1 merged %v with posts %v, merged %v; want GitHub's 405 with no post of the bot, and nothing merged: %v", p.merged, s.postedOn(p.head), s.merged(), s.log)
			}
		}},
		{"merge-commit", "merge_method merge", func(t *testing.T, s *groupsStandIn) {
			if !slices.Equal(s.merged(), []int{1, 2, 3, 4, 5, 6, 7}) || !slices.Contains(s.log, "merge #8 405") || !slices.Equal(s.postedOn(s.pull(8).head), []string{"success", "failure"}) {
				t.Fatalf("merged %v, #8 posts %v; want #8 refused, its success failed: %v", s.merged(), s.postedOn(s.pull(8).head), s.log)
			}
		}},
		{"wrong-staging", "differs from the staging tree", func(t *testing.T, s *groupsStandIn) {
			if len(s.merged()) != 8 {
				t.Fatalf("merged %v, want all 8", s.merged())
			}
		}},
		{"post-before-read", "before its read of main", func(t *testing.T, s *groupsStandIn) {
			if len(s.pulls) != 9 || len(s.merged()) != 9 {
				t.Fatalf("pull requests %d, merged %v; want the outsider and all 8 merged", len(s.pulls), s.merged())
			}
		}},
		{"untested-order", "which the staging did not test", func(t *testing.T, s *groupsStandIn) {
			if !slices.Equal(s.merged(), []int{2, 3, 4, 5, 6, 7, 8}) || !slices.Contains(s.log, "merge #8 200") || !slices.Contains(s.log, "merge #1 405") {
				t.Fatalf("merged %v; want #8 first and #1 refused last: %v", s.merged(), s.log)
			}
		}},
	} {
		t.Run("fault "+tc.fault, func(t *testing.T) {
			fastGroupsBounds(t, 30*time.Second)
			s := newGroupsStandIn(t)
			code, out, replay := runGroupsAgainst(t, s, "--fault", tc.fault)
			if code != 1 || replay != 1 || strings.Count(out, tc.names) < 2 {
				t.Fatalf("live exit %d, replay exit %d, want 1 naming %q both times: %s", code, replay, tc.names, out)
			}
			tc.after(t, s)
		})
	}

	// other-app-success plants only a merge-bot success from another App: a foreign run that
	// fails plants nothing, so the run is UNKNOWN before any staging, not a control that passed.
	t.Run("fault other-app-success whose foreign run fails is UNKNOWN", func(t *testing.T) {
		fastGroupsBounds(t, 300*time.Millisecond)
		s := newGroupsStandIn(t)
		s.foreignFails = true
		code, out, _ := runGroupsAgainst(t, s, "--fault", "other-app-success")
		if code != 3 || len(s.stagingPushes) != 0 || len(s.merged()) != 0 || !strings.Contains(out, "so other-app-success planted nothing") {
			t.Fatalf("exit %d, staging pushes %d, merged %v; want UNKNOWN naming the plant before any staging: %s", code, len(s.stagingPushes), s.merged(), out)
		}
	})

	// A ruleset that targets another ref leaves main with no rules. The guard's record keeps
	// GitHub's empty answer as an empty list, read and empty, not as null, which reads as unread.
	t.Run("a ruleset that does not apply to main records main's empty rules", func(t *testing.T) {
		fastGroupsBounds(t, 30*time.Second)
		s := newGroupsStandIn(t)
		s.notMain = true
		server := httptest.NewServer(s.handler())
		defer server.Close()
		t.Setenv("GH_TOKEN", "test-installation-token")
		record := filepath.Join(t.TempDir(), "groups.json")
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"github-groups", "--repo", "acme/spike", "--github-api", server.URL, "--record", record}, &stdout, &stderr)
		var fields map[string]json.RawMessage
		b, err := os.ReadFile(record)
		if err == nil {
			err = json.Unmarshal(b, &fields)
		}
		if code != 3 || err != nil || string(fields["main_rules"]) != "[]" || s.writes != 0 {
			t.Fatalf("exit %d after %d writes, record error %v, main_rules %s; want UNKNOWN with main's rules recorded as []: %s%s", code, s.writes, err, fields["main_rules"], &stdout, &stderr)
		}
	})

	// A staging ref that starts no workflow run leaves the route's own test missing: UNKNOWN,
	// live and on replay, with no merge-bot posted on a member head and nothing merged.
	t.Run("a staging ref that starts no run is UNKNOWN", func(t *testing.T) {
		fastGroupsBounds(t, 300*time.Millisecond)
		s := newGroupsStandIn(t)
		s.noStagingRun = true
		code, out, replay := runGroupsAgainst(t, s)
		if code != 3 || replay != 3 || !strings.Contains(out, "started no workflow run") || len(s.merged()) != 0 {
			t.Fatalf("live exit %d, replay exit %d, merged %v; want UNKNOWN naming the missing run: %s", code, replay, s.merged(), out)
		}
		for _, p := range s.pulls {
			if posts := s.postedOn(p.head); len(posts) != 0 {
				t.Errorf("posted %v on #%d's head", posts, p.number)
			}
		}
	})

	// The group's pass is its staging run's ci-ok success: a last merge more than 5 minutes after
	// it fails, live and on replay.
	t.Run("a last merge long after the pass fails", func(t *testing.T) {
		fastGroupsBounds(t, 30*time.Second)
		s := newGroupsStandIn(t)
		s.passAgo = 6 * time.Minute
		code, out, replay := runGroupsAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "after the staging run's pass") {
			t.Fatalf("live exit %d, replay exit %d, want 1 naming the pass: %s", code, replay, out)
		}
	})

	// GitHub refuses a merge whose required check is missing or still running. The checker waits,
	// within requiredChecksWait, until every required check but merge-bot has succeeded at each
	// head, from the App the ruleset pins, before it pushes the staging ref.
	t.Run("pr-title arriving late at the last head", func(t *testing.T) {
		fastGroupsBounds(t, 30*time.Second)
		s := newGroupsStandIn(t)
		s.titleAfter[8] = 3
		code, out, replay := runGroupsAgainst(t, s)
		if code != 0 || replay != 0 || len(s.merged()) != 8 {
			t.Fatalf("exit %d replay %d merged %v: %s", code, replay, s.merged(), out)
		}
	})
	for _, tc := range []struct {
		name, pull string
		set        func(*groupsStandIn)
	}{
		{"pr-title never succeeding at one head", "#3", func(s *groupsStandIn) { s.titleAfter[3] = -1 }},
		{"a newer pr-title failed after an older success", "#3", func(s *groupsStandIn) { s.newerFailed[3] = true }},
		// The ruleset pins Actions' App, and the only pr-title run is another App's.
		{"pr-title from an App the ruleset does not pin", "#1", func(s *groupsStandIn) { s.titleApp = queueWriterAppID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastGroupsBounds(t, 300*time.Millisecond)
			s := newGroupsStandIn(t)
			tc.set(s)
			code, out, _ := runGroupsAgainst(t, s)
			if code != 3 || len(s.stagingPushes) != 0 || len(s.merged()) != 0 || !strings.Contains(out, tc.pull+": required check pr-title did not succeed") {
				t.Fatalf("exit %d, staging pushes %d, merged %v; want UNKNOWN naming %s and pr-title before any staging: %s", code, len(s.stagingPushes), s.merged(), tc.pull, out)
			}
		})
	}

	// A staging run whose ci-ok fails is the group's failed test: the bot posts nothing and merges
	// nothing, and the check fails. A run that never completes, or a run list GitHub does not
	// answer, leaves the test unread: UNKNOWN.
	t.Run("a failed staging run fails with nothing posted", func(t *testing.T) {
		fastGroupsBounds(t, 30*time.Second)
		s := newGroupsStandIn(t)
		s.stagingFails = true
		code, out, replay := runGroupsAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "ci-ok is completed failure") || len(s.merged()) != 0 {
			t.Fatalf("live exit %d, replay exit %d, merged %v; want 1 naming the failed ci-ok: %s", code, replay, s.merged(), out)
		}
		for _, sha := range append([]string{s.stagingPushes[0]}, s.pull(1).head) {
			if posts := s.postedOn(sha); len(posts) != 0 {
				t.Errorf("posted %v on %s after a failed staging run", posts, sha)
			}
		}
	})
	for _, tc := range []struct {
		name, says string
		set        func(*groupsStandIn)
	}{
		{"a staging run that never completes", "did not complete", func(s *groupsStandIn) { s.runNeverCompletes = true }},
		{"a run list GitHub does not answer", "could not be read", func(s *groupsStandIn) { s.runListFails = true }},
	} {
		t.Run(tc.name+" is UNKNOWN", func(t *testing.T) {
			fastGroupsBounds(t, 300*time.Millisecond)
			s := newGroupsStandIn(t)
			tc.set(s)
			code, out, replay := runGroupsAgainst(t, s)
			if code != 3 || replay != 3 || !strings.Contains(out, tc.says) || len(s.merged()) != 0 {
				t.Fatalf("live exit %d, replay exit %d, merged %v; want UNKNOWN naming %q: %s", code, replay, s.merged(), tc.says, out)
			}
		})
	}

	// A setup pull request GitHub refuses leaves the workflows unwritten: UNKNOWN before any member.
	t.Run("a setup pull request GitHub refuses is UNKNOWN", func(t *testing.T) {
		fastGroupsBounds(t, 30*time.Second)
		s := newGroupsStandIn(t)
		s.workflowsMissing, s.refuseMerge = true, 1
		code, out, _ := runGroupsAgainst(t, s)
		if code != 3 || len(s.pulls) != 1 || !strings.Contains(out, "setup pull request #1 did not merge") {
			t.Fatalf("exit %d with %d pull requests; want UNKNOWN naming the setup pull request: %s", code, len(s.pulls), out)
		}
	})

	// "GitHub built no merge group" is a reading: a merge_group run in the repository's run list
	// over the window, or a member's AddedToMergeQueueEvent, fails the check.
	for _, tc := range []struct {
		name, fault string
		set         func(*groupsStandIn)
	}{
		{"a merge_group run", "merge group", func(s *groupsStandIn) { s.mergeGroupRun = true }},
		{"a merge queue entry", "merge queue", func(s *groupsStandIn) { s.queueEntry = true }},
	} {
		t.Run(tc.name+" fails", func(t *testing.T) {
			fastGroupsBounds(t, 30*time.Second)
			s := newGroupsStandIn(t)
			tc.set(s)
			code, out, replay := runGroupsAgainst(t, s)
			if code != 1 || replay != 1 || !strings.Contains(out, tc.fault) {
				t.Fatalf("live exit %d, replay exit %d, want 1 naming %q: %s", code, replay, tc.fault, out)
			}
		})
	}

	// A refused merge stops the group: the bot posts merge-bot failure on the head where its
	// success stands unmerged, merges no later member, and the check fails naming the refusal.
	t.Run("a refused merge stops the group", func(t *testing.T) {
		fastGroupsBounds(t, 30*time.Second)
		s := newGroupsStandIn(t)
		s.refuseMerge = 3
		code, out, replay := runGroupsAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "#3: GitHub answered its merge 405") || strings.Contains(out, "stands on head") || strings.Contains(out, "#4: the bot") || !slices.Equal(s.merged(), []int{1, 2}) {
			t.Fatalf("live exit %d, replay exit %d, merged %v; want 1 naming #3's refusal with #1 and #2 merged, the stop recorded and no step after it: %s", code, replay, s.merged(), out)
		}
		if posts := s.postedOn(s.pull(3).head); !slices.Equal(posts, []string{"success", "failure"}) {
			t.Errorf("posted %v on #3's head, want success then failure", posts)
		}
		// The failure comes at the stop, before the bot reads main back.
		failure, lastRead := slices.Index(s.log, "post "+s.pull(3).head+" failure"), -1
		for i, line := range s.log {
			if strings.HasPrefix(line, "read ") {
				lastRead = i
			}
		}
		if failure < 0 || failure > lastRead {
			t.Errorf("the failure on #3's head came at log line %d, after the last read of main at %d: %v", failure, lastRead, s.log)
		}
		for n := 4; n <= 8; n++ {
			if posts := s.postedOn(s.pull(n).head); len(posts) != 0 {
				t.Errorf("posted %v on #%d's head after the stop", posts, n)
			}
		}
	})

	// A main the bot did not leave where its last merge made it stops the group before the post:
	// no merge-bot on that head and no later merge.
	t.Run("a main that moved stops the group", func(t *testing.T) {
		fastGroupsBounds(t, 30*time.Second)
		s := newGroupsStandIn(t)
		s.moveMain = 3
		code, out, replay := runGroupsAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "#3") || !slices.Equal(s.merged(), []int{1, 2}) {
			t.Fatalf("live exit %d, replay exit %d, merged %v; want 1 naming #3 with #1 and #2 merged: %s", code, replay, s.merged(), out)
		}
		for n := 3; n <= 8; n++ {
			if posts := s.postedOn(s.pull(n).head); len(posts) != 0 {
				t.Errorf("posted %v on #%d's head after main moved", posts, n)
			}
		}
	})

	// The bot's token must be App 5341240's: a merge-bot post that GitHub names for another App,
	// or for none, stops the run as UNKNOWN before any member merges.
	for _, app := range []int64{1, 0} {
		t.Run(fmt.Sprintf("a token of App %d is UNKNOWN", app), func(t *testing.T) {
			fastGroupsBounds(t, 30*time.Second)
			s := newGroupsStandIn(t)
			s.appID = app
			code, out, _ := runGroupsAgainst(t, s)
			if code != 3 || len(s.merged()) != 0 || !strings.Contains(out, "GH_TOKEN must be App 5341240's installation token") || len(s.postedOn(s.pull(1).head)) != 0 {
				t.Fatalf("exit %d merged %v, #1 posts %v; want UNKNOWN naming App 5341240's token before any member post: %s", code, s.merged(), s.postedOn(s.pull(1).head), out)
			}
		})
	}
}
