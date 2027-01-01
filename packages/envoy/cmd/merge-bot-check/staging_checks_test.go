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
)

const stagingChecksSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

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
	run := map[string]any{"id": id, "name": name, "head_sha": stagingChecksSHA, "status": status, "app": map[string]any{"id": app}}
	if conclusion != "" {
		run["conclusion"] = conclusion
		run["completed_at"] = "2026-12-20T10:05:00Z"
	}
	return run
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

// stagingChecksBase is the checks at the synthetic staging commit: the rules require ci-ok from
// GitHub Actions, and the checks Dispatch posts itself (merge-window, merge-bot from the bot's own
// App, Dispatch verification), which are on no list; ci-ok passed.
func stagingChecksBase() map[string]any {
	return map[string]any{
		"branch": "main",
		"rules": stagingRules("ci-ok", 15368, "merge-window", 0, "merge-bot", 5341240, "Dispatch verification", 0,
			"Legion merge order", 0),
		"check_runs": []any{stagingCheckRun(4, "ci-ok", 15368, "completed", "success")},
		"statuses":   []any{},
	}
}

func writeStagingChecksRecord(t *testing.T, edit func(record, checks map[string]any)) string {
	t.Helper()
	record := readFixture[map[string]any](t, "staging", "synthetic-pass")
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

// stagingChecksHandler serves the default branch, its rules, and the check runs and statuses at
// the staging commit from checks, and the rest of the staging read from the fixture.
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
		default:
			rest(w, r)
		}
	}
}

// TestStagingLiveReadRecordsTheListedChecks: a live read takes the deployment's list from
// --staging-check, records it with the default branch's rules and the check runs and statuses at
// the staging commit, and its replay gives the same verdict. --staging-check refuses a check that
// Dispatch posts itself and a name given twice.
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
		})
	}
}

// writeWindowChecksRecord writes the window fixture with the checks at each run's commit: the rules
// require ci from GitHub Actions, and the run's ci job is the check run of that name. edit changes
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
			head := r["run"].(map[string]any)["head_sha"]
			runs := []any{}
			for _, rawJob := range r["jobs"].([]any) {
				j := rawJob.(map[string]any)
				runs = append(runs, map[string]any{"id": j["id"], "name": j["name"], "head_sha": head, "status": j["status"],
					"conclusion": j["conclusion"], "app": map[string]any{"id": 15368}})
			}
			c := map[string]any{"branch": "main", "rules": stagingRules("ci", 15368), "check_runs": runs, "statuses": []any{}}
			r["checks"] = c
			id, _ := r["run"].(map[string]any)["id"].(float64)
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

// TestStagingWindowComparesTheJournalVerdictWithTheListedChecks: in a window, the verdict the bot's
// journal records for a staging that a run gives is compared with spec R21's reading at the commit
// of the run the staging ended on, not with the run's ci job.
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
			appendRun(checks[9001], map[string]any{"id": 90, "name": "security-scan", "head_sha": windowSHA, "status": "completed",
				"conclusion": "failure", "app": map[string]any{"id": 4242}})
		}, 1, "the journal records staging " + windowS1 + "'s verdict passed, but run 9001's commit has no pass by its listed checks: " +
			"listed check security-scan failed at staging commit " + windowSHA},
		{"a split staging whose listed checks passed", func(checks map[int64]map[string]any) {
			checks[9003]["rules"] = stagingRules("lint", 15368)
			checks[9003]["check_runs"] = []any{map[string]any{"id": 93, "name": "lint", "head_sha": red, "status": "completed",
				"conclusion": "success", "app": map[string]any{"id": 15368}}}
		}, 1, "the journal records staging " + windowS2 + "'s verdict splits, but every listed check passed at run 9003's commit " + red},
		{"a passed staging whose listed check still runs", func(checks map[int64]map[string]any) {
			checks[9001]["check_runs"].([]any)[0].(map[string]any)["status"] = "in_progress"
		}, 3, "the verdict of staging " + windowS1 + " is unread at run 9001's commit: listed check ci still runs"},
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
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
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
// split it. Such a verdict is a FAIL, and UNKNOWN while a listed check still runs. The bot's one
// failure without a failed check is a run that ended at a job's time limit: cancelled, with a job
// timed_out, where no listed check still runs and not every one passed (mergebot
// judgeStagingChecksRun's stored timeout). Staging S2 ended on run 9003, and the rules require ci
// and lint from GitHub Actions at its commit.
func TestStagingWindowFailedVerdictNeedsAFailedListedCheck(t *testing.T) {
	t.Parallel()
	at := " at staging commit " + windowRedSHA
	noFailure := func(verdict string) string {
		return "the journal records staging " + windowS2 + "'s verdict " + verdict + ", but no listed check failed at run 9003's commit " + windowRedSHA + ": "
	}
	// checksAt9003 sets the ci and lint check runs at S2's commit; an empty conclusion leaves the
	// check out, and "in_progress" leaves it running.
	checksAt9003 := func(ci, lint string) func(checks map[int64]map[string]any) {
		return func(checks map[int64]map[string]any) {
			checks[9003]["rules"] = stagingRules("ci", 15368, "lint", 15368)
			runs := []any{}
			for _, check := range []struct {
				id               int
				name, conclusion string
			}{{79003, "ci", ci}, {93, "lint", lint}} {
				switch check.conclusion {
				case "":
				case "in_progress":
					runs = append(runs, map[string]any{"id": check.id, "name": check.name, "head_sha": windowRedSHA, "status": "in_progress",
						"app": map[string]any{"id": 15368}})
				default:
					runs = append(runs, map[string]any{"id": check.id, "name": check.name, "head_sha": windowRedSHA, "status": "completed",
						"conclusion": check.conclusion, "app": map[string]any{"id": 15368}})
				}
			}
			checks[9003]["check_runs"] = runs
		}
	}
	verdict := func(v string) func(record map[string]any) {
		return func(record map[string]any) { windowJournalOf(t, record, windowS2)["verdict"] = v }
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
		{"ci passed and lint still runs", nil, checksAt9003("success", "in_progress"), 3,
			"the verdict of staging " + windowS2 + " is unread at run 9003's commit: listed check lint still runs" + at},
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
			checkResult(t, fixtureCase{tc.name, tc.code, tc.want}, code, stdout.String()+stderr.String())
		})
	}
}

// newStagingServer serves a staging live read: handler's run, with the spec R21 reads that
// stagingChecksStandIn answers from the jobs handler serves.
func newStagingServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	return httptest.NewServer(stagingChecksStandIn(t, handler))
}

// stagingChecksOf is the checks GitHub gives at sha for a run of jobs: each job of an Actions run is
// a check run of GitHub Actions at its commit, and the rules require the run's verdict job, ci-ok,
// or ci where the run has no ci-ok, from GitHub Actions.
func stagingChecksOf(t *testing.T, jobs []job, sha string) *stagingChecks {
	t.Helper()
	verdict := "ci-ok"
	if !slices.ContainsFunc(jobs, func(j job) bool { return j.Name == "ci-ok" }) && slices.ContainsFunc(jobs, func(j job) bool { return j.Name == "ci" }) {
		verdict = "ci"
	}
	checks := &stagingChecks{Branch: "main", Runs: []commitCheckRun{}, Statuses: []commitStatus{}}
	rules, err := json.Marshal(stagingRules(verdict, 15368))
	if err == nil {
		err = json.Unmarshal(rules, &checks.Rules)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		run := commitCheckRun{ID: j.ID, Name: j.Name, HeadSHA: sha, Status: j.Status}
		run.App.ID = 15368
		if j.Conclusion != "" {
			run.Conclusion = new(j.Conclusion)
		}
		checks.Runs = append(checks.Runs, run)
	}
	return checks
}

// stagingChecksStandIn answers the staging live read's spec R21 requests, the default branch, its
// rules and the check runs and statuses at the staging commit, as stagingChecksOf gives them for
// the jobs inner served. The rest of the read goes to inner.
func stagingChecksStandIn(t *testing.T, inner http.Handler) http.Handler {
	var mu sync.Mutex
	var jobs []job
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		mu.Lock()
		served := slices.Clone(jobs)
		mu.Unlock()
		reply := func(body any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
		}
		switch {
		case len(parts) == 3 && parts[0] == "repos":
			reply(map[string]any{"full_name": parts[1] + "/" + parts[2], "default_branch": "main"})
		case len(parts) == 6 && parts[0] == "repos" && parts[3] == "rules" && parts[4] == "branches":
			reply(stagingChecksOf(t, served, "").Rules)
		case len(parts) == 6 && parts[0] == "repos" && parts[3] == "commits" && parts[5] == "check-runs":
			runs := stagingChecksOf(t, served, parts[4]).Runs
			reply(map[string]any{"total_count": len(runs), "check_runs": runs})
		case len(parts) == 6 && parts[0] == "repos" && parts[3] == "commits" && parts[5] == "statuses":
			reply([]any{})
		case strings.HasSuffix(r.URL.Path, "/attempts/1/jobs"):
			recorder := httptest.NewRecorder()
			inner.ServeHTTP(recorder, r)
			var page struct {
				Jobs []job `json:"jobs"`
			}
			if json.Unmarshal(recorder.Body.Bytes(), &page) == nil {
				mu.Lock()
				jobs = append(jobs, page.Jobs...)
				mu.Unlock()
			}
			maps.Copy(w.Header(), recorder.Header())
			w.WriteHeader(recorder.Code)
			_, _ = w.Write(recorder.Body.Bytes())
		default:
			inner.ServeHTTP(w, r)
		}
	})
}
