//go:build e2e

package main

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The captured cases: LINUX-3358's pull request acme/infra#11535 at ambiguousLinuxHead, whose
// `unit-tests-2 / test` ran in a suite of each of two workflow files; BET-2252's head of acme/bench,
// whose `test-tasks-root-and-lint` passed in one suite and was skipped, with a higher id, in a
// dispatched one; and INFRA-6274's head of cybermonklabs/legion, whose
// `dispatch-ui / dispatch-ui-share` passed in a dispatched suite and was skipped, with a higher id,
// in the pull request's.
const (
	ambiguousInfra            = "acme/infra"
	ambiguousBench            = "acme/bench"
	ambiguousLegion           = "cybermonklabs/legion"
	ambiguousLinuxHead        = "3c49b5c038a1488fa186b1f9cf2982f0a272b697"
	ambiguousLinuxNumber      = 11535
	ambiguousBetHead          = "6a8e1cf1ea72f54e813e6916406d0ebca9598a94"
	ambiguousBetNumber        = 2252
	ambiguousUIHead           = "c2e092aa42541f19d5b11b3959fe4df4e6f74641"
	ambiguousUINumber         = 6274
	ambiguousUnitTests        = "unit-tests-2 / test"
	ambiguousPullRequestYAML  = ".github/workflows/pull-request.yaml"
	ambiguousRequiredJobsYAML = ".github/workflows/run-required-jobs.yaml"
	ambiguousCIYAML           = ".github/workflows/ci.yaml"
	ambiguousAYAML            = ".github/workflows/a.yaml"
	ambiguousBYAML            = ".github/workflows/b.yaml"
	ambiguousNamedYAML        = ".github/workflows/named.yaml"
	ambiguousOtherYAML        = ".github/workflows/other.yaml"
)

// ambiguousRows is each check the test reads, with the state the check states settler is to store
// for it at its head: the state of its last read's pass_stands subject there.
type ambiguousRows struct {
	server *rulesServer
	keys   []string
	wants  map[string]rulesStateWant
}

// read is check of issue as dispatch results reads it, at head of repo, and the stored state the
// settler is to reach for it (rulesReadWant).
func (r *ambiguousRows) read(t *testing.T, issue, repo, head, check string) rulesCheck {
	t.Helper()
	read := r.server.results(t, issue, check, "")
	key := issue + "/" + check
	if _, held := r.wants[key]; !held {
		r.keys = append(r.keys, key)
	}
	r.wants[key] = rulesReadWant(t, issue, repo, head, read)
	return read
}

// requireStored fails the test unless the settler stores for check of issue the state its last
// read gave (rulesServer.requireStoredStates).
func (r *ambiguousRows) requireStored(t *testing.T, issue, check string) {
	t.Helper()
	r.server.requireStoredStates(t, r.wants[issue+"/"+check])
}

// all is each row's want, in the order the test first read them.
func (r *ambiguousRows) all() []rulesStateWant {
	wants := make([]rulesStateWant, len(r.keys))
	for index, key := range r.keys {
		wants[index] = r.wants[key]
	}
	return wants
}

// ambiguousScene is the head of one synthetic row: the head of pull request number of repo, of
// the row's own issue, which holds one check, c-ci. Row k's workflow runs, check suites, check
// runs and times are its own, so no row's record of a suite reaches another row's head. placed is
// the attempt the row made each of its check runs in, by run id, which GitHub's workflow_job
// delivery gives the record (ambiguousPostHead).
type ambiguousScene struct {
	rows       *ambiguousRows
	repo, head string
	number, k  int
	issue      string
	placed     map[string]int
}

// ambiguousSceneOf is row k's head in repo.
func ambiguousSceneOf(rows *ambiguousRows, repo string, k int) *ambiguousScene {
	return &ambiguousScene{rows: rows, repo: repo, head: fmt.Sprintf("7388a%035d", k), number: 7300 + k, k: k, placed: map[string]int{}}
}

// at is minute and second past the hour of row k, in RFC 3339.
func (s *ambiguousScene) at(minute, second int) string {
	return time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC).
		Add(time.Duration(s.k)*time.Hour + time.Duration(minute)*time.Minute + time.Duration(second)*time.Second).
		Format(time.RFC3339)
}

// attempt is attempt number of the row's workflow run n, of the workflow file path for event,
// started at start and concluded conclusion ("" while it runs). Every attempt of run n keeps the
// row's check suite n, as a re-run on GitHub keeps its run's suite.
func (s *ambiguousScene) attempt(n int, path, event string, number int, start, conclusion string) rulesWorkflowRun {
	return rulesWorkflowRun{
		ID: 48700000000 + int64(s.k*100+n), CheckSuiteID: 131700000000 + int64(s.k*100+n),
		Path: path, Event: event, RunAttempt: number, RunStartedAt: start, Conclusion: conclusion,
	}
}

// run is the row's check run n of name in attempt's suite, as GitHub's check_run delivery carries
// it at the head: started at start ("" for a run GitHub gives no start), concluded conclusion a
// minute later ("" while it runs), with the URL of its job in attempt's workflow run. The row
// records the run as a job of attempt (placed). Two runs of one suite with one start and one
// conclusion are a run and its copy.
func (s *ambiguousScene) run(n int, attempt rulesWorkflowRun, name, conclusion, start string) map[string]any {
	id := 149700000000 + int64(s.k*100+n)
	run := rulesSuiteRun(id, name, conclusion, attempt.CheckSuiteID, start)
	run["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", s.repo, attempt.ID, id)
	if started, err := time.Parse(time.RFC3339, start); err == nil && conclusion != "" {
		run["completed_at"] = started.Add(time.Minute).Format(time.RFC3339)
	}
	s.placed[strconv.FormatInt(id, 10)] = attempt.RunAttempt
	return run
}

// open makes the row's issue in project, titled title and holding check c-ci, whose ci_check is
// name, and opens its pull request at the row's head.
func (s *ambiguousScene) open(t *testing.T, project, title, name string) {
	t.Helper()
	s.issue = ambiguousOpen(t, s.rows.server, project, title, s.repo, s.number, s.head, ambiguousCheck("c-ci", name))
}

// post feeds Dispatch's record of the row's head the whole of runs and attempts, each run a job of
// the attempt the row made it in (ambiguousPostHead).
func (s *ambiguousScene) post(t *testing.T, runs []map[string]any, attempts ...rulesWorkflowRun) {
	t.Helper()
	ambiguousPostHead(t, s.rows.server, s.repo, s.head, s.number, runs, s.placed, attempts...)
}

// checks posts each of runs to the listener as its check_run delivery for the row's pull request,
// and no suite's completion (rulesListener.postCheckRuns).
func (s *ambiguousScene) checks(t *testing.T, runs ...map[string]any) {
	t.Helper()
	s.rows.server.listener.postCheckRuns(t, s.repo, s.head, s.number, runs...)
}

// deliver posts each of attempts to the listener as GitHub's workflow_run delivery at the row's
// head, for its pull request (rulesListener.postWorkflowRuns).
func (s *ambiguousScene) deliver(t *testing.T, attempts ...rulesWorkflowRun) {
	t.Helper()
	s.rows.server.listener.postWorkflowRuns(t, s.repo, s.head, s.number, attempts...)
}

// complete posts the completed check_suite delivery of attempt's suite, a suite of GitHub Actions
// whose newest attempt holds count runs, for the row's pull request (rulesListener.postCheckSuite).
func (s *ambiguousScene) complete(t *testing.T, attempt rulesWorkflowRun, count int) {
	t.Helper()
	s.rows.server.listener.postCheckSuite(t, s.repo, s.head, s.number, rulesCheckSuite{
		ID: attempt.CheckSuiteID, App: map[string]any{"id": rulesActionsApp, "slug": rulesActionsAppSlug}, Count: count,
	})
}

// read is check c-ci of the row's issue as dispatch results reads it (ambiguousRows.read).
func (s *ambiguousScene) read(t *testing.T) rulesCheck {
	t.Helper()
	return s.rows.read(t, s.issue, s.repo, s.head, "c-ci")
}

// ambiguousCheck is check block id, whose ci_check is name.
func ambiguousCheck(id, name string) string {
	return rulesCheckBlock(id, fmt.Sprintf("ci_check=%q ", name), "The job "+name+" passes at the head.")
}

// ambiguousOpen makes an issue of project titled title, of repo, whose Verification document is
// checks, opens its pull request number at head, and answers the issue.
func ambiguousOpen(t *testing.T, server *rulesServer, project, title, repo string, number int, head, checks string) string {
	t.Helper()
	issue := server.issue(t, project, title, repo, checks)
	server.openPullRequest(t, issue, repo, number, head)
	return issue
}

// ambiguousSuiteOf is the id of the check suite run names, as text.
func ambiguousSuiteOf(run map[string]any) string {
	suite, _ := run["check_suite"].(map[string]any)
	return fmt.Sprint(suite["id"])
}

// ambiguousPostHead feeds Dispatch's record of head of repo, the head of pull request number, the
// whole of runs as GitHub's webhooks give it, in this order: each run's check_run delivery
// (rulesListener.sendCheckRuns), each of attempts' workflow_run delivery
// (rulesListener.sendWorkflowRuns), and then, for each suite the runs name, a workflow_job delivery
// of each run its newest attempt holds where that attempt is above 1, and the suite's completed
// check_suite delivery, whose latest_check_runs_count counts the runs of its newest attempt
// (rulesListener.sendCheckSuite). It returns once the record holds every delivery: it awaits
// Dispatch's CI intake once, after the last (rulesListener.awaitCIApplied). placed is the attempt
// each run is a job of, by run id. A suite whose newest attempt is above 1 needs those jobs: the
// record counts only the runs placed in that attempt against the count (cievents.ShortOf).
func ambiguousPostHead(t *testing.T, server *rulesServer, repo, head string, number int, runs []map[string]any, placed map[string]int, attempts ...rulesWorkflowRun) {
	t.Helper()
	listener := server.listener
	listener.sendCheckRuns(t, repo, head, number, runs...)
	listener.sendWorkflowRuns(t, repo, head, number, attempts...)
	newest := map[string]rulesWorkflowRun{}
	for _, attempt := range attempts {
		key := strconv.FormatInt(attempt.CheckSuiteID, 10)
		if held, ok := newest[key]; !ok || attempt.RunAttempt > held.RunAttempt {
			newest[key] = attempt
		}
	}
	for _, suite := range rulesSuitesOf(runs) {
		if attempt := newest[fmt.Sprint(suite.ID)]; attempt.RunAttempt > 1 {
			suite.Count, suite.Conclusion = 0, ""
			for _, run := range runs {
				if ambiguousSuiteOf(run) != fmt.Sprint(suite.ID) || placed[fmt.Sprint(run["id"])] != attempt.RunAttempt {
					continue
				}
				listener.sendGitHubWebhook(t, "workflow_job", ambiguousWorkflowJobWebhook(repo, head, number, run, attempt))
				suite.Count++
				if rulesFailed(run) {
					suite.Conclusion = "failure"
				}
			}
		}
		listener.sendCheckSuite(t, repo, head, number, suite)
	}
	listener.awaitCIApplied(t)
}

// ambiguousNewestOfEachName places the runs of a captured head whose fixture names no job's
// attempt: in each suite whose newest attempt among attempts is above 1, the run of each name with
// the highest id is a job of that attempt, as a re-run's run, or GitHub's copy of a job it did not
// run again, has a higher id than the run before it. It answers the attempt of each run it places,
// by run id.
func ambiguousNewestOfEachName(t *testing.T, runs []map[string]any, attempts []rulesWorkflowRun) map[string]int {
	t.Helper()
	newest := map[string]int{}
	for _, attempt := range attempts {
		key := strconv.FormatInt(attempt.CheckSuiteID, 10)
		newest[key] = max(newest[key], attempt.RunAttempt)
	}
	type name struct{ suite, name string }
	highest := map[name]int64{}
	for _, run := range runs {
		id, err := strconv.ParseInt(fmt.Sprint(run["id"]), 10, 64)
		if err != nil {
			t.Fatalf("the check run %v has no whole id: %v", run["id"], err)
		}
		key := name{ambiguousSuiteOf(run), fmt.Sprint(run["name"])}
		highest[key] = max(highest[key], id)
	}
	placed := map[string]int{}
	for key, id := range highest {
		if attempt := newest[key.suite]; attempt > 1 {
			placed[strconv.FormatInt(id, 10)] = attempt
		}
	}
	return placed
}

// ambiguousWorkflowJobWebhook is the payload of GitHub's workflow_job delivery for run, a check run
// at head of repo (a job's check run has the job's id), as a job of attempt, in the state run is
// in, for pull request number.
func ambiguousWorkflowJobWebhook(repo, head string, number int, run map[string]any, attempt rulesWorkflowRun) map[string]any {
	branch, _ := rulesPullRequests(repo, head, number)
	action := "completed"
	if run["status"] != "completed" {
		action = "in_progress"
	}
	return map[string]any{
		"action": action,
		"workflow_job": map[string]any{
			"id": run["id"], "run_id": attempt.ID, "run_attempt": attempt.RunAttempt, "workflow_name": path.Base(attempt.Path),
			"head_sha": head, "head_branch": branch, "name": run["name"], "status": run["status"],
			"conclusion": run["conclusion"], "started_at": run["started_at"], "completed_at": run["completed_at"],
			"html_url":      run["html_url"],
			"run_url":       fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", repo, attempt.ID),
			"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%v", repo, run["id"]),
		},
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// ambiguousResultOf is the id of the result run derives where it decides a check.
func ambiguousResultOf(run map[string]any) string {
	return "ci-run:" + fmt.Sprint(run["id"])
}

// ambiguousID is run's id, as a detail names it.
func ambiguousID(run map[string]any) string {
	return fmt.Sprint(run["id"])
}

// ambiguousURLs is the URL of each of runs, as a detail names a run.
func ambiguousURLs(runs ...map[string]any) []string {
	urls := make([]string, len(runs))
	for index, run := range runs {
		urls[index] = fmt.Sprint(run["html_url"])
	}
	return urls
}

// ambiguousRequireOffer fails the test unless check's detail says that the repository's
// .dispatch/ci-checks.yaml can name the workflow where offered, and holds no such offer where not:
// runs that stand in one suite are of one workflow, which no workflows entry chooses between.
func ambiguousRequireOffer(t *testing.T, check rulesCheck, offered bool) {
	t.Helper()
	if check.CI == nil {
		return
	}
	if holds := strings.Contains(check.CI.Detail, "ci-checks.yaml"); holds != offered {
		t.Errorf("check %s's detail %q offers a workflows entry of ci-checks.yaml: %t, want %t", check.BlockID, check.CI.Detail, holds, offered)
	}
}

// ambiguousRequireTwoJobs fails the test unless check reads ambiguous at head with a detail that
// names each of runs, the runs of a suite that holds two jobs of the name, and each of attempts,
// the attempts they belong to, says how to recover (give the jobs distinct names, or push a new
// head), and offers no workflows entry.
func ambiguousRequireTwoJobs(t *testing.T, check rulesCheck, head string, attempts []int, runs ...map[string]any) {
	t.Helper()
	requireCI(t, check, "no_result", "ambiguous", head, "")
	requireDetail(t, check, ambiguousURLs(runs...)...)
	for _, attempt := range attempts {
		requireDetail(t, check, fmt.Sprintf("attempt %d", attempt))
	}
	requireDetail(t, check, "distinct names", "new head")
	ambiguousRequireOffer(t, check, false)
}

// ambiguousRequireNone fails the test unless check holds no result.
func ambiguousRequireNone(t *testing.T, check rulesCheck) {
	t.Helper()
	if len(check.Results) != 0 {
		t.Errorf("check %s holds %+v, want no result", check.BlockID, check.Results)
	}
}

// ambiguousRequireGap fails the test unless check reads unread for read_failed at head, with no
// result, and a detail that names suite, the check suite a gap of Dispatch's CI record is of, and
// holds words, the gap's own words (cievents.Gap's words).
func ambiguousRequireGap(t *testing.T, check rulesCheck, head string, suite int64, words string) {
	t.Helper()
	requireCI(t, check, "unread", "read_failed", head, "")
	requireDetail(t, check, strconv.FormatInt(suite, 10), words)
	ambiguousRequireNone(t, check)
}

// The words of the record's gaps these rows read (cievents.Gap's words).
const (
	ambiguousSuiteRunning = "has not completed"
	ambiguousNoWorkflow   = "no workflow run"
	ambiguousAttemptHole  = "lacks an attempt"
	ambiguousSuiteShort   = "counts more runs"
)

// The check c-ambiguous-surface: through dispatch results, with each check_run, workflow_run,
// workflow_job and check_suite delivery posted to the listener as GitHub posts it, whose copy
// Dispatch's CI-lane intake writes into Dispatch's CI record, the server built from the head counts
// the runs R11d counts, passes the LINUX-3358 case from the workflow the map names once it names
// one, lets the suite of the latest run of one workflow decide, tells a re-run from a second job of
// one name by the recorded attempts, and lets no skipped run replace a run of its name. Each
// synthetic row has a head and an issue of its own, so no row's runs or suites reach another's
// read; the record of a head serves each pull request at that head, whichever pull request its
// deliveries named. A name a gap of the record touches reads unread (read_failed), with a detail
// that names the gap, whatever its runs say: a suite that has not completed, a GitHub Actions suite
// with no workflow run, a suite whose attempts the record holds with a hole, and a suite whose
// check_suite counts more runs than the record holds; a head no delivery reached reads unread at
// every name. Where a row needs a completed suite that holds a run not yet concluded, the suite's
// check_suite completion reaches Dispatch before the run's own completion, as GitHub's deliveries
// can arrive in any order. The missing deliveries of three rows arrive late, and their reads
// follow. Before the late deliveries and after them, the stored check state of each row reads as
// dispatch results last read it, and no process of the test reads CI at GitHub: the results read
// and the check states settler read Dispatch's record alone.
//
// The mutants each changed row catches are named above it.
func TestResultsRulesReadTwoRunsOfOneNameAsAmbiguous(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	rows := &ambiguousRows{server: server, wants: map[string]rulesStateWant{}}
	const (
		infraWithout = "7388000000000000000000000000000000000e01"
		infraWith    = "7388000000000000000000000000000000000e02"
		widgetsMap   = "7388000000000000000000000000000000000e03"
		root         = "test-tasks-root-and-lint"
		dispatchUI   = "dispatch-ui / dispatch-ui-share"
		superfans    = "superfans-scanners / test"
		named        = "named / test"
		excluded     = "excluded / test"
		rise         = "rise / test"
		fall         = "fall / test"
		half         = "half / test"
		otherApp     = "other-app / test"
		oldJob       = "old-job"
		mappedOne    = "m1 / test"
		mappedTwo    = "m2 / test"
	)
	server.github.setMainOf(ambiguousInfra, infraWithout, "app_id: 15368\n")
	server.project(t, "RAI", "")
	server.importRepo(t, "RAI", ambiguousInfra, "main")
	server.github.setMain(widgetsMap, fmt.Sprintf(
		"app_id: 15368\napps:\n  %s: %d\nchecks:\n  %s:\n    - %s\n    - %s\nworkflows:\n  %s: %s\n  %s: %s\n  %s: %s\n  %s: %s\n  %s: %s\n",
		otherApp, rulesOwnCIApp, oldJob, mappedOne, mappedTwo,
		named, ambiguousNamedYAML, excluded, ambiguousNamedYAML, rise, ambiguousNamedYAML, fall, ambiguousNamedYAML, half, ambiguousNamedYAML))
	server.project(t, "RAW", "")
	server.importFrom(t, "RAW")
	t.Run("dispatch architecture-sync imports acme/widgets's map, which names workflows, an App and maps old-job to two names", func(t *testing.T) {
		server.sync(t, "RAW", widgetsMap)
	})

	linuxRuns := rulesFixture[map[string]any](t, "check-runs-two-workflows.jsonl")
	linuxListing := rulesFixture[rulesWorkflowRun](t, "workflow-runs-two-workflows.jsonl")
	rerun := rulesFixture[rulesWorkflowRun](t, "workflow-run-attempts-rerun.jsonl")
	linux := ambiguousOpen(t, server, "RAI", "LINUX-3358's two runs of unit-tests-2 / test", ambiguousInfra, ambiguousLinuxNumber, ambiguousLinuxHead,
		ambiguousCheck("c-unit", ambiguousUnitTests)+ambiguousCheck("c-select", "select"))
	// The captured listing gives a run's newest attempt alone; the deliveries give each attempt of
	// the re-run.
	linuxAttempts := append(slices.DeleteFunc(slices.Clone(linuxListing), func(run rulesWorkflowRun) bool {
		return slices.ContainsFunc(rerun, func(attempt rulesWorkflowRun) bool { return attempt.ID == run.ID })
	}), rerun...)
	ambiguousPostHead(t, server, ambiguousInfra, ambiguousLinuxHead, ambiguousLinuxNumber, linuxRuns,
		ambiguousNewestOfEachName(t, linuxRuns, linuxAttempts), linuxAttempts...)

	t.Run("dispatch results reads LINUX-3358's check a pass from check run 149587544943 with no workflows entry, the dispatched run not counted", func(t *testing.T) {
		check := rows.read(t, linux, ambiguousInfra, ambiguousLinuxHead, "c-unit")
		requireCI(t, check, "pass", "success", ambiguousLinuxHead, "ci-run:149587544943")
		requireDerived(t, check, "ci-run:149587544943", "pass", rulesActionsAppSlug)
		rows.requireStored(t, linux, "c-unit")
	})

	t.Run("dispatch results reads select a pass from check run 149598942422 of the captured re-run of workflow run 48668129440", func(t *testing.T) {
		check := rows.read(t, linux, ambiguousInfra, ambiguousLinuxHead, "c-select")
		requireCI(t, check, "pass", "success", ambiguousLinuxHead, "ci-run:149598942422")
		requireDerived(t, check, "ci-run:149598942422", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch architecture-sync imports the infra repository's map, which names run-required-jobs.yaml for unit-tests-2 / test", func(t *testing.T) {
		server.github.setMainOf(ambiguousInfra, infraWith,
			fmt.Sprintf("app_id: 15368\nworkflows:\n  %s: %s\n", ambiguousUnitTests, ambiguousRequiredJobsYAML))
		server.syncRepo(t, "RAI", ambiguousInfra, "main", infraWith)
	})

	t.Run("dispatch results reads LINUX-3358's check a pass from check run 149586833002 of the named workflow", func(t *testing.T) {
		check := rows.read(t, linux, ambiguousInfra, ambiguousLinuxHead, "c-unit")
		requireCI(t, check, "pass", "success", ambiguousLinuxHead, "ci-run:149586833002")
		requireDerived(t, check, "ci-run:149586833002", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results reads absent, naming it, a head whose one run of unit-tests-2 / test is of pull-request.yaml", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, ambiguousInfra, 1)
		suite := scene.attempt(1, ambiguousPullRequestYAML, "pull_request", 1, scene.at(0, 0), "success")
		only := scene.run(1, suite, ambiguousUnitTests, "success", scene.at(0, 10))
		scene.open(t, "RAI", "One run of pull-request.yaml", ambiguousUnitTests)
		scene.post(t, []map[string]any{only}, suite)
		check := scene.read(t)
		requireCI(t, check, "no_result", "absent", scene.head, "")
		requireDetail(t, check, ambiguousPullRequestYAML, ambiguousID(only))
	})

	t.Run("dispatch results reads a pass at a head whose one run of unit-tests-2 / test is of run-required-jobs.yaml", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, ambiguousInfra, 2)
		suite := scene.attempt(1, ambiguousRequiredJobsYAML, "workflow_dispatch", 1, scene.at(0, 0), "success")
		only := scene.run(1, suite, ambiguousUnitTests, "success", scene.at(0, 10))
		scene.open(t, "RAI", "One run of run-required-jobs.yaml", ambiguousUnitTests)
		scene.post(t, []map[string]any{only}, suite)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(only))
	})

	// Mutant: Dispatch's CI record read by the pull requests its deliveries named rather than by
	// the head (cievents.Read's headRows) reads this check unread; a GitHub listing in the results
	// read sends a CI read.
	t.Run("dispatch results reads LINUX-3358's check a pass from check run 149586833002 at a second pull request of its head, whose deliveries named only the first, and asks GitHub nothing for CI", func(t *testing.T) {
		withheld := ambiguousOpen(t, server, "RAI", "LINUX-3358's head at a second pull request", ambiguousInfra, ambiguousLinuxNumber+1, ambiguousLinuxHead,
			ambiguousCheck("c-unit", ambiguousUnitTests))
		check := rows.read(t, withheld, ambiguousInfra, ambiguousLinuxHead, "c-unit")
		requireCI(t, check, "pass", "success", ambiguousLinuxHead, "ci-run:149586833002")
		server.github.requireAskedNothingForCI(t)
	})

	t.Run("dispatch results reads superfans-scanners / test a pass from the captured partial re-run of suite 124668340223, its copy no second job", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, ambiguousInfra, 3)
		runs := rulesFixture[map[string]any](t, "check-runs-partial-rerun.jsonl")
		attempts := rulesFixture[rulesWorkflowRun](t, "workflow-run-attempts-partial-rerun.jsonl")
		scene.open(t, "RAI", "The captured partial re-run", superfans)
		ambiguousPostHead(t, server, scene.repo, scene.head, scene.number, runs, ambiguousNewestOfEachName(t, runs, attempts), attempts...)
		check := scene.read(t)
		requireCI(t, check, "pass", "success", scene.head, "ci-run:140785496313")
		requireDerived(t, check, "ci-run:140785496313", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results reads BET-2252's check a pass from check run 149628693495, not the skipped run of ci-by-hand.yml", func(t *testing.T) {
		runs := rulesFixture[map[string]any](t, "check-runs-skipped-run.jsonl")
		bet := ambiguousOpen(t, server, "RAW", "BET-2252's skipped run of test-tasks-root-and-lint", ambiguousBench, ambiguousBetNumber, ambiguousBetHead,
			ambiguousCheck("c-root", root))
		ambiguousPostHead(t, server, ambiguousBench, ambiguousBetHead, ambiguousBetNumber, runs, nil,
			rulesFixture[rulesWorkflowRun](t, "workflow-runs-skipped-run.jsonl")...)
		check := rows.read(t, bet, ambiguousBench, ambiguousBetHead, "c-root")
		requireCI(t, check, "pass", "success", ambiguousBetHead, "ci-run:149628693495")
		requireDerived(t, check, "ci-run:149628693495", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results gives INFRA-6274's check no result: the dispatched pass does not count and the pull request's run was skipped", func(t *testing.T) {
		ui := ambiguousOpen(t, server, "RAW", "INFRA-6274's dispatched pass", ambiguousLegion, ambiguousUINumber, ambiguousUIHead, ambiguousCheck("c-ui", dispatchUI))
		ambiguousPostHead(t, server, ambiguousLegion, ambiguousUIHead, ambiguousUINumber, rulesFixture[map[string]any](t, "check-runs-dispatched-pass.jsonl"), nil,
			rulesFixture[rulesWorkflowRun](t, "workflow-runs-dispatched-pass.jsonl")...)
		check := rows.read(t, ui, ambiguousLegion, ambiguousUIHead, "c-ui")
		requireCI(t, check, "no_result", "skipped", ambiguousUIHead, "")
		ambiguousRequireNone(t, check)
	})

	// Mutant: as for LINUX-3358's second pull request above.
	t.Run("dispatch results gives INFRA-6274's check no result at a second pull request of its head, whose deliveries named only the first, and asks GitHub nothing for CI", func(t *testing.T) {
		withheld := ambiguousOpen(t, server, "RAW", "INFRA-6274's head at a second pull request", ambiguousLegion, ambiguousUINumber+1, ambiguousUIHead, ambiguousCheck("c-ui", dispatchUI))
		check := rows.read(t, withheld, ambiguousLegion, ambiguousUIHead, "c-ui")
		requireCI(t, check, "no_result", "skipped", ambiguousUIHead, "")
		ambiguousRequireNone(t, check)
		server.github.requireAskedNothingForCI(t)
	})

	// Mutant: cievents.SelectionInput without its branch for a head the record holds no row of
	// reads the check absent.
	t.Run("dispatch results reads unread, with no result, a check at a head no delivery reached, saying that Dispatch's CI record holds no row of it", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 41)
		scene.open(t, "RAW", "A head no delivery reached", "bare / test")
		check := scene.read(t)
		requireCI(t, check, "unread", "read_failed", scene.head, "")
		requireDetail(t, check, "no row of the head")
		ambiguousRequireNone(t, check)
	})

	t.Run("dispatch results reads absent, naming its event, a run of a workflow_dispatch suite alone", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 4)
		suite := scene.attempt(1, ".github/workflows/by-hand.yaml", "workflow_dispatch", 1, scene.at(0, 0), "success")
		only := scene.run(1, suite, "by-hand / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "A dispatched run alone", "by-hand / test")
		scene.post(t, []map[string]any{only}, suite)
		check := scene.read(t)
		requireCI(t, check, "no_result", "absent", scene.head, "")
		requireDetail(t, check, ambiguousID(only), "event workflow_dispatch")
	})

	t.Run("dispatch results reads the pass of a counted suite beside a skipped run of a counted suite of another file", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 5)
		pullRequest := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		push := scene.attempt(2, ambiguousBYAML, "push", 1, scene.at(1, 0), "success")
		passed := scene.run(1, pullRequest, "beside / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "A skipped run beside a pass", "beside / test")
		scene.post(t, []map[string]any{passed, scene.run(2, push, "beside / test", "skipped", scene.at(1, 10))}, pullRequest, push)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results keeps the first attempt's pass where the re-run of a one-job suite was skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 6)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		passed := scene.run(1, first, "rerun / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "A skipped re-run", "rerun / test")
		scene.post(t, []map[string]any{passed, scene.run(2, second, "rerun / test", "skipped", scene.at(30, 10))}, first, second)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads the fail of a one-job suite's failed re-run", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 7)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "failure")
		failed := scene.run(2, second, "rerun / test", "failure", scene.at(30, 10))
		scene.open(t, "RAW", "A failed re-run", "rerun / test")
		scene.post(t, []map[string]any{scene.run(1, first, "rerun / test", "success", scene.at(0, 10)), failed}, first, second)
		requireCI(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOf(failed))
	})

	t.Run("dispatch results reads ambiguous two jobs of one name in one attempt that disagree, naming each with its attempt", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 8)
		only := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		runs := []map[string]any{
			scene.run(1, only, "twice / test", "failure", scene.at(0, 10)),
			scene.run(2, only, "twice / test", "success", scene.at(0, 12)),
		}
		scene.open(t, "RAW", "Two jobs of one name that disagree", "twice / test")
		scene.post(t, runs, only)
		ambiguousRequireTwoJobs(t, scene.read(t), scene.head, []int{1}, runs...)
	})

	t.Run("dispatch results reads the pass of two jobs of one name in one attempt that both passed", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 9)
		only := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		later := scene.run(2, only, "twice / test", "success", scene.at(0, 12))
		scene.open(t, "RAW", "Two jobs of one name that both passed", "twice / test")
		scene.post(t, []map[string]any{scene.run(1, only, "twice / test", "success", scene.at(0, 10)), later}, only)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(later))
	})

	// Mutant, for each row whose suite's attempts the record holds with a hole: attemptsGap
	// (cievents/record.go) answering no gap reads this row and the [2] and [1,3] rows below
	// ambiguous, and the two rows of runs that agree a pass.
	t.Run("dispatch results reads unread, with no result, a fail and a later pass of one name in a suite whose first attempt the record lacks", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 10)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "unrecorded / test", "failure", scene.at(0, 10)),
			scene.run(2, second, "unrecorded / test", "success", scene.at(30, 10)),
		}
		scene.open(t, "RAW", "A fail and a pass of a suite whose attempts are not recorded", "unrecorded / test")
		scene.post(t, runs, second)
		ambiguousRequireGap(t, scene.read(t), scene.head, second.CheckSuiteID, ambiguousAttemptHole)
	})

	t.Run("dispatch results reads unread, with no result, two passes of one name in a suite whose first attempt the record lacks", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 11)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		later := scene.run(2, second, "unrecorded / test", "success", scene.at(30, 10))
		scene.open(t, "RAW", "Two passes of a suite whose attempts are not recorded", "unrecorded / test")
		scene.post(t, []map[string]any{scene.run(1, first, "unrecorded / test", "success", scene.at(0, 10)), later}, second)
		ambiguousRequireGap(t, scene.read(t), scene.head, second.CheckSuiteID, ambiguousAttemptHole)
	})

	// Mutant: Read (cievents/record.go) without the gap of a run's suite the record does not hold
	// reads the first read unread for the selection's own want of that suite's facts, whose detail
	// does not say the suite has not completed.
	t.Run("dispatch results reads unread a running run's suite beside a pass, not_completed, naming the run, once the suite's completion reaches the record ahead of the run's, then the pass once it completes skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 12)
		done := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		running := scene.attempt(2, ambiguousBYAML, "pull_request", 1, scene.at(1, 0), "")
		passed := scene.run(1, done, "wait / test", "success", scene.at(0, 10))
		pending := scene.run(2, running, "wait / test", "", scene.at(1, 10))
		scene.open(t, "RAW", "A running run beside a pass that completes skipped", "wait / test")
		scene.post(t, []map[string]any{passed}, done)
		scene.checks(t, pending)
		scene.deliver(t, running)
		ambiguousRequireGap(t, scene.read(t), scene.head, running.CheckSuiteID, ambiguousSuiteRunning)

		scene.complete(t, running, 1)
		check := scene.read(t)
		requireCI(t, check, "no_result", "not_completed", scene.head, "")
		requireDetail(t, check, ambiguousID(pending), ambiguousBYAML, scene.at(1, 10))
		rows.requireStored(t, scene.issue, "c-ci")

		scene.checks(t, scene.run(2, running, "wait / test", "skipped", scene.at(1, 10)))
		running.Conclusion = "success"
		scene.deliver(t, running)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads not_completed a running run beside a pass, its suite's completion recorded ahead of the run's, then ambiguous once it completes with a pass of another file", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 13)
		done := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		running := scene.attempt(2, ambiguousBYAML, "pull_request", 1, scene.at(1, 0), "")
		passed := scene.run(1, done, "wait / test", "success", scene.at(0, 10))
		pending := scene.run(2, running, "wait / test", "", scene.at(1, 10))
		scene.open(t, "RAW", "A running run beside a pass that completes with a pass", "wait / test")
		scene.post(t, []map[string]any{passed}, done)
		scene.checks(t, pending)
		scene.deliver(t, running)
		scene.complete(t, running, 1)
		check := scene.read(t)
		requireCI(t, check, "no_result", "not_completed", scene.head, "")
		requireDetail(t, check, ambiguousID(pending), ambiguousBYAML)
		rows.requireStored(t, scene.issue, "c-ci")

		later := scene.run(2, running, "wait / test", "success", scene.at(1, 10))
		scene.checks(t, later)
		running.Conclusion = "success"
		scene.deliver(t, running)
		check = scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(passed, later), ambiguousAYAML, ambiguousBYAML,
			strconv.FormatInt(done.ID, 10), strconv.FormatInt(running.ID, 10))...)
		ambiguousRequireOffer(t, check, true)
		ambiguousRequireNone(t, check)
	})

	// Mutant: the selection (cichecks.choose) reading the record's gaps only for the runs the
	// map's workflow rule keeps reads the first read a pass.
	t.Run("dispatch results reads unread the named workflow's pass beside a running suite of a workflow the map excludes, then the pass once that suite's completion reaches the record ahead of its run's", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 14)
		kept := scene.attempt(1, ambiguousNamedYAML, "pull_request", 1, scene.at(0, 0), "success")
		dropped := scene.attempt(2, ambiguousOtherYAML, "pull_request", 1, scene.at(1, 0), "")
		passed := scene.run(1, kept, excluded, "success", scene.at(0, 10))
		scene.open(t, "RAW", "A run of an excluded workflow", excluded)
		scene.post(t, []map[string]any{passed}, kept)
		scene.checks(t, scene.run(2, dropped, excluded, "", scene.at(1, 10)))
		scene.deliver(t, dropped)
		ambiguousRequireGap(t, scene.read(t), scene.head, dropped.CheckSuiteID, ambiguousSuiteRunning)

		scene.complete(t, dropped, 1)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads two pull_request suites of one workflow file by the suite of the latest run", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 15)
		older := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		newer := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "success")
		latest := scene.run(2, newer, "same-file / test", "success", scene.at(5, 10))
		scene.open(t, "RAW", "Two pull_request suites of one file", "same-file / test")
		scene.post(t, []map[string]any{scene.run(1, older, "same-file / test", "failure", scene.at(0, 10)), latest}, older, newer)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(latest))
	})

	t.Run("dispatch results reads a push and a pull_request suite of one workflow file by the suite of the latest run", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 16)
		push := scene.attempt(1, ambiguousCIYAML, "push", 1, scene.at(0, 0), "success")
		pullRequest := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "failure")
		latest := scene.run(2, pullRequest, "same-file / test", "failure", scene.at(5, 10))
		scene.open(t, "RAW", "A push and a pull_request suite of one file", "same-file / test")
		scene.post(t, []map[string]any{scene.run(1, push, "same-file / test", "success", scene.at(0, 10)), latest}, push, pullRequest)
		requireCI(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOf(latest))
	})

	t.Run("dispatch results reads the older suite's run of one workflow file where the newer suite's run was skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 17)
		older := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		newer := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "success")
		passed := scene.run(1, older, "same-file / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "The newer suite's run skipped", "same-file / test")
		scene.post(t, []map[string]any{passed, scene.run(2, newer, "same-file / test", "skipped", scene.at(5, 10))}, older, newer)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads ambiguous two counting suites of two workflow files whose runs both passed", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 18)
		one := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		two := scene.attempt(2, ambiguousBYAML, "push", 1, scene.at(1, 0), "success")
		runs := []map[string]any{
			scene.run(1, one, "files / test", "success", scene.at(0, 10)),
			scene.run(2, two, "files / test", "success", scene.at(1, 10)),
		}
		scene.open(t, "RAW", "Two files whose runs both passed", "files / test")
		scene.post(t, runs, one, two)
		check := scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(runs...), ambiguousAYAML, ambiguousBYAML,
			strconv.FormatInt(one.ID, 10), strconv.FormatInt(two.ID, 10))...)
		ambiguousRequireOffer(t, check, true)
		ambiguousRequireNone(t, check)
	})

	t.Run("dispatch results reads ambiguous two suites of one workflow file whose older suite holds the run of the higher id with another outcome", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 19)
		older := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		newer := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "failure")
		runs := []map[string]any{
			scene.run(1, newer, "same-file / test", "failure", scene.at(5, 10)),
			scene.run(2, older, "same-file / test", "success", scene.at(6, 10)),
		}
		scene.open(t, "RAW", "The older suite holds the higher run id", "same-file / test")
		scene.post(t, runs, older, newer)
		check := scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(runs...), strconv.FormatInt(older.ID, 10), strconv.FormatInt(newer.ID, 10),
			"Re-run the job in the newest workflow run, or push a new head.")...)
		ambiguousRequireOffer(t, check, false)
		ambiguousRequireNone(t, check)
	})

	t.Run("dispatch results reads the pass of two suites of one workflow file whose older suite holds the run of the higher id with the same outcome", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 44)
		older := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		newer := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "success")
		latest := scene.run(2, older, "same-file / test", "success", scene.at(6, 10))
		scene.open(t, "RAW", "Two suites of one file agree", "same-file / test")
		scene.post(t, []map[string]any{scene.run(1, newer, "same-file / test", "success", scene.at(5, 10)), latest}, older, newer)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(latest))
	})

	t.Run("dispatch results reads ambiguous a suite whose copy of its fail, made by a partial re-run of another job, is the latest run of the name, beside a newer suite's pass", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 43)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		other := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "failure")
		runs := []map[string]any{
			scene.run(1, first, "rank / test", "failure", scene.at(0, 10)),
			scene.run(2, other, "rank / test", "success", scene.at(5, 10)),
		}
		scene.open(t, "RAW", "A copy is the latest run", "rank / test")
		scene.post(t, append(slices.Clone(runs), scene.run(3, second, "rank / test", "failure", scene.at(0, 10)),
			scene.run(4, second, "another / test", "success", scene.at(30, 10))), first, other, second)
		check := scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(runs...), strconv.FormatInt(first.ID, 10), strconv.FormatInt(other.ID, 10),
			"Re-run the job in the newest workflow run, or push a new head.")...)
		ambiguousRequireNone(t, check)
	})

	t.Run("dispatch results reads the fail of a suite whose copy of its fail, made by a partial re-run of another job, is the latest run of the name, beside a newer suite's fail", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 45)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		other := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "failure")
		failed := scene.run(1, first, "rank / test", "failure", scene.at(0, 10))
		scene.open(t, "RAW", "A copy is the latest run of an agreeing suite", "rank / test")
		scene.post(t, []map[string]any{failed, scene.run(2, other, "rank / test", "failure", scene.at(5, 10)),
			scene.run(3, second, "rank / test", "failure", scene.at(0, 10)),
			scene.run(4, second, "another / test", "success", scene.at(30, 10))}, first, other, second)
		requireCI(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOf(failed))
	})

	t.Run("dispatch results reads a pass from a passing suite of the named workflow that followed a failed one", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 20)
		failedSuite := scene.attempt(1, ambiguousNamedYAML, "workflow_dispatch", 1, scene.at(0, 0), "failure")
		passedSuite := scene.attempt(2, ambiguousNamedYAML, "workflow_dispatch", 1, scene.at(5, 0), "success")
		latest := scene.run(2, passedSuite, rise, "success", scene.at(5, 10))
		scene.open(t, "RAW", "The named workflow failed, then passed", rise)
		scene.post(t, []map[string]any{scene.run(1, failedSuite, rise, "failure", scene.at(0, 10)), latest}, failedSuite, passedSuite)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(latest))
	})

	t.Run("dispatch results reads a fail from a failing suite of the named workflow that followed a passing one", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 21)
		passedSuite := scene.attempt(1, ambiguousNamedYAML, "workflow_dispatch", 1, scene.at(0, 0), "success")
		failedSuite := scene.attempt(2, ambiguousNamedYAML, "workflow_dispatch", 1, scene.at(5, 0), "failure")
		latest := scene.run(2, failedSuite, fall, "failure", scene.at(5, 10))
		scene.open(t, "RAW", "The named workflow passed, then failed", fall)
		scene.post(t, []map[string]any{scene.run(1, passedSuite, fall, "success", scene.at(0, 10)), latest}, passedSuite, failedSuite)
		requireCI(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOf(latest))
	})

	t.Run("dispatch results reads the pass of a re-run whose copy a third attempt made, a partial re-run of another job", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 22)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		third := scene.attempt(1, ambiguousCIYAML, "pull_request", 3, scene.at(60, 0), "success")
		passed := scene.run(2, second, "copy / test", "success", scene.at(30, 10))
		scene.open(t, "RAW", "A fail, a passing re-run and its copy", "copy / test")
		scene.post(t, []map[string]any{scene.run(1, first, "copy / test", "failure", scene.at(0, 10)), passed,
			scene.run(3, third, "copy / test", "success", scene.at(30, 10)),
			scene.run(4, third, "another / test", "success", scene.at(60, 10))}, first, second, third)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads ambiguous two jobs that failed in one second, where attempt 2 re-runs one to a pass and copies the other", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 46)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "failure")
		runs := []map[string]any{
			scene.run(1, first, "twins / test", "failure", scene.at(0, 10)),
			scene.run(2, first, "twins / test", "failure", scene.at(0, 10)),
			scene.run(3, second, "twins / test", "success", scene.at(30, 10)),
			scene.run(4, second, "twins / test", "failure", scene.at(0, 10)),
		}
		scene.open(t, "RAW", "Two jobs failed in one second, one re-run to a pass", "twins / test")
		scene.post(t, runs, first, second)
		ambiguousRequireTwoJobs(t, scene.read(t), scene.head, []int{1, 2}, runs...)
	})

	t.Run("dispatch results reads ambiguous two jobs that failed in one second, where attempt 2 re-runs the first to a fail and attempt 3 the second to a pass", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 42)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "failure")
		third := scene.attempt(1, ambiguousCIYAML, "pull_request", 3, scene.at(60, 0), "failure")
		runs := []map[string]any{
			scene.run(1, first, "twins / test", "failure", scene.at(0, 10)),
			scene.run(2, first, "twins / test", "failure", scene.at(0, 10)),
			scene.run(3, second, "twins / test", "failure", scene.at(30, 10)),
			scene.run(4, second, "twins / test", "failure", scene.at(0, 10)),
			scene.run(5, third, "twins / test", "success", scene.at(60, 10)),
			scene.run(6, third, "twins / test", "failure", scene.at(30, 10)),
		}
		scene.open(t, "RAW", "Two jobs failed in one second, each re-run in turn", "twins / test")
		scene.post(t, runs, first, second, third)
		ambiguousRequireTwoJobs(t, scene.read(t), scene.head, []int{1, 2, 3}, runs...)
	})

	t.Run("dispatch results reads the pass that follows a fail of the name in a suite of another App", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 23)
		suite := int64(131700000000 + scene.k*100 + 1)
		appRun := func(n int, conclusion, start string) map[string]any {
			run := rulesCheckRun(149700000000+int64(scene.k*100+n), otherApp, conclusion, rulesOwnCIApp, rulesOwnCIAppSlug)
			started, _ := time.Parse(time.RFC3339, start)
			run["check_suite"], run["started_at"] = map[string]any{"id": suite}, start
			run["completed_at"] = started.Add(time.Minute).Format(time.RFC3339)
			return run
		}
		passed := appRun(2, "success", scene.at(5, 10))
		scene.open(t, "RAW", "Another App's fail, then its pass", otherApp)
		scene.post(t, []map[string]any{appRun(1, "failure", scene.at(0, 10)), passed})
		check := scene.read(t)
		requireCI(t, check, "pass", "success", scene.head, ambiguousResultOf(passed))
		requireDerived(t, check, ambiguousResultOf(passed), "pass", rulesOwnCIAppSlug)
	})

	t.Run("dispatch results reads ambiguous a check mapped to a name whose runs of two files both passed, beside a pass of its other name", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 24)
		pullRequest := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		push := scene.attempt(2, ambiguousBYAML, "push", 1, scene.at(1, 0), "success")
		scene.open(t, "RAW", "A mapped name read as ambiguous", oldJob)
		scene.post(t, []map[string]any{scene.run(1, pullRequest, mappedOne, "success", scene.at(0, 10)), scene.run(2, push, mappedOne, "success", scene.at(1, 10)),
			scene.run(3, pullRequest, mappedTwo, "success", scene.at(0, 20))}, pullRequest, push)
		check := scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, mappedOne, ambiguousAYAML, ambiguousBYAML)
		ambiguousRequireNone(t, check)
	})

	t.Run("dispatch results reads a fail of a check mapped to a name read as ambiguous where its other name's one run failed", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 25)
		pullRequest := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "failure")
		push := scene.attempt(2, ambiguousBYAML, "push", 1, scene.at(1, 0), "success")
		failed := scene.run(3, pullRequest, mappedTwo, "failure", scene.at(0, 20))
		scene.open(t, "RAW", "A mapped name read as ambiguous beside a fail", oldJob)
		scene.post(t, []map[string]any{scene.run(1, pullRequest, mappedOne, "success", scene.at(0, 10)), scene.run(2, push, mappedOne, "success", scene.at(1, 10)), failed},
			pullRequest, push)
		check := scene.read(t)
		requireCI(t, check, "fail", "failure", scene.head, ambiguousResultOf(failed))
		requireDerived(t, check, ambiguousResultOf(failed), "fail", rulesActionsAppSlug)
	})

	t.Run("dispatch results gives no result where every run of the name, in two suites, was skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 26)
		one := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		two := scene.attempt(2, ambiguousBYAML, "pull_request", 1, scene.at(1, 0), "success")
		scene.open(t, "RAW", "Every run skipped", "skipped / test")
		scene.post(t, []map[string]any{scene.run(1, one, "skipped / test", "skipped", scene.at(0, 10)), scene.run(2, two, "skipped / test", "skipped", scene.at(1, 10))}, one, two)
		check := scene.read(t)
		requireCI(t, check, "no_result", "skipped", scene.head, "")
		ambiguousRequireNone(t, check)
	})

	t.Run("dispatch results reads the pass of a one-job suite whose failed run was re-run and passed", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 27)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		passed := scene.run(2, second, "rerun / test", "success", scene.at(30, 10))
		scene.open(t, "RAW", "A failed run re-run to a pass", "rerun / test")
		scene.post(t, []map[string]any{scene.run(1, first, "rerun / test", "failure", scene.at(0, 10)), passed}, first, second)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads ambiguous a suite whose first attempt holds a fail and a pass of the name and whose second a pass", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 28)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "jobs / test", "failure", scene.at(0, 10)),
			scene.run(2, first, "jobs / test", "success", scene.at(0, 12)),
			scene.run(3, second, "jobs / test", "success", scene.at(30, 10)),
		}
		scene.open(t, "RAW", "A partial re-run of two jobs", "jobs / test")
		scene.post(t, runs, first, second)
		ambiguousRequireTwoJobs(t, scene.read(t), scene.head, []int{1, 2}, runs...)
	})

	skippedJob := ambiguousSceneOf(rows, rulesRepo, 29)
	skippedFirst := skippedJob.attempt(1, ambiguousCIYAML, "pull_request", 1, skippedJob.at(0, 0), "failure")
	skippedSecond := skippedJob.attempt(1, ambiguousCIYAML, "pull_request", 2, skippedJob.at(30, 0), "success")
	skippedRuns := []map[string]any{
		skippedJob.run(1, skippedFirst, "jobs / test", "failure", skippedJob.at(0, 10)),
		skippedJob.run(2, skippedFirst, "jobs / test", "skipped", skippedJob.at(0, 12)),
		skippedJob.run(3, skippedSecond, "jobs / test", "success", skippedJob.at(30, 10)),
	}
	t.Run("dispatch results reads ambiguous that suite with the first attempt's pass skipped", func(t *testing.T) {
		skippedJob.open(t, "RAW", "A partial re-run of two jobs, one skipped", "jobs / test")
		skippedJob.post(t, skippedRuns, skippedFirst, skippedSecond)
		ambiguousRequireTwoJobs(t, skippedJob.read(t), skippedJob.head, []int{1, 2}, skippedRuns...)
	})

	t.Run("dispatch results reads that suite ambiguous once its third attempt holds a pass and a skipped run of the name", func(t *testing.T) {
		third := skippedJob.attempt(1, ambiguousCIYAML, "pull_request", 3, skippedJob.at(60, 0), "success")
		added := []map[string]any{
			skippedJob.run(4, third, "jobs / test", "success", skippedJob.at(60, 10)),
			skippedJob.run(5, third, "jobs / test", "skipped", skippedJob.at(60, 12)),
		}
		skippedJob.post(t, added, third)
		ambiguousRequireTwoJobs(t, skippedJob.read(t), skippedJob.head, []int{1, 2, 3}, append(slices.Clone(skippedRuns), added...)...)
	})

	t.Run("dispatch results reads the pass of a suite of one attempt that holds a pass and a skipped run of the name", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 30)
		only := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		passed := scene.run(1, only, "jobs / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "A pass and a skipped run in one attempt", "jobs / test")
		scene.post(t, []map[string]any{passed, scene.run(2, only, "jobs / test", "skipped", scene.at(0, 12))}, only)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads the pass of a suite whose first attempt holds two skipped runs and whose second a pass and a skipped run", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 31)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		passed := scene.run(3, second, "jobs / test", "success", scene.at(30, 10))
		scene.open(t, "RAW", "Two skipped runs, then a pass and a skipped run", "jobs / test")
		scene.post(t, []map[string]any{scene.run(1, first, "jobs / test", "skipped", scene.at(0, 10)), scene.run(2, first, "jobs / test", "skipped", scene.at(0, 12)),
			passed, scene.run(4, second, "jobs / test", "skipped", scene.at(30, 12))}, first, second)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads unread, with no result, a suite whose recorded attempts are [2], whatever its three runs say", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 32)
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, second, "missed / test", "failure", scene.at(0, 10)),
			scene.run(2, second, "missed / test", "success", scene.at(0, 20)),
			scene.run(3, second, "missed / test", "success", scene.at(30, 10)),
		}
		scene.open(t, "RAW", "A suite whose first attempt is not recorded", "missed / test")
		scene.post(t, runs, second)
		ambiguousRequireGap(t, scene.read(t), scene.head, second.CheckSuiteID, ambiguousAttemptHole)
	})

	// Mutant: attemptOf (cichecks/select.go) placing a run with no start in the first attempt
	// reads the re-run's pass.
	t.Run("dispatch results reads ambiguous a run with no start beside a re-run's pass of the name, saying that earlier attempts are not recorded", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 33)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "unstarted / test", "failure", ""),
			scene.run(2, second, "unstarted / test", "success", scene.at(30, 10)),
		}
		scene.open(t, "RAW", "A run with no start", "unstarted / test")
		scene.post(t, runs, first, second)
		check := scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(runs...), "not recorded", "new head")...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads unread, with no result, the one run of a name whose attempt is the only one the record holds of its suite, attempt 2", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 34)
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		only := scene.run(1, second, "lone / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "One run of no recorded attempt", "lone / test")
		scene.post(t, []map[string]any{only}, second)
		ambiguousRequireGap(t, scene.read(t), scene.head, second.CheckSuiteID, ambiguousAttemptHole)
	})

	t.Run("dispatch results reads unread, with no result, a suite whose recorded attempts are [1,3], a fail in attempt 1 and a pass in attempt 3", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 36)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		third := scene.attempt(1, ambiguousCIYAML, "pull_request", 3, scene.at(60, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "gap / test", "failure", scene.at(0, 10)),
			scene.run(2, third, "gap / test", "success", scene.at(60, 10)),
		}
		scene.open(t, "RAW", "A suite whose second attempt is not recorded", "gap / test")
		scene.post(t, runs, first, third)
		ambiguousRequireGap(t, scene.read(t), scene.head, third.CheckSuiteID, ambiguousAttemptHole)
	})

	// The rows whose record holds a gap until the late deliveries below. Mutant for the two short
	// heads: ShortOf (cievents/record.go) answering false reads each a pass before its late run.
	shortHead := ambiguousSceneOf(rows, rulesRepo, 35)
	shortSuite := shortHead.attempt(1, ambiguousCIYAML, "pull_request", 1, shortHead.at(0, 0), "success")
	shortPassed := shortHead.run(1, shortSuite, "short / test", "success", shortHead.at(0, 10))
	shortLate := shortHead.run(2, shortSuite, "late / test", "success", shortHead.at(0, 12))
	t.Run("dispatch results reads unread, with no result, a head whose check suite counts more runs than Dispatch's CI record holds", func(t *testing.T) {
		shortHead.open(t, "RAW", "A suite short of a run", "short / test")
		shortHead.checks(t, shortPassed)
		shortHead.deliver(t, shortSuite)
		shortHead.complete(t, shortSuite, 2)
		ambiguousRequireGap(t, shortHead.read(t), shortHead.head, shortSuite.CheckSuiteID, ambiguousSuiteShort)
	})

	shortMapped := ambiguousSceneOf(rows, rulesRepo, 37)
	mappedSuite := shortMapped.attempt(1, ambiguousCIYAML, "pull_request", 1, shortMapped.at(0, 0), "success")
	mappedRunOne := shortMapped.run(1, mappedSuite, mappedOne, "success", shortMapped.at(0, 10))
	mappedRunTwo := shortMapped.run(2, mappedSuite, mappedTwo, "success", shortMapped.at(0, 12))
	mappedLate := shortMapped.run(3, mappedSuite, "late / test", "success", shortMapped.at(0, 14))
	t.Run("dispatch results reads unread, with no derived result, a check mapped to two names at a head whose check suite counts more runs than the record holds", func(t *testing.T) {
		shortMapped.open(t, "RAW", "A mapped check at a head short of a run", oldJob)
		shortMapped.checks(t, mappedRunOne, mappedRunTwo)
		shortMapped.deliver(t, mappedSuite)
		shortMapped.complete(t, mappedSuite, 3)
		ambiguousRequireGap(t, shortMapped.read(t), shortMapped.head, mappedSuite.CheckSuiteID, ambiguousSuiteShort)
	})

	unknownSuite := ambiguousSceneOf(rows, rulesRepo, 38)
	unknownKept := unknownSuite.attempt(1, ambiguousNamedYAML, "pull_request", 1, unknownSuite.at(0, 0), "success")
	unknownOther := unknownSuite.attempt(2, ambiguousOtherYAML, "pull_request", 1, unknownSuite.at(1, 0), "success")
	t.Run("dispatch results reads unread a named workflow's name beside a run of a completed suite that no delivery gives a workflow run", func(t *testing.T) {
		unknownSuite.open(t, "RAW", "A run of a suite no delivery gives a workflow run", named)
		unknownSuite.checks(t, unknownSuite.run(1, unknownKept, named, "success", unknownSuite.at(0, 10)),
			unknownSuite.run(2, unknownOther, named, "success", unknownSuite.at(1, 10)))
		unknownSuite.deliver(t, unknownKept)
		unknownSuite.complete(t, unknownKept, 1)
		unknownSuite.complete(t, unknownOther, 1)
		ambiguousRequireGap(t, unknownSuite.read(t), unknownSuite.head, unknownOther.CheckSuiteID, ambiguousNoWorkflow)
	})

	halfRecorded := ambiguousSceneOf(rows, rulesRepo, 39)
	halfFailed := halfRecorded.attempt(1, ambiguousOtherYAML, "pull_request", 1, halfRecorded.at(0, 0), "failure")
	halfNamed := halfRecorded.attempt(2, ambiguousNamedYAML, "workflow_dispatch", 1, halfRecorded.at(1, 0), "success")
	halfPassed := halfRecorded.run(2, halfNamed, half, "success", halfRecorded.at(1, 10))
	t.Run("dispatch results reads unread a head where one of two suites of a name has its workflow run in the record and the other has none", func(t *testing.T) {
		halfRecorded.open(t, "RAW", "One of two suites recorded", half)
		halfRecorded.checks(t, halfRecorded.run(1, halfFailed, half, "failure", halfRecorded.at(0, 10)), halfPassed)
		halfRecorded.deliver(t, halfFailed)
		halfRecorded.complete(t, halfFailed, 1)
		halfRecorded.complete(t, halfNamed, 1)
		ambiguousRequireGap(t, halfRecorded.read(t), halfRecorded.head, halfNamed.CheckSuiteID, ambiguousNoWorkflow)
	})

	t.Run("dispatch results reads unread a name whose check runs reached the record but whose suites no delivery recorded", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 40)
		one := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		two := scene.attempt(2, ambiguousBYAML, "pull_request", 1, scene.at(1, 0), "success")
		scene.open(t, "RAW", "Two suites no delivery recorded", "listed / test")
		scene.checks(t, scene.run(1, one, "listed / test", "success", scene.at(0, 10)),
			scene.run(2, two, "listed / test", "success", scene.at(1, 10)))
		ambiguousRequireGap(t, scene.read(t), scene.head, one.CheckSuiteID, ambiguousSuiteRunning)
	})

	t.Run("before the late deliveries, the stored check state of each row reads as dispatch results read it, unread where the record holds a gap", func(t *testing.T) {
		server.requireStoredStates(t, rows.all()...)
	})

	// Mutant: the CI intake not marking the check states owed at a head whose record a late
	// delivery completed (cievents.MarkOwed) leaves those rows stored unread, which the last
	// stored-state subtest catches.
	t.Run("the late deliveries reach Dispatch's CI record: the run each short suite counts, and the half-recorded head's workflow run of its named suite", func(t *testing.T) {
		shortHead.checks(t, shortLate)
		shortMapped.checks(t, mappedLate)
		halfRecorded.deliver(t, halfNamed)
	})

	t.Run("dispatch results reads the short head's pass once the run its check suite counts reached the record", func(t *testing.T) {
		requireCI(t, shortHead.read(t), "pass", "success", shortHead.head, ambiguousResultOf(shortPassed))
	})

	t.Run("dispatch results reads the mapped check a pass from both its names' runs once the run its check suite counts reached the record", func(t *testing.T) {
		requireCI(t, shortMapped.read(t), "pass", "success", shortMapped.head, "ci-run:"+ambiguousID(mappedRunOne)+"+"+ambiguousID(mappedRunTwo))
	})

	t.Run("dispatch results reads the half-recorded head's pass from the named workflow once that suite's workflow run reached the record", func(t *testing.T) {
		requireCI(t, halfRecorded.read(t), "pass", "success", halfRecorded.head, ambiguousResultOf(halfPassed))
	})

	t.Run("the stored check state of each row reads as dispatch results last read it, from the record the webhooks fed", func(t *testing.T) {
		server.requireStoredStates(t, rows.all()...)
	})

	t.Run("no process of the test read CI at GitHub: the results reads and the settles read Dispatch's CI record alone", func(t *testing.T) {
		server.github.requireAskedNothingForCI(t)
	})
}
