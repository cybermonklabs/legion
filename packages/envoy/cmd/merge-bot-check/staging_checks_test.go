package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	stagingChecksSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	// stagingChecksBranch is the synthetic staging run's branch: push 1 of its staging.
	stagingChecksBranch = "automation/merge-bot/019b0234-1234-7000-8000-000000000001/1"
	// stagingChecksSuite is the check suite of the synthetic staging run, whose jobs are check runs.
	stagingChecksSuite = 7
)

// stagingRules is the default branch's rules as GitHub's rules/branches answer gives them: one
// required_status_checks rule that requires each check, from the App given or from any App (0).
func stagingRules(checks ...any) []any {
	var required []any
	for i := 0; i < len(checks); i += 2 {
		check := map[string]any{"context": checks[i]}
		if app := checks[i+1].(int); app != 0 {
			check["integration_id"] = app
		}
		required = append(required, check)
	}
	return []any{map[string]any{"type": "required_status_checks", "ruleset_id": 1,
		"parameters": map[string]any{"required_status_checks": required}}}
}

func stagingCheckRun(id int, name string, app int, status, conclusion string) map[string]any {
	run := map[string]any{"id": id, "name": name, "head_sha": stagingChecksSHA, "status": status, "app": map[string]any{"id": app},
		"started_at": "2026-12-20T10:01:00Z", "check_suite": map[string]any{"id": stagingChecksSuite}}
	if conclusion != "" {
		run["conclusion"] = conclusion
		run["completed_at"] = "2026-12-20T10:05:00Z"
	}
	return run
}

// stagingActionsRun is a GitHub Actions run at the staging commit as GitHub's list of the runs at a
// commit gives it: on branch, with check suite suite.
func stagingActionsRun(id int, branch string, suite int) map[string]any {
	return map[string]any{"id": id, "head_branch": branch, "head_sha": stagingChecksSHA, "check_suite_id": suite}
}

// stagingOtherSHA is a commit other than the staging commit.
const stagingOtherSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// stagingStatus is a commit status as GitHub's statuses answer gives it: its url names the commit
// GitHub set it on, sha, and none where sha is empty.
func stagingStatus(id int, context, state, sha string) map[string]any {
	status := map[string]any{"id": id, "context": context, "state": state, "created_at": "2026-12-20T10:06:00Z"}
	if sha != "" {
		status["url"] = "https://api.github.com/repos/acme/widgets/statuses/" + sha
	}
	return status
}

// stagingChecksBase is the checks at the synthetic staging commit, read at 11:00: the rules require
// ci-ok from GitHub Actions, and the checks Dispatch posts itself (merge-window, merge-bot from the
// bot's own App, Dispatch verification), which are on no list; ci-ok passed in the check suite of
// the staging run, run 101 on push 1's branch.
func stagingChecksBase() map[string]any {
	return map[string]any{
		"branch": "main",
		"rules": stagingRules("ci-ok", 15368, "merge-window", 0, "merge-bot", 5341240, "Dispatch verification", 0,
			"Legion merge order", 0),
		"read_at":      "2026-12-20T11:00:00Z",
		"check_runs":   []any{stagingCheckRun(4, "ci-ok", 15368, "completed", "success")},
		"statuses":     []any{},
		"actions_runs": []any{stagingActionsRun(101, stagingChecksBranch, stagingChecksSuite)},
	}
}

// writeStagingChecksRecord writes the synthetic staging record with the checks of
// stagingChecksBase, after edit. Its run completed at 10:10, and the deployment waits 10 minutes
// for a listed check, so the bot's wait for one ended at 10:30.
func writeStagingChecksRecord(t *testing.T, edit func(record, checks map[string]any)) string {
	t.Helper()
	record := readFixture[map[string]any](t, "staging", "synthetic-pass")
	record["check_wait"] = "10m0s"
	record["run"].(map[string]any)["updated_at"] = "2026-12-20T10:10:00Z"
	checks := stagingChecksBase()
	record["checks"] = checks
	if edit != nil {
		edit(record, checks)
	}
	b, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "staging.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendRule(checks map[string]any, name string, app int) {
	rule := checks["rules"].([]any)[0].(map[string]any)
	parameters := rule["parameters"].(map[string]any)
	check := map[string]any{"context": name}
	if app != 0 {
		check["integration_id"] = app
	}
	parameters["required_status_checks"] = append(parameters["required_status_checks"].([]any), check)
}

func appendRun(checks map[string]any, run map[string]any) {
	checks["check_runs"] = append(checks["check_runs"].([]any), run)
}

// TestStagingJudgesAGitHubTestedStagingByItsListedChecks: a GitHub-tested staging passes by the
// checks of its list at its commit (INFRA-7964 spec R21), as the merge bot judges it from #20564.
// The list is the deployment's own (--staging-check, recorded as staging_checks), or by default
// the checks the default branch's rules require, less merge-window, Legion merge order, Dispatch
// and Legion verification, and less merge-bot unless the rules also take it from an App other than
// the bot's. Each check is found by name and by the App the rules take it from; a status of the
// name counts beside its runs. A check run whose head_sha is another commit, or a status whose url
// names another commit or none, is not a check of the staging commit: it counts as absent. Every
// listed check must pass and one must end with success; a failed one fails the staging, one that
// is absent, ended with no result or none with success gives it no pass, and one that still runs
// leaves the verdict unread. The run's own conclusion and its verdict job's conclusion no longer
// decide.
func TestStagingJudgesAGitHubTestedStagingByItsListedChecks(t *testing.T) {
	t.Parallel()
	at := " at staging commit " + stagingChecksSHA
	for _, tc := range []struct {
		name string
		edit func(record, checks map[string]any)
		code int
		want string
	}{
		{"every listed check passed", nil, 0, "listed checks" + at + ": ci-ok"},
		{"another App's listed check failed", func(_, c map[string]any) {
			appendRule(c, "security-scan", 4242)
			appendRun(c, stagingCheckRun(90, "security-scan", 4242, "completed", "failure"))
		}, 1, "listed check security-scan failed" + at},
		{"a listed check is absent", func(_, c map[string]any) { appendRule(c, "lint", 15368) }, 1, "listed check lint is absent" + at},
		{"a listed check ran only from another App", func(_, c map[string]any) {
			appendRule(c, "lint", 15368)
			appendRun(c, stagingCheckRun(91, "lint", 999, "completed", "success"))
		}, 1, "listed check lint is absent" + at},
		{"a listed check still runs", func(_, c map[string]any) {
			c["read_at"] = "2026-12-20T10:20:00Z"
			c["check_runs"] = []any{stagingCheckRun(4, "ci-ok", 15368, "in_progress", "")}
		}, 3, "listed check ci-ok still runs" + at},
		{"a listed check ended with no result", func(_, c map[string]any) {
			c["check_runs"] = []any{stagingCheckRun(4, "ci-ok", 15368, "completed", "cancelled")}
		}, 1, "listed check ci-ok ended with no result" + at},
		{"no listed check ended with success", func(_, c map[string]any) {
			c["check_runs"] = []any{stagingCheckRun(4, "ci-ok", 15368, "completed", "skipped")}
		}, 1, "no listed check ended with success" + at},
		{"the newest run of the name and App counts", func(_, c map[string]any) {
			appendRun(c, stagingCheckRun(3, "ci-ok", 15368, "completed", "failure"))
		}, 0, "listed checks" + at + ": ci-ok"},
		{"a failed status beside a passed run", func(_, c map[string]any) {
			c["statuses"] = []any{stagingStatus(70, "ci-ok", "failure", stagingChecksSHA)}
		}, 1, "listed check ci-ok failed" + at},
		{"a pending status beside a passed run", func(_, c map[string]any) {
			c["read_at"] = "2026-12-20T10:20:00Z"
			c["statuses"] = []any{stagingStatus(71, "ci-ok", "pending", stagingChecksSHA)}
		}, 3, "listed check ci-ok still runs" + at},
		{"a listed check's only run is of another commit", func(_, c map[string]any) {
			run := stagingCheckRun(4, "ci-ok", 15368, "completed", "success")
			run["head_sha"] = stagingOtherSHA
			c["check_runs"] = []any{run}
		}, 1, "listed check ci-ok is absent" + at},
		{"a failed run of another commit beside a passed run", func(_, c map[string]any) {
			run := stagingCheckRun(5, "ci-ok", 15368, "completed", "failure")
			run["head_sha"] = stagingOtherSHA
			appendRun(c, run)
		}, 0, "listed checks" + at + ": ci-ok"},
		{"a failed status of another commit", func(_, c map[string]any) {
			c["statuses"] = []any{stagingStatus(72, "ci-ok", "failure", stagingOtherSHA)}
		}, 0, "listed checks" + at + ": ci-ok"},
		{"a failed status that names no commit", func(_, c map[string]any) {
			c["statuses"] = []any{stagingStatus(73, "ci-ok", "failure", "")}
		}, 0, "listed checks" + at + ": ci-ok"},
		{"a status of another commit is a check's only success", func(r, c map[string]any) {
			r["staging_checks"] = []any{"lint"}
			c["statuses"] = []any{stagingStatus(74, "lint", "success", stagingOtherSHA)}
		}, 1, "listed check lint is absent" + at},
		{"the deployment's list replaces the default", func(r, c map[string]any) {
			appendRule(c, "lint", 15368)
			r["staging_checks"] = []any{"ci-ok"}
		}, 0, "listed checks" + at + ": ci-ok"},
		{"the deployment's list names an absent check", func(r, _ map[string]any) {
			r["staging_checks"] = []any{"ci-ok", "lint"}
		}, 1, "listed check lint is absent" + at},
		{"the verdict job's failure no longer decides", func(r, c map[string]any) {
			for _, raw := range r["jobs"].([]any) {
				if j := raw.(map[string]any); j["name"] == "ci-ok" {
					j["conclusion"] = "failure"
				}
			}
			r["run"].(map[string]any)["conclusion"] = "failure"
			r["staging_checks"] = []any{"lint"}
			appendRun(c, stagingCheckRun(92, "lint", 15368, "completed", "success"))
		}, 0, "listed checks" + at + ": lint"},
		{"the checks were not read", func(r, _ map[string]any) { delete(r, "checks") }, 3, "the checks" + at + " were not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeStagingChecksRecord(t, tc.edit)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--from-file", path}, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// TestStagingWaitsForAListedCheckAsTheBotDoes: a listed check that is absent, still runs or
// completed with no conclusion is one the merge bot waits for (#20564 mergebot.checksJudgement
// Waiting): both of the deployment's waits (DISPATCH_MERGE_BOT_CHECK_WAIT, 10 minutes by default,
// recorded as check_wait) from the push run's completion, GitHub's updated_at of the completed run
// (githubGroupTester.step's completedAt). Read before that end, such a check leaves the verdict
// UNKNOWN, as the bot still waits; read at or after it, the check has no result, and the staging
// no pass (FAIL). The record keeps when the checks were read (read_at); without it, or without the
// wait or the run's completion, the end of the wait is unread. A failed listed check ends the
// judgement without a wait. The synthetic run completed at 10:10, so the default wait ends at 10:30.
func TestStagingWaitsForAListedCheckAsTheBotDoes(t *testing.T) {
	t.Parallel()
	at := " at staging commit " + stagingChecksSHA
	waits := "; the bot waits for it until 2026-12-20T10:30:00Z, 20m0s after run 101 completed at 2026-12-20T10:10:00Z"
	ended := "; the bot's wait for it ended at 2026-12-20T10:30:00Z, 20m0s after run 101 completed at 2026-12-20T10:10:00Z: no result"
	lint := func(_, c map[string]any) { appendRule(c, "lint", 15368) }
	absent := "listed check lint is absent" + at + " (the rules take it from App 15368)"
	readAt := func(when string, edit func(r, c map[string]any)) func(r, c map[string]any) {
		return func(r, c map[string]any) {
			edit(r, c)
			c["read_at"] = when
		}
	}
	running := func(_, c map[string]any) {
		c["check_runs"] = []any{stagingCheckRun(4, "ci-ok", 15368, "in_progress", "")}
	}
	unconcluded := func(_, c map[string]any) {
		c["check_runs"] = []any{stagingCheckRun(4, "ci-ok", 15368, "completed", "")}
	}
	for _, tc := range []struct {
		name string
		edit func(record, checks map[string]any)
		code int
		want string
	}{
		{"an absent check while the bot waits", readAt("2026-12-20T10:20:00Z", lint), 3, absent + waits},
		{"an absent check at the end of the wait", readAt("2026-12-20T10:30:00Z", lint), 1, absent + ended},
		{"an absent check after the wait", lint, 1, absent + ended},
		{"a running check while the bot waits", readAt("2026-12-20T10:20:00Z", running), 3,
			"listed check ci-ok still runs" + at + ": check run 4 of App 15368 is in_progress" + waits},
		{"a running check after the wait", running, 1, "listed check ci-ok still runs" + at + ": check run 4 of App 15368 is in_progress" + ended},
		{"a check with no conclusion while the bot waits", readAt("2026-12-20T10:20:00Z", unconcluded), 3,
			"listed check ci-ok has no conclusion" + at + ": check run 4 of App 15368 is completed with none" + waits},
		{"a check with no conclusion after the wait", unconcluded, 1,
			"listed check ci-ok has no conclusion" + at + ": check run 4 of App 15368 is completed with none" + ended},
		{"a pending status after the wait", func(_, c map[string]any) {
			c["statuses"] = []any{stagingStatus(71, "ci-ok", "pending", stagingChecksSHA)}
		}, 1, "listed check ci-ok still runs" + at + ": its status is pending" + ended},
		{"the deployment's longer wait", readAt("2026-12-20T10:35:00Z", func(r, c map[string]any) {
			lint(r, c)
			r["check_wait"] = "14m0s"
		}), 3, absent + "; the bot waits for it until 2026-12-20T10:38:00Z, 28m0s after run 101 completed at 2026-12-20T10:10:00Z"},
		{"a record without the time of its read", func(r, c map[string]any) {
			lint(r, c)
			delete(c, "read_at")
		}, 3, absent + "; the end of the bot's wait for it is unread: the record holds no time of the read of the checks"},
		{"a record without the check wait", func(r, c map[string]any) {
			lint(r, c)
			delete(r, "check_wait")
		}, 3, absent + "; the end of the bot's wait for it is unread: the record holds no check wait (--check-wait)"},
		{"a run without the time it completed", func(r, c map[string]any) {
			lint(r, c)
			delete(r["run"].(map[string]any), "updated_at")
		}, 3, absent + "; the end of the bot's wait for it is unread: run 101 records no time it completed"},
		{"a failed check does not wait", func(r, c map[string]any) {
			c["read_at"] = "2026-12-20T10:20:00Z"
			lint(r, c)
			appendRule(c, "security-scan", 4242)
			appendRun(c, stagingCheckRun(90, "security-scan", 4242, "completed", "failure"))
		}, 1, "listed check security-scan failed" + at},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeStagingChecksRecord(t, tc.edit)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--from-file", path}, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// TestStagingCountsThePushsOwnChecks: a staging pushed more than once tests the same commit on each
// push's branch, and the commit keeps every push's checks; after a landing, main's runs test it too.
// The merge bot counts the push's own (#20564 mergebot.pushChecks): a check run of GitHub Actions
// whose check suite is a run on the push's branch, by GitHub's list of the Actions runs at the
// commit (actions_runs). A single run's record judges the checks of its run's branch, the newest
// run of each name there: a check of another branch is absent, and a newer one does not hide the
// push's. Its record holds no time of its push, so where the run is a later push of its staging,
// another App's check run or a status cannot be told from an earlier push's, and the verdict is
// unread; the window (--ref-prefix) reads that time from the journal.
func TestStagingCountsThePushsOwnChecks(t *testing.T) {
	t.Parallel()
	at := " at staging commit " + stagingChecksSHA
	const push2 = "automation/merge-bot/019b0234-1234-7000-8000-000000000001/2"
	inSuite := func(run map[string]any, suite int) map[string]any {
		run["check_suite"] = map[string]any{"id": suite}
		return run
	}
	for _, tc := range []struct {
		name string
		edit func(record, checks map[string]any)
		code int
		want string
	}{
		{"the check of another push's branch is absent", func(_, c map[string]any) {
			c["actions_runs"] = append(c["actions_runs"].([]any), stagingActionsRun(102, push2, 8))
			c["check_runs"] = []any{inSuite(stagingCheckRun(4, "ci-ok", 15368, "completed", "success"), 8)}
		}, 1, "listed check ci-ok is absent" + at},
		{"a newer check on main does not hide the push's", func(_, c map[string]any) {
			c["actions_runs"] = append(c["actions_runs"].([]any), stagingActionsRun(103, "main", 9))
			appendRun(c, inSuite(stagingCheckRun(5, "ci-ok", 15368, "completed", "failure"), 9))
		}, 0, "listed checks" + at + ": ci-ok"},
		{"a check of a suite GitHub lists no run for is absent", func(_, c map[string]any) {
			c["check_runs"] = []any{inSuite(stagingCheckRun(4, "ci-ok", 15368, "completed", "success"), 10)}
		}, 1, "listed check ci-ok is absent" + at},
		{"another App's check counts on the first push", func(_, c map[string]any) {
			appendRule(c, "security-scan", 4242)
			appendRun(c, inSuite(stagingCheckRun(90, "security-scan", 4242, "completed", "success"), 11))
		}, 0, "listed checks" + at + ": ci-ok, security-scan"},
		{"a later push's status cannot be told from an earlier push's", func(r, c map[string]any) {
			r["run"].(map[string]any)["head_branch"] = push2
			c["actions_runs"] = []any{stagingActionsRun(101, push2, stagingChecksSuite)}
			r["staging_checks"] = []any{"ci-ok", "lint"}
			c["statuses"] = []any{stagingStatus(75, "lint", "success", stagingChecksSHA)}
		}, 3, "listed check lint cannot be told from an earlier push's" + at +
			": run 101 is push 2 of its staging, and a single run's record holds no time of that push; the window (--ref-prefix) reads it from the journal"},
		{"a later push's Actions checks count by their branch", func(r, c map[string]any) {
			r["run"].(map[string]any)["head_branch"] = push2
			c["actions_runs"] = []any{stagingActionsRun(101, push2, stagingChecksSuite), stagingActionsRun(100, stagingChecksBranch, 6)}
			appendRun(c, inSuite(stagingCheckRun(5, "ci-ok", 15368, "completed", "failure"), 6))
		}, 0, "listed checks" + at + ": ci-ok"},
		{"the Actions runs at the commit were not read", func(_, c map[string]any) { delete(c, "actions_runs") }, 3,
			"the checks" + at + " were not read, so the verdict of spec R21 is unread: the record lacks the rules, the check runs, the statuses or the Actions runs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeStagingChecksRecord(t, tc.edit)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--from-file", path}, &stdout, &stderr)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// stagingChecksHandler serves the default branch, its rules, and the check runs, statuses and
// Actions runs at the staging commit from checks, and the rest of the staging read from the fixture.
func stagingChecksHandler(t *testing.T, fixture stagingRecord, checks map[string]any) http.HandlerFunc {
	t.Helper()
	rest := stagingLiveHandler(t, fixture)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/widgets":
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": "acme/widgets", "default_branch": checks["branch"]})
		case "/repos/acme/widgets/rules/branches/main":
			_ = json.NewEncoder(w).Encode(checks["rules"])
		case "/repos/acme/widgets/commits/" + stagingChecksSHA + "/check-runs":
			runs := checks["check_runs"].([]any)
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
		case "/repos/acme/widgets/commits/" + stagingChecksSHA + "/statuses":
			_ = json.NewEncoder(w).Encode(checks["statuses"])
		case "/repos/acme/widgets/actions/runs":
			if r.URL.Query().Get("head_sha") != stagingChecksSHA || r.URL.Query().Get("branch") != "" {
				t.Errorf("Actions runs read as %s", r.URL.RawQuery)
			}
			runs := checks["actions_runs"].([]any)
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "workflow_runs": runs})
		default:
			rest(w, r)
		}
	}
}

// TestStagingLiveReadRecordsTheListedChecks: a live read takes the deployment's list from
// --staging-check and its wait for a listed check from --check-wait (the bot's
// DISPATCH_MERGE_BOT_CHECK_WAIT, 10 minutes by default), records both with the default branch's
// rules, the check runs, statuses and Actions runs at the staging commit and the time it read them,
// and its replay gives the same verdict. --staging-check refuses a check that Dispatch posts itself
// and a name given twice; --check-wait refuses a wait the bot refuses, none or half its stall bound
// (30 minutes) or more; a replay refuses a --check-wait that differs from the recorded one.
func TestStagingLiveReadRecordsTheListedChecks(t *testing.T) {
	t.Parallel()
	fixture := readFixture[stagingRecord](t, "staging", "synthetic-pass")
	checks := stagingChecksBase()
	appendRule(checks, "lint", 15368)
	server := httptest.NewServer(stagingChecksHandler(t, fixture, checks))
	t.Cleanup(server.Close)
	live := append([]string{"staging", "--actions-config", "testdata/staging/actions.json", "--shared-cache", "required", "--repo", "acme/widgets",
		"--run", "101", "--sha", stagingChecksSHA, "--github-api", server.URL}, legionBotFlags()...)
	at := " at staging commit " + stagingChecksSHA
	for _, tc := range []struct {
		name  string
		flags []string
		code  int
		want  string
	}{
		{"the default list names the absent lint", nil, 1, "listed check lint is absent" + at},
		{"the deployment's list", []string{"--staging-check", "ci-ok"}, 0, "listed checks" + at + ": ci-ok"},
		{"a check Dispatch posts", []string{"--staging-check", "merge-bot"}, 2, "--staging-check merge-bot: Dispatch posts that check itself"},
		{"a name given twice", []string{"--staging-check", "ci-ok", "--staging-check", "ci-ok"}, 2, "--staging-check ci-ok is given twice"},
		{"the deployment's wait", []string{"--check-wait", "14m"}, 1, "listed check lint is absent" + at},
		{"a wait of half the stall bound", []string{"--check-wait", "15m"}, 2, "--check-wait 15m: the wait must be above zero and shorter than 15m0s"},
		{"no wait", []string{"--check-wait", "0s"}, 2, "--check-wait 0s: the wait must be above zero and shorter than 15m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := filepath.Join(t.TempDir(), "staging.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append(append(append([]string{}, live...), tc.flags...), "--record", record), &stdout, &stderr)
			text := stdout.String() + stderr.String()
			if tc.code == 2 {
				// A usage error prints the command's usage, whose exit status line names PASS.
				if code != 2 || !strings.Contains(text, tc.want) {
					t.Fatalf("exit %d: %s; want a usage error (exit 2) naming %q", code, text, tc.want)
				}
				return
			}
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, text)
			stdout.Reset()
			stderr.Reset()
			replay := run(t.Context(), []string{"staging", "--from-file", record}, &stdout, &stderr)
			if replay != code || !strings.Contains(stdout.String()+stderr.String(), tc.want) {
				t.Fatalf("replay exit %d: %s%s; want the live verdict, exit %d with %q", replay, &stdout, &stderr, code, tc.want)
			}
			var recorded struct {
				CheckWait string `json:"check_wait"`
				Checks    struct {
					ReadAt      *time.Time `json:"read_at"`
					ActionsRuns []any      `json:"actions_runs"`
				} `json:"checks"`
			}
			data, err := os.ReadFile(record)
			if err == nil {
				err = json.Unmarshal(data, &recorded)
			}
			wait := "10m0s"
			if slices.Contains(tc.flags, "--check-wait") {
				wait = "14m0s"
			}
			switch {
			case err != nil:
				t.Fatal(err)
			case recorded.CheckWait != wait:
				t.Errorf("recorded check_wait %q, want %q", recorded.CheckWait, wait)
			case recorded.Checks.ReadAt == nil || recorded.Checks.ReadAt.IsZero():
				t.Errorf("the record holds no time of the read of the checks")
			case len(recorded.Checks.ActionsRuns) != 1:
				t.Errorf("recorded Actions runs %v, want the staging run's", recorded.Checks.ActionsRuns)
			}
			stdout.Reset()
			stderr.Reset()
			other := run(t.Context(), []string{"staging", "--from-file", record, "--check-wait", "12m"}, &stdout, &stderr)
			if text := stdout.String() + stderr.String(); other != 3 || !strings.Contains(text, "--check-wait 12m0s differs from the recorded wait "+wait) {
				t.Fatalf("replay with another --check-wait: exit %d: %s; want UNKNOWN naming the recorded wait", other, text)
			}
		})
	}
}

// windowRepushUnread is the UNKNOWN line of push 1 of the window fixture's staging S2, which push 2
// followed, where the journal records no cancel of push 1: why the bot tested the commit again is
// unread.
var windowRepushUnread = "UNKNOWN: the journal records no cancel of push 1 of staging " + windowS2 +
	", so why the bot tested its commit again is unread"

// windowRepushLine says whether an output line is a FAIL or UNKNOWN of the judgment of a push that
// another push of its staging followed: why and when the bot tested the commit again.
func windowRepushLine(line string) bool {
	return (strings.HasPrefix(line, "FAIL: ") || strings.HasPrefix(line, "UNKNOWN: ")) &&
		(strings.Contains(line, " tested its commit again") || strings.Contains(line, " again after push "))
}

// windowFindings splits a window's output into the lines of its re-pushed pushes
// (windowRepushLine) and its other FAIL and UNKNOWN lines.
func windowFindings(text string) (fails, unknowns, repushes []string) {
	for _, line := range strings.Split(text, "\n") {
		switch {
		case windowRepushLine(line):
			repushes = append(repushes, line)
		case strings.HasPrefix(line, "FAIL: "):
			fails = append(fails, line)
		case strings.HasPrefix(line, "UNKNOWN: "):
			unknowns = append(unknowns, line)
		}
	}
	return fails, unknowns, repushes
}

// checkWindowResult is checkResult for a window of the window fixture. A case that gives a staging
// a later push with no cancel of the earlier one gives the earlier push's UNKNOWN
// (windowRepushLine) beside its own finding, which, unless a failure decides, makes the exit 3. So
// where the output holds such a line and exits 3, the check takes the exit the other lines give, as
// main.go does (an UNKNOWN 3, else a FAIL 1, else 0), and holds it and the output to tc as
// checkResult does. A PASS line is absent then, so tc.fault "PASS..." is not looked for.
func checkWindowResult(t *testing.T, tc fixtureCase, code int, text string) {
	t.Helper()
	fails, unknowns, repushes := windowFindings(text)
	if len(repushes) == 0 || code == 1 {
		checkResult(t, tc, code, text)
		return
	}
	if code != 3 || strings.Contains(text, "PASS") {
		t.Fatalf("exit = %d, want 3 with no PASS beside the UNKNOWN of each re-pushed push: %s", code, text)
	}
	others := 0
	switch {
	case len(unknowns) > 0:
		others = 3
	case len(fails) > 0:
		others = 1
	}
	if others != tc.code {
		t.Fatalf("exit 3 with %d lines of re-pushed pushes, and the other lines give exit %d, want %d: %s", len(repushes), others, tc.code, text)
	}
	if tc.fault != "" && !strings.HasPrefix(tc.fault, "PASS") && !strings.Contains(text, tc.fault) {
		t.Errorf("output does not name %q: %s", tc.fault, text)
	}
}

// TestStagingWindowJudgesEachRepushByItsCancel: where the bot pushed a staging again, the journal
// records how the earlier push ended: its cancel, each lost work with the time the bot recorded it,
// and the time the bot saw the push's run complete (completed_at). The bot tests the commit again
// only once it recorded the push's lost work (#20564 mergebot cancelStaging). A lost work that is a
// listed check, absent or still running at that time, is a check the bot waited for, and the bot
// records it only once that wait ended (githubGroupTester.step): twice the check wait after the
// run's completion, the earlier of GitHub's end of the run (after the send) and the bot's sight of
// it; with no completion, after the start grace and twice the wait from the send for a run the bot
// did not see, or at the push's test limit. Before the earliest end that is a FAIL, and before the
// latest an UNKNOWN. A check that had ended, and any other work (the run's start, a job or the run's
// end), needs no wait. A push with no cancel leaves the cause unread. The window takes --check-wait
// as a single run's record does. The fixture's staging S2 sent push 1 at 02:01:05; GitHub ended its
// run 9002 at 02:03, where ci failed, and the bot saw the end at 02:04, recorded ci lost at 02:09:59
// and pushed again at 02:10.
func TestStagingWindowJudgesEachRepushByItsCancel(t *testing.T) {
	t.Parallel()
	type lostWork struct{ work, at string }
	// lostAt gives S2's push 1 the completion completedAt (none where empty) and the lost works, and
	// the record the check wait wait (none where empty).
	lostAt := func(completedAt, wait string, works ...lostWork) func(record map[string]any) {
		return func(record map[string]any) {
			if wait != "" {
				record["check_wait"] = wait
			}
			push := windowJournalOf(t, record, windowS2)["pushes"].([]any)[0].(map[string]any)
			delete(push, "completed_at")
			if completedAt != "" {
				push["completed_at"] = completedAt
			}
			list := []any{}
			for _, w := range works {
				list = append(list, map[string]any{"work": w.work, "run": 9002, "observed_at": w.at})
			}
			push["cancel"] = map[string]any{"reason": "outside_cancel", "named": nil, "works": list}
		}
	}
	attempt2 := func(edit func(record map[string]any)) func(record map[string]any) {
		return func(record map[string]any) {
			edit(record)
			windowRunMap(t, record, 9002)["run"].(map[string]any)["run_attempt"] = 2
		}
	}
	lintListed := func(checks map[int64]map[string]any) {
		checks[9002]["rules"] = stagingRules("ci", 15368, "lint", 15368)
	}
	const completed = "2026-12-20T02:04:00Z"
	again := "the bot tested the commit of staging " + windowS2 + " again after push 1"
	early := "FAIL: " + again + " before its wait for listed check lint ended: it recorded the check as lost at 2026-12-20T02:08:59Z, " +
		"and the wait ended at 2026-12-20T02:09:00Z, 6m0s after run 9002 completed at 2026-12-20T02:03:00Z"
	whether := "UNKNOWN: whether " + again + " only once its wait for listed check lint ended is unread: it recorded the check as lost at "
	githubEnd := ", and the journal records that the bot saw run 9002 end at " + completed + "; GitHub's end of the run, from which the bot waits " +
		"where it is earlier, is unread: run 9002's latest attempt is 2, so its updated_at may be a later attempt's"
	for _, tc := range []struct {
		name   string
		record func(record map[string]any)
		checks func(checks map[int64]map[string]any)
		flags  []string
		code   int
		want   []string
		others int
	}{
		{"the fixture's ci had failed when the bot recorded it lost", nil, nil, nil, 0, nil, 0},
		{"a listed check lost before the wait ended", lostAt(completed, "3m0s", lostWork{"lint", "2026-12-20T02:08:59Z"}), lintListed, nil, 1,
			[]string{early}, 0},
		{"a listed check lost as the wait ended", lostAt(completed, "3m0s", lostWork{"lint", "2026-12-20T02:09:00Z"}), lintListed, nil, 0, nil, 0},
		{"the bot saw the run end before GitHub's end", lostAt("2026-12-20T02:02:30Z", "3m0s", lostWork{"lint", "2026-12-20T02:08:45Z"}), lintListed, nil, 0, nil, 0},
		{"a listed check lost while it still ran", lostAt(completed, "3m0s", lostWork{"ci", "2026-12-20T02:08:59Z"}), func(checks map[int64]map[string]any) {
			checks[9002]["check_runs"].([]any)[0].(map[string]any)["completed_at"] = "2026-12-20T02:12:00Z"
		}, nil, 1, []string{"FAIL: " + again + " before its wait for listed check ci ended: it recorded the check as lost at 2026-12-20T02:08:59Z, " +
			"and the wait ended at 2026-12-20T02:09:00Z, 6m0s after run 9002 completed at 2026-12-20T02:03:00Z"}, 0},
		{"no cancel", func(record map[string]any) {
			delete(windowJournalOf(t, record, windowS2)["pushes"].([]any)[0].(map[string]any), "cancel")
		}, nil, nil, 3, []string{windowRepushUnread}, 0},
		{"lost work that is no listed check", lostAt(completed, "3m0s", lostWork{"start", "2026-12-20T02:05:00Z"}, lostWork{"workflow (cancelled)", "2026-12-20T02:05:00Z"}),
			lintListed, nil, 0, nil, 0},
		{"no completion, lost before the wait for an unseen run ended", lostAt("", "3m0s", lostWork{"lint", "2026-12-20T02:10:00Z"}), lintListed, nil, 1,
			[]string{"FAIL: " + again + " before its wait for listed check lint ended: it recorded the check as lost at 2026-12-20T02:10:00Z, " +
				"and the wait ended no earlier than 2026-12-20T02:17:05Z, 16m0s after the push was sent at 2026-12-20T02:01:05Z, as the journal records no completion of its run"}, 0},
		{"no completion, lost before the test limit", lostAt("", "3m0s", lostWork{"lint", "2026-12-20T02:20:00Z"}), lintListed, nil, 3,
			[]string{whether + "2026-12-20T02:20:00Z, and the journal records no completion of the push's run, so the bot waited to 2026-12-20T02:17:05Z " +
				"if it did not see the run, or to the push's test limit at 2026-12-20T08:31:05Z"}, 0},
		{"no completion, lost at the test limit", lostAt("", "3m0s", lostWork{"lint", "2026-12-20T08:31:05Z"}), lintListed, nil, 0, nil, 0},
		{"GitHub's end of the run unread", attempt2(lostAt(completed, "3m0s", lostWork{"lint", "2026-12-20T02:08:00Z"})), lintListed, nil, 3,
			[]string{whether + "2026-12-20T02:08:00Z" + githubEnd}, 1},
		{"GitHub's end of the run unread, lost before the wait from the send ended", attempt2(lostAt(completed, "3m0s", lostWork{"lint", "2026-12-20T02:05:00Z"})), lintListed, nil, 3,
			[]string{"FAIL: " + again + " before its wait for listed check lint ended: it recorded the check as lost at 2026-12-20T02:05:00Z, " +
				"and the wait ended no earlier than 2026-12-20T02:07:05Z, 6m0s after the push was sent at 2026-12-20T02:01:05Z"}, 1},
		{"the checks read before the cancel", nil, func(checks map[int64]map[string]any) { checks[9002]["read_at"] = "2026-12-20T02:05:00Z" }, nil, 3,
			[]string{"UNKNOWN: whether " + again + " only once its wait for the listed checks ended is unread: it recorded \"ci\" as lost at 2026-12-20T02:09:59Z, " +
				"and whether that is a listed check it still waited for is unread: the checks at staging commit " + windowRedSHA +
				" were read at 2026-12-20T02:05:00Z, before the journal's time of push 1's cancel 2026-12-20T02:09:59Z"}, 0},
		{"a window record with no wait", lostAt(completed, "", lostWork{"lint", "2026-12-20T02:08:59Z"}), lintListed, nil, 3,
			[]string{whether + "2026-12-20T02:08:59Z, and the window record holds no check wait (--check-wait)"}, 0},
		{"a window record with no wait takes --check-wait", lostAt(completed, "", lostWork{"lint", "2026-12-20T02:08:59Z"}), lintListed, []string{"--check-wait", "3m"}, 1,
			[]string{early}, 0},
		{"a replay with another --check-wait", lostAt(completed, "3m0s", lostWork{"lint", "2026-12-20T02:09:00Z"}), lintListed, []string{"--check-wait", "4m"}, 3, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeWindowChecksRecordOf(t, tc.record, tc.checks)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", path}, tc.flags...), &stdout, &stderr)
			text := stdout.String() + stderr.String()
			fails, unknowns, repushes := windowFindings(text)
			if code != tc.code || len(fails)+len(unknowns) != tc.others || !slices.Equal(repushes, tc.want) {
				t.Fatalf("exit %d, FAIL %q, UNKNOWN %q, re-pushed %q: %s; want exit %d with %d other lines and the lines %q", code, fails, unknowns, repushes, text, tc.code, tc.others, tc.want)
			}
			if tc.code == 0 && !strings.Contains(text, "PASS: staging") {
				t.Errorf("pass not reported: %s", text)
			}
			if slices.Contains(tc.flags, "4m") && !strings.Contains(text, "--check-wait 4m0s differs from the recorded wait 3m0s") {
				t.Errorf("the replay does not refuse another wait: %s", text)
			}
		})
	}
}

// writeWindowChecksRecord writes the window fixture with the checks at each run's commit, read on
// 21 December: the rules require ci from GitHub Actions, and the run's ci job is the check run of
// that name in the run's check suite (the run's id), from the run's start to its end. edit changes
// the checks of a run, by its ID.
func writeWindowChecksRecord(t *testing.T, edit func(checks map[int64]map[string]any)) string {
	t.Helper()
	return writeWindowChecksRecordOf(t, nil, edit)
}

// writeWindowChecksRecordOf is writeWindowChecksRecord whose editRecord changes the record first:
// its runs and journal.
func writeWindowChecksRecordOf(t *testing.T, editRecord func(record map[string]any), edit func(checks map[int64]map[string]any)) string {
	t.Helper()
	record := readFixture[map[string]any](t, "staging", "window-pass")
	if editRecord != nil {
		editRecord(record)
	}
	checks := map[int64]map[string]any{}
	for _, rawPush := range record["pushes"].([]any) {
		for _, rawRun := range rawPush.(map[string]any)["runs"].([]any) {
			r := rawRun.(map[string]any)
			run := r["run"].(map[string]any)
			head, _ := run["head_sha"].(string)
			id, _ := run["id"].(float64)
			runs := []any{}
			for _, rawJob := range r["jobs"].([]any) {
				j := rawJob.(map[string]any)
				conclusion, _ := j["conclusion"].(string)
				status, _ := j["status"].(string)
				name, _ := j["name"].(string)
				jobID, _ := j["id"].(float64)
				started, _ := run["created_at"].(string)
				completed, _ := run["updated_at"].(string)
				runs = append(runs, windowCheckRun(int(jobID), name, head, 15368, int(id), status, conclusion, started, completed))
			}
			branch, _ := run["head_branch"].(string)
			c := map[string]any{"branch": "main", "rules": stagingRules("ci", 15368), "read_at": "2026-12-21T00:00:00Z", "check_runs": runs,
				"statuses": []any{}, "actions_runs": []any{windowActionsRun(int(id), branch, head)}}
			r["checks"] = c
			checks[int64(id)] = c
		}
	}
	if edit != nil {
		edit(checks)
	}
	b, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "window.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// windowCheckRun is a check run at sha as GitHub gives it, in check suite suite, started at started
// and, where it has a conclusion, completed at completed.
func windowCheckRun(id int, name, sha string, app, suite int, status, conclusion, started, completed string) map[string]any {
	run := map[string]any{"id": id, "name": name, "head_sha": sha, "status": status, "app": map[string]any{"id": app},
		"check_suite": map[string]any{"id": suite}, "started_at": started}
	if conclusion != "" {
		run["conclusion"], run["completed_at"] = conclusion, completed
	}
	return run
}

// windowActionsRun is the window run id at sha as GitHub's list of the Actions runs at a commit
// gives it: on branch, with its id for its check suite.
func windowActionsRun(id int, branch, sha string) map[string]any {
	return map[string]any{"id": id, "head_branch": branch, "head_sha": sha, "check_suite_id": id}
}

// TestStagingWindowComparesTheJournalVerdictWithTheListedChecks: in a window, the verdict the bot's
// journal records for a staging that a run gives is compared with spec R21's reading at the commit
// of the run the staging ended on, not with the run's ci job: the checks as they stood at the
// journal's time of the verdict (tested_at for a pass, else ended_at), by each check run's start
// and end and each status's time, where the checks were read after that time. S1 passed at 01:40
// on run 9001, whose ci ran from 01:01:07 to 01:35.
func TestStagingWindowComparesTheJournalVerdictWithTheListedChecks(t *testing.T) {
	t.Parallel()
	red := strings.Repeat("a2", 20)
	for _, tc := range []struct {
		name string
		edit func(checks map[int64]map[string]any)
		code int
		want string
	}{
		{"the window's checks agree with its verdicts", nil, 0, "verdicts: passed 1, splits 1"},
		{"a passed staging whose other listed check failed", func(checks map[int64]map[string]any) {
			appendRule(checks[9001], "security-scan", 4242)
			appendRun(checks[9001], windowCheckRun(90, "security-scan", windowSHA, 4242, 1, "completed", "failure", "2026-12-20T01:02:00Z", "2026-12-20T01:30:00Z"))
		}, 1, "the journal records staging " + windowS1 + "'s verdict passed, but run 9001's commit has no pass by its listed checks: " +
			"listed check security-scan failed at staging commit " + windowSHA},
		{"a split staging whose listed checks passed", func(checks map[int64]map[string]any) {
			checks[9003]["rules"] = stagingRules("lint", 15368)
			checks[9003]["check_runs"] = []any{windowCheckRun(93, "lint", red, 15368, 9003, "completed", "success", "2026-12-20T02:11:00Z", "2026-12-20T02:40:00Z")}
		}, 1, "the journal records staging " + windowS2 + "'s verdict splits, but every listed check passed at run 9003's commit " + red},
		{"a passed staging whose listed check still runs", func(checks map[int64]map[string]any) {
			check := checks[9001]["check_runs"].([]any)[0].(map[string]any)
			check["status"] = "in_progress"
			delete(check, "conclusion")
			delete(check, "completed_at")
		}, 1, "the journal records staging " + windowS1 + "'s verdict passed, but run 9001's commit has no pass by its listed checks: " +
			"listed check ci still runs at staging commit " + windowSHA + ": check run 79001 of App 15368 is in_progress"},
		{"a passed staging whose listed check ended after its verdict", func(checks map[int64]map[string]any) {
			checks[9001]["check_runs"].([]any)[0].(map[string]any)["completed_at"] = "2026-12-20T01:45:00Z"
		}, 1, "the journal records staging " + windowS1 + "'s verdict passed, but run 9001's commit has no pass by its listed checks: " +
			"listed check ci had not ended by 2026-12-20T01:40:00Z at staging commit " + windowSHA + ": check run 79001 of App 15368 completed at 2026-12-20T01:45:00Z"},
		{"a passed staging whose listed check started after its verdict", func(checks map[int64]map[string]any) {
			check := checks[9001]["check_runs"].([]any)[0].(map[string]any)
			check["started_at"], check["completed_at"] = "2026-12-20T01:41:00Z", "2026-12-20T01:45:00Z"
		}, 1, "the journal records staging " + windowS1 + "'s verdict passed, but run 9001's commit has no pass by its listed checks: " +
			"listed check ci is absent at staging commit " + windowSHA + " by 2026-12-20T01:40:00Z"},
		{"a re-run after the verdict does not count", func(checks map[int64]map[string]any) {
			appendRun(checks[9001], windowCheckRun(80001, "ci", windowSHA, 15368, 9001, "completed", "failure", "2026-12-20T02:00:00Z", "2026-12-20T02:10:00Z"))
		}, 0, "verdicts: passed 1, splits 1"},
		{"the checks were read before the verdict", func(checks map[int64]map[string]any) {
			checks[9001]["read_at"] = "2026-12-20T01:00:00Z"
		}, 3, "the verdict of staging " + windowS1 + " is unread at run 9001's commit: the checks at staging commit " + windowSHA +
			" were read at 2026-12-20T01:00:00Z, before the journal's time of the verdict 2026-12-20T01:40:00Z"},
		{"a record without the time of its read", func(checks map[int64]map[string]any) {
			delete(checks[9001], "read_at")
		}, 3, "the verdict of staging " + windowS1 + " is unread at run 9001's commit: the record holds no time of the read of the checks at staging commit " + windowSHA},
		{"a check run without its start time", func(checks map[int64]map[string]any) {
			delete(checks[9001]["check_runs"].([]any)[0].(map[string]any), "started_at")
		}, 3, "the verdict of staging " + windowS1 + " is unread at run 9001's commit: the checks at staging commit " + windowSHA +
			" at the journal's time of the verdict 2026-12-20T01:40:00Z are unread: check run 79001 records no start time"},
		{"a passed staging whose listed check ran on another commit", func(checks map[int64]map[string]any) {
			for _, raw := range checks[9001]["check_runs"].([]any) {
				raw.(map[string]any)["head_sha"] = stagingOtherSHA
			}
		}, 1, "the journal records staging " + windowS1 + "'s verdict passed, but run 9001's commit has no pass by its listed checks: " +
			"listed check ci is absent at staging commit " + windowSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeWindowChecksRecord(t, tc.edit)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", path}, &stdout, &stderr)
			checkWindowResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// TestStagingWindowJudgesAPassAtItsTestedAt: a passed or lands verdict is judged at the journal's
// tested_at, the time the bot stored the verdict, not at ended_at, which the end of the landing
// sets in land mode. A pass with no tested_at has no time to be judged at. S1 passed at 01:40 on
// run 9001, whose ci ran from 01:01:07 to 01:35; here its landing ended at 01:55. S2's run 9003
// ran ci from 02:10:07 to 02:40, and ci failed.
func TestStagingWindowJudgesAPassAtItsTestedAt(t *testing.T) {
	t.Parallel()
	ended := func(id, endedAt, testedAt, verdict string) func(record map[string]any) {
		return func(record map[string]any) {
			s := windowJournalOf(t, record, id)
			s["ended_at"], s["verdict"] = endedAt, verdict
			delete(s, "tested_at")
			if testedAt != "" {
				s["tested_at"] = testedAt
			}
		}
	}
	ciEnds := func(id int64, at string) func(checks map[int64]map[string]any) {
		return func(checks map[int64]map[string]any) {
			checks[id]["check_runs"].([]any)[0].(map[string]any)["completed_at"] = at
		}
	}
	for _, tc := range []struct {
		name   string
		record func(record map[string]any)
		checks func(checks map[int64]map[string]any)
		code   int
		want   string
	}{
		{"a pass whose landing ended later", ended(windowS1, "2026-12-20T01:55:00Z", "2026-12-20T01:40:00Z", "passed"), nil, 0, "verdicts: passed 1, splits 1"},
		{"a pass while a listed check still ran", ended(windowS1, "2026-12-20T01:55:00Z", "2026-12-20T01:40:00Z", "passed"), ciEnds(9001, "2026-12-20T01:50:00Z"), 1,
			"the journal records staging " + windowS1 + "'s verdict passed, but run 9001's commit has no pass by its listed checks: " +
				"listed check ci had not ended by 2026-12-20T01:40:00Z at staging commit " + windowSHA + ": check run 79001 of App 15368 completed at 2026-12-20T01:50:00Z"},
		{"a pass with no tested_at", ended(windowS1, "2026-12-20T01:55:00Z", "", "passed"), nil, 3,
			"the verdict of staging " + windowS1 + " is unread at run 9001's commit: the journal records no time of the pass (tested_at)"},
		{"a group that lands once its failed check ended", ended(windowS2, "2026-12-20T03:30:00Z", "2026-12-20T02:45:00Z", "lands"), nil, 0, "verdicts: lands 1, passed 1"},
		{"a group that lands while its listed check still ran", ended(windowS2, "2026-12-20T03:30:00Z", "2026-12-20T02:45:00Z", "lands"), ciEnds(9003, "2026-12-20T03:00:00Z"), 1,
			"the journal records staging " + windowS2 + "'s verdict lands, but no listed check failed at run 9003's commit " + windowRedSHA +
				": listed check ci had not ended by 2026-12-20T02:45:00Z"},
		{"a group that lands with no tested_at", ended(windowS2, "2026-12-20T03:30:00Z", "", "lands"), nil, 3,
			"the verdict of staging " + windowS2 + " is unread at run 9003's commit: the journal records no time of the pass (tested_at)"},
		{"a split judged at its end", ended(windowS2, "2026-12-20T02:50:00Z", "", "splits"), ciEnds(9003, "2026-12-20T02:55:00Z"), 1,
			"the journal records staging " + windowS2 + "'s verdict splits, but no listed check failed at run 9003's commit " + windowRedSHA +
				": listed check ci had not ended by 2026-12-20T02:50:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeWindowChecksRecordOf(t, tc.record, tc.checks)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", path}, &stdout, &stderr)
			checkWindowResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// windowRunMap is the run id's entry of a window record read as JSON: the run, its jobs and its
// checks.
func windowRunMap(t *testing.T, record map[string]any, id float64) map[string]any {
	t.Helper()
	for _, rawPush := range record["pushes"].([]any) {
		for _, rawRun := range rawPush.(map[string]any)["runs"].([]any) {
			if r := rawRun.(map[string]any); r["run"].(map[string]any)["id"] == id {
				return r
			}
		}
	}
	t.Fatalf("the window record holds no run %v", id)
	return nil
}

// windowJournalOf is staging id's row in a window record's journal.
func windowJournalOf(t *testing.T, record map[string]any, id string) map[string]any {
	t.Helper()
	for _, raw := range record["journal"].([]any) {
		if s := raw.(map[string]any); s["id"] == id {
			return s
		}
	}
	t.Fatalf("the window record's journal holds no staging %s", id)
	return nil
}

// TestStagingWindowFailedVerdictNeedsAFailedListedCheck: in a window, a verdict of a failed group
// (lands, leaves, splits or unknown) needs a listed check that failed at the commit of the run the
// staging ended on. A listed check that is absent or ended with no result, or a list none of whose
// checks ended with success, is no failure: the bot gives such a run no result (#20564
// mergebot.judgeStagingChecks), and no result does not send a pull request out of its group or
// split it. Such a verdict is a FAIL, as is one beside a listed check that still runs, since the bot
// gives a verdict only once it waits for no listed check. The bot's one failure without a failed
// check is a run that ended at a job's time limit: cancelled, with a job
// timed_out, where no listed check still runs and not every one passed (mergebot
// judgeStagingChecksRun's stored timeout). The checks are those of the push the staging ended on, as
// they stood at the journal's time of the verdict (mergebot.pushChecks): staging S2 ended with
// splits at 02:50 on run 9003, of its second push, intended at 02:10, and the rules require ci and
// lint from GitHub Actions at its commit. A check still running then, or one that failed only later,
// is no failure the bot saw; an Actions check of the first push's branch (run 9002), and another
// App's check or a status from before the second push, are not the push's.
func TestStagingWindowFailedVerdictNeedsAFailedListedCheck(t *testing.T) {
	t.Parallel()
	at := " at staging commit " + windowRedSHA
	noFailure := func(verdict string) string {
		return "the journal records staging " + windowS2 + "'s verdict " + verdict + ", but no listed check failed at run 9003's commit " + windowRedSHA + ": "
	}
	const push1 = "automation/merge-bot/" + windowS2 + "/1"
	const push2 = "automation/merge-bot/" + windowS2 + "/2"
	// checksAt9003 sets the ci and lint check runs at S2's commit, in run 9003's check suite from
	// 02:11 to 02:40; an empty conclusion leaves the check out, and "in_progress" leaves it running.
	checksAt9003 := func(ci, lint string) func(checks map[int64]map[string]any) {
		return func(checks map[int64]map[string]any) {
			checks[9003]["rules"] = stagingRules("ci", 15368, "lint", 15368)
			checks[9003]["actions_runs"] = []any{windowActionsRun(9002, push1, windowRedSHA), windowActionsRun(9003, push2, windowRedSHA)}
			runs := []any{}
			for _, check := range []struct {
				id               int
				name, conclusion string
			}{{79003, "ci", ci}, {93, "lint", lint}} {
				switch check.conclusion {
				case "":
				case "in_progress":
					runs = append(runs, windowCheckRun(check.id, check.name, windowRedSHA, 15368, 9003, "in_progress", "", "2026-12-20T02:11:00Z", ""))
				default:
					runs = append(runs, windowCheckRun(check.id, check.name, windowRedSHA, 15368, 9003, "completed", check.conclusion, "2026-12-20T02:11:00Z", "2026-12-20T02:40:00Z"))
				}
			}
			checks[9003]["check_runs"] = runs
		}
	}
	// and applies edit to the checks at S2's commit after checksAt9003.
	and := func(first func(checks map[int64]map[string]any), edit func(c map[string]any)) func(checks map[int64]map[string]any) {
		return func(checks map[int64]map[string]any) {
			first(checks)
			edit(checks[9003])
		}
	}
	statusAt := func(context, state, at string) map[string]any {
		status := stagingStatus(95, context, state, windowRedSHA)
		status["created_at"] = at
		return status
	}
	verdict := func(v string) func(record map[string]any) {
		return func(record map[string]any) {
			s := windowJournalOf(t, record, windowS2)
			s["verdict"] = v
			if v == "lands" {
				s["tested_at"] = s["ended_at"]
			}
		}
	}
	for _, tc := range []struct {
		name   string
		record func(record map[string]any)
		checks func(checks map[int64]map[string]any)
		code   int
		want   string
	}{
		{"ci failed and lint passed", nil, checksAt9003("failure", "success"), 0, "verdicts: passed 1, splits 1"},
		{"both passed", nil, checksAt9003("success", "success"), 1,
			"the journal records staging " + windowS2 + "'s verdict splits, but every listed check passed at run 9003's commit " + windowRedSHA},
		{"ci passed and lint absent", nil, checksAt9003("success", ""), 1, noFailure("splits") + "listed check lint is absent" + at},
		{"ci passed and lint cancelled", nil, checksAt9003("success", "cancelled"), 1, noFailure("splits") + "listed check lint ended with no result" + at},
		{"ci and lint both skipped", nil, checksAt9003("skipped", "skipped"), 1, noFailure("splits") + "no listed check ended with success" + at},
		{"a group that lands with lint absent", verdict("lands"), checksAt9003("success", ""), 1, noFailure("lands") + "listed check lint is absent" + at},
		{"a group that leaves with lint cancelled", verdict("leaves"), checksAt9003("success", "cancelled"), 1, noFailure("leaves") + "listed check lint ended with no result" + at},
		{"an unknown cause with both skipped", verdict("unknown"), checksAt9003("skipped", "skipped"), 1, noFailure("unknown") + "no listed check ended with success" + at},
		{"ci passed and lint still runs", nil, checksAt9003("success", "in_progress"), 1, noFailure("splits") + "listed check lint still runs" + at},
		{"lint failed after the verdict", nil, and(checksAt9003("success", "failure"), func(c map[string]any) {
			c["check_runs"].([]any)[1].(map[string]any)["completed_at"] = "2026-12-20T02:55:00Z"
		}), 1, noFailure("splits") + "listed check lint had not ended by 2026-12-20T02:50:00Z" + at + ": check run 93 of App 15368 completed at 2026-12-20T02:55:00Z"},
		{"the failed ci ran for the first push", nil, and(checksAt9003("", "success"), func(c map[string]any) {
			appendRun(c, windowCheckRun(79002, "ci", windowRedSHA, 15368, 9002, "completed", "failure", "2026-12-20T02:01:10Z", "2026-12-20T02:03:00Z"))
		}), 1, noFailure("splits") + "listed check ci is absent" + at},
		{"a later re-run of the first push's ci", nil, and(checksAt9003("failure", "success"), func(c map[string]any) {
			appendRun(c, windowCheckRun(79004, "ci", windowRedSHA, 15368, 9002, "completed", "success", "2026-12-20T02:45:00Z", "2026-12-20T02:46:00Z"))
		}), 0, "verdicts: passed 1, splits 1"},
		{"another App's failure from before the push", nil, and(checksAt9003("success", "success"), func(c map[string]any) {
			appendRule(c, "security-scan", 4242)
			appendRun(c, windowCheckRun(90, "security-scan", windowRedSHA, 4242, 1, "completed", "failure", "2026-12-20T02:05:00Z", "2026-12-20T02:06:00Z"))
		}), 1, noFailure("splits") + "listed check security-scan is absent" + at},
		{"another App's failure for the push", nil, and(checksAt9003("success", "success"), func(c map[string]any) {
			appendRule(c, "security-scan", 4242)
			appendRun(c, windowCheckRun(90, "security-scan", windowRedSHA, 4242, 1, "completed", "failure", "2026-12-20T02:20:00Z", "2026-12-20T02:30:00Z"))
		}), 0, "verdicts: passed 1, splits 1"},
		{"a failed status from before the push", nil, and(checksAt9003("success", "success"), func(c map[string]any) {
			appendRule(c, "legacy", 0)
			c["statuses"] = []any{statusAt("legacy", "failure", "2026-12-20T02:05:00Z")}
		}), 1, noFailure("splits") + "listed check legacy is absent" + at},
		{"a failed status set for the push", nil, and(checksAt9003("success", "success"), func(c map[string]any) {
			appendRule(c, "legacy", 0)
			c["statuses"] = []any{statusAt("legacy", "failure", "2026-12-20T02:20:00Z")}
		}), 0, "verdicts: passed 1, splits 1"},
		{"the run ended at a job's time limit", func(record map[string]any) {
			r := windowRunMap(t, record, 9003)
			r["run"].(map[string]any)["conclusion"] = "cancelled"
			r["jobs"].([]any)[0].(map[string]any)["conclusion"] = "timed_out"
		}, func(checks map[int64]map[string]any) {
			checksAt9003("timed_out", "cancelled")(checks)
			checks[9003]["rules"] = stagingRules("lint", 15368)
		}, 0, "verdicts: passed 1, splits 1"},
		{"a job's time limit does not explain a pass of every listed check", func(record map[string]any) {
			r := windowRunMap(t, record, 9003)
			r["run"].(map[string]any)["conclusion"] = "cancelled"
			r["jobs"].([]any)[0].(map[string]any)["conclusion"] = "timed_out"
		}, func(checks map[int64]map[string]any) {
			checksAt9003("timed_out", "success")(checks)
			checks[9003]["rules"] = stagingRules("lint", 15368)
		}, 1, "the journal records staging " + windowS2 + "'s verdict splits, but every listed check passed at run 9003's commit " + windowRedSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeWindowChecksRecordOf(t, tc.record, tc.checks)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", path}, &stdout, &stderr)
			checkWindowResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// windowRulesetVersion is a version of a ruleset on the default branch as GitHub's ruleset history
// gives it: made at at, and requiring checks as stagingRules takes them.
func windowRulesetVersion(id int, at string, checks ...any) map[string]any {
	return map[string]any{"version_id": id, "updated_at": at, "state": map[string]any{"target": "branch", "enforcement": "active",
		"conditions": map[string]any{"ref_name": map[string]any{"include": []any{"~DEFAULT_BRANCH"}, "exclude": []any{}}},
		"rules":      stagingRules(checks...)}}
}

// windowRulesetOf is ruleset id of the repository as the window reads it: made at created, last
// changed at updated, with the versions of its history the window needs.
func windowRulesetOf(id int, created, updated string, versions ...map[string]any) map[string]any {
	list := make([]any, len(versions))
	for i, v := range versions {
		list[i] = v
	}
	return map[string]any{"id": id, "source_type": "Repository", "source": "acme/widgets", "created_at": created, "updated_at": updated, "versions": list}
}

// TestStagingWindowJudgesByTheRulesInForceAtTheVerdict: in a window, the checks of the list are the
// checks the default branch's rules required at the journal's time of the verdict, not at the
// read. The window records each ruleset of the repository as GitHub lists it, with the versions of
// its history from the one in force at the window's start on. Where no ruleset changed after the
// verdict, the rules as read are those rules; else each ruleset's version in force then counts. S1
// passed at 01:40 on run 9001, whose ci passed; S2 split at 02:50 on run 9003, whose ci failed.
func TestStagingWindowJudgesByTheRulesInForceAtTheVerdict(t *testing.T) {
	t.Parallel()
	const made = "2026-12-01T00:00:00Z"
	const later = "2026-12-20T03:00:00Z"
	rulesets := func(sets ...map[string]any) func(record map[string]any) {
		return func(record map[string]any) {
			list := make([]any, len(sets))
			for i, s := range sets {
				list[i] = s
			}
			record["rulesets"] = list
		}
	}
	// readRules sets the rules as read at each run's commit.
	readRules := func(checks ...any) func(c map[int64]map[string]any) {
		return func(c map[int64]map[string]any) {
			for _, checksAt := range c {
				checksAt["rules"] = stagingRules(checks...)
			}
		}
	}
	unread := "the verdict of staging " + windowS1 + " is unread at run 9001's commit: the rules in force at 2026-12-20T01:40:00Z are unread: "
	for _, tc := range []struct {
		name   string
		record func(record map[string]any)
		checks func(c map[int64]map[string]any)
		code   int
		want   string
	}{
		{"no ruleset changed after the verdict", nil, nil, 0, "verdicts: passed 1, splits 1"},
		{"a check required only after the verdict", rulesets(windowRulesetOf(1, made, later,
			windowRulesetVersion(1, made, "ci", 15368), windowRulesetVersion(2, later, "ci", 15368, "lint", 15368))),
			readRules("ci", 15368, "lint", 15368), 0, "verdicts: passed 1, splits 1"},
		{"a check required at the verdict and no longer", rulesets(windowRulesetOf(1, made, later,
			windowRulesetVersion(1, made, "ci", 15368, "lint", 15368), windowRulesetVersion(2, later, "ci", 15368))),
			readRules("ci", 15368), 1, "the journal records staging " + windowS1 + "'s verdict passed, but run 9001's commit has no pass by its listed checks: " +
				"listed check lint is absent at staging commit " + windowSHA + " by 2026-12-20T01:40:00Z"},
		{"a ruleset made after the verdict", rulesets(windowRulesetOf(1, made, made, windowRulesetVersion(1, made, "ci", 15368)),
			windowRulesetOf(2, later, later, windowRulesetVersion(1, later, "lint", 15368))),
			readRules("ci", 15368, "lint", 15368), 0, "verdicts: passed 1, splits 1"},
		{"the rulesets were not read", func(record map[string]any) { delete(record, "rulesets") }, nil, 3,
			unread + "the record holds no rulesets of the repository"},
		{"the read of the rulesets failed", func(record map[string]any) {
			delete(record, "rulesets")
			record["rulesets_error"] = "GitHub GET /repos/acme/widgets/rulesets: HTTP 403"
		}, nil, 3, unread + "GitHub GET /repos/acme/widgets/rulesets: HTTP 403"},
		{"no version in force at the verdict", rulesets(windowRulesetOf(1, made, later, windowRulesetVersion(2, later, "ci", 15368))), nil, 3,
			unread + "ruleset 1 was made at 2026-12-01T00:00:00Z, and the record holds no version of it in force then"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeWindowChecksRecordOf(t, tc.record, tc.checks)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"staging", "--actions-config", "testdata/staging/actions.json", "--from-file", path}, &stdout, &stderr)
			checkWindowResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// newStagingServer serves a staging live read: handler's run, with the spec R21 reads that
// stagingChecksStandIn answers from the jobs handler serves.
func newStagingServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	return httptest.NewServer(stagingChecksStandIn(t, handler))
}

// stagingChecksOf is the checks GitHub gives at sha for run's jobs, read on 21 December: each job is
// a check run of GitHub Actions at its commit, in the run's check suite, which GitHub's list of the
// Actions runs at the commit gives on the run's branch, from the run's start to its end; and the
// rules require the run's verdict job, ci-ok, or ci where the run has no ci-ok, from GitHub Actions.
func stagingChecksOf(t *testing.T, jobs []job, sha string, run workflowRun) *stagingChecks {
	t.Helper()
	verdict := "ci-ok"
	if !slices.ContainsFunc(jobs, func(j job) bool { return j.Name == "ci-ok" }) && slices.ContainsFunc(jobs, func(j job) bool { return j.Name == "ci" }) {
		verdict = "ci"
	}
	checks := &stagingChecks{Branch: "main", ReadAt: new(time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)), Runs: []commitCheckRun{}, Statuses: []commitStatus{},
		ActionsRuns: []actionsRunAt{{ID: 1, HeadBranch: run.HeadBranch, HeadSHA: sha, CheckSuiteID: stagingChecksSuite}}}
	rules, err := json.Marshal(stagingRules(verdict, 15368))
	if err == nil {
		err = json.Unmarshal(rules, &checks.Rules)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		check := commitCheckRun{ID: j.ID, Name: j.Name, HeadSHA: sha, Status: j.Status, CheckSuite: &checkSuiteRef{ID: stagingChecksSuite}}
		check.App.ID = 15368
		if !run.CreatedAt.IsZero() {
			check.StartedAt = new(run.CreatedAt)
		}
		if j.Conclusion != "" {
			check.Conclusion = new(j.Conclusion)
			if !run.UpdatedAt.IsZero() {
				check.CompletedAt = new(run.UpdatedAt)
			}
		}
		checks.Runs = append(checks.Runs, check)
	}
	return checks
}

// stagingChecksStandIn answers the staging live read's spec R21 requests, the default branch, its
// rules and the check runs, statuses and Actions runs at the staging commit, as stagingChecksOf
// gives them for the jobs and the run inner served. The rest of the read
// goes to inner.
func stagingChecksStandIn(t *testing.T, inner http.Handler) http.Handler {
	var mu sync.Mutex
	var jobs []job
	var staged workflowRun
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		mu.Lock()
		served, servedRun := slices.Clone(jobs), staged
		mu.Unlock()
		reply := func(body any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
		}
		// pass serves the request from inner and hands its body to keep.
		pass := func(keep func(body []byte)) {
			recorder := httptest.NewRecorder()
			inner.ServeHTTP(recorder, r)
			keep(recorder.Body.Bytes())
			maps.Copy(w.Header(), recorder.Header())
			w.WriteHeader(recorder.Code)
			_, _ = w.Write(recorder.Body.Bytes())
		}
		switch {
		case len(parts) == 3 && parts[0] == "repos":
			reply(map[string]any{"full_name": parts[1] + "/" + parts[2], "default_branch": "main"})
		case len(parts) == 6 && parts[0] == "repos" && parts[3] == "rules" && parts[4] == "branches":
			reply(stagingChecksOf(t, served, "", workflowRun{}).Rules)
		case len(parts) == 6 && parts[0] == "repos" && parts[3] == "commits" && parts[5] == "check-runs":
			runs := stagingChecksOf(t, served, parts[4], servedRun).Runs
			reply(map[string]any{"total_count": len(runs), "check_runs": runs})
		case len(parts) == 6 && parts[0] == "repos" && parts[3] == "commits" && parts[5] == "statuses":
			reply([]any{})
		case len(parts) == 5 && parts[0] == "repos" && parts[3] == "actions" && parts[4] == "runs" && r.URL.Query().Get("branch") == "":
			runs := stagingChecksOf(t, served, r.URL.Query().Get("head_sha"), servedRun).ActionsRuns
			reply(map[string]any{"total_count": len(runs), "workflow_runs": runs})
		case strings.HasSuffix(r.URL.Path, "/attempts/1"):
			pass(func(body []byte) {
				var run workflowRun
				if json.Unmarshal(body, &run) == nil {
					mu.Lock()
					staged = run
					mu.Unlock()
				}
			})
		case strings.HasSuffix(r.URL.Path, "/attempts/1/jobs"):
			pass(func(body []byte) {
				var page struct {
					Jobs []job `json:"jobs"`
				}
				if json.Unmarshal(body, &page) == nil {
					mu.Lock()
					jobs = append(jobs, page.Jobs...)
					mu.Unlock()
				}
			})
		default:
			inner.ServeHTTP(w, r)
		}
	})
}
