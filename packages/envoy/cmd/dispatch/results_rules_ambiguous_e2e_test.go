//go:build e2e

package main

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The captured cases: LINUX-3358's pull request acme/infra#11535 at
// ambiguousLinuxHead, whose `unit-tests-2 / test` ran in a suite of each of two workflow files, and
// BET-2252's head of acme/bench, whose `test-tasks-root-and-lint` passed
// in one suite and was skipped, with a higher id, in another.
const (
	ambiguousAgentInfra       = "acme/infra"
	ambiguousBench            = "acme/bench"
	ambiguousLinuxHead        = "3c49b5c038a1488fa186b1f9cf2982f0a272b697"
	ambiguousLinuxNumber      = 11535
	ambiguousBetHead          = "6a8e1cf1ea72f54e813e6916406d0ebca9598a94"
	ambiguousBetNumber        = 2252
	ambiguousUnitTests        = "unit-tests-2 / test"
	ambiguousPullRequestYAML  = ".github/workflows/pull-request.yaml"
	ambiguousRequiredJobsYAML = ".github/workflows/run-required-jobs.yaml"
	ambiguousCIYAML           = ".github/workflows/ci.yaml"
)

// ambiguousScene is the head of one synthetic row: the head of the one pull request, number, of
// its issue in repo. Row k's workflow runs, check suites, check runs and times are its own, so no
// row's record of a suite reaches another row's head.
type ambiguousScene struct {
	repo, head string
	number, k  int
}

// ambiguousSceneOf is row k's head in repo.
func ambiguousSceneOf(repo string, k int) ambiguousScene {
	return ambiguousScene{repo: repo, head: fmt.Sprintf("7388a%035d", k), number: 7300 + k, k: k}
}

// at is minute and second past the hour of row k, in RFC 3339.
func (s ambiguousScene) at(minute, second int) string {
	return time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC).
		Add(time.Duration(s.k)*time.Hour + time.Duration(minute)*time.Minute + time.Duration(second)*time.Second).
		Format(time.RFC3339)
}

// attempt is attempt number of the row's workflow run n, of the workflow file path for event,
// started at start and concluded conclusion ("" while it runs). Every attempt of run n keeps the
// row's check suite n, as a re-run on GitHub keeps its run's suite.
func (s ambiguousScene) attempt(n int, path, event string, number int, start, conclusion string) rulesWorkflowRun {
	return rulesWorkflowRun{
		ID: 48700000000 + int64(s.k*100+n), CheckSuiteID: 131700000000 + int64(s.k*100+n),
		Path: path, Event: event, RunAttempt: number, RunStartedAt: start, Conclusion: conclusion,
	}
}

// run is the row's check run n of name in attempt's suite, as GitHub lists it at the head: started
// at start ("" for a run GitHub gives no start), concluded conclusion ("" while it runs), with the
// URL of its job in attempt's workflow run.
func (s ambiguousScene) run(n int, attempt rulesWorkflowRun, name, conclusion, start string) map[string]any {
	id := 149700000000 + int64(s.k*100+n)
	run := rulesSuiteRun(id, name, conclusion, attempt.CheckSuiteID, start)
	run["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", s.repo, attempt.ID, id)
	if started, err := time.Parse(time.RFC3339, start); err == nil && conclusion != "" {
		run["completed_at"] = started.Add(time.Minute).Format(time.RFC3339)
	}
	return run
}

// open makes the row's issue in project, titled title and holding one check whose ci_check is name,
// c-ci, and opens its pull request at the row's head (openPullRequest), and answers the issue.
func (s ambiguousScene) open(t *testing.T, server *rulesServer, project, title, name string) string {
	t.Helper()
	key := server.issue(t, project, title, "", ambiguousCheck("c-ci", name))
	server.openPullRequest(t, key, s.repo, s.number, s.head)
	return key
}

// deliver posts each of attempts at the row's head (ambiguousDeliver).
func (s ambiguousScene) deliver(t *testing.T, server *rulesServer, attempts ...rulesWorkflowRun) {
	t.Helper()
	ambiguousDeliver(t, server, s.repo, s.head, s.number, attempts...)
}

// read is check c-ci of issue as dispatch results reads it.
func (s ambiguousScene) read(t *testing.T, server *rulesServer, issue string) rulesCheck {
	t.Helper()
	return server.results(t, issue, "c-ci", "")
}

// ambiguousCheck is check block id, whose ci_check is name.
func ambiguousCheck(id, name string) string {
	return rulesCheckBlock(id, fmt.Sprintf("ci_check=%q ", name), "The job "+name+" passes at the head.")
}

// ambiguousDeliver posts each of attempts to the listener as GitHub's workflow_run delivery at head
// of repo, completed where it concluded and in progress where not, naming pull request number where
// its event is pull_request, as GitHub names the pull request a run of that event is for.
func ambiguousDeliver(t *testing.T, server *rulesServer, repo, head string, number int, attempts ...rulesWorkflowRun) {
	t.Helper()
	for _, attempt := range attempts {
		action := "completed"
		if attempt.Conclusion == "" {
			action = "in_progress"
		}
		pullRequest := 0
		if attempt.Event == "pull_request" {
			pullRequest = number
		}
		server.listener.postWorkflowRun(t, repo, head, pullRequest, action, attempt)
	}
}

// ambiguousResultOf is the id of the result run derives where it decides a check.
func ambiguousResultOf(run map[string]any) string {
	return "ci-run:" + fmt.Sprint(run["id"])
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
// names each of runs, the counting runs of a suite that holds two jobs of the name, and each of
// attempts, the attempts they belong to, says how to recover (give the jobs distinct names, or push
// a new head), and offers no workflows entry.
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

// ambiguousRequireUnread fails the test unless check reads unread at head for the case
// github_unreadable, with no result derived from any run.
func ambiguousRequireUnread(t *testing.T, check rulesCheck, head string) {
	t.Helper()
	requireCI(t, check, "unread", "github_unreadable", head, "")
	if len(check.Results) != 0 {
		t.Errorf("check %s holds %+v, want no result", check.BlockID, check.Results)
	}
}

// ambiguousListings is how many listings of the workflow runs of head in repo the loopback GitHub
// was sent: the requests of their first page, so a listing GitHub links over pages counts once.
func ambiguousListings(server *rulesServer, repo, head string) int {
	count := 0
	for _, request := range server.github.served() {
		query, listed := strings.CutPrefix(request, "GET /repos/"+repo+"/actions/runs?")
		if !listed {
			continue
		}
		values, err := url.ParseQuery(query)
		if err == nil && values.Get("head_sha") == head && (values.Get("page") == "" || values.Get("page") == "1") {
			count++
		}
	}
	return count
}

// The check c-ambiguous-surface: through dispatch results, with each workflow_run posted to the
// listener built from the head as GitHub posts it and recorded by the server built from the head,
// two counting runs of one check-run name, in two suites or in one attempt, read ambiguous, and the
// workflow the repository's map names under workflows is the one way to choose. Each row but those
// of LINUX-3358's head has a head of its own, of an issue of its own, so no row's runs or recorded
// suites reach another's read.
//
// LINUX-3358's head is read first, before any delivery of it is posted, so the read lists its
// workflow runs once and decides from that listing; its deliveries are posted after. The rows that
// need an entry of acme/widgets's map read after the sync of the commit that names it, and the row
// of two suites of one workflow file reads once before it and once after.
func TestResultsRulesReadTwoRunsOfOneNameAsAmbiguous(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		infraWithout   = "7388000000000000000000000000000000000e01"
		infraWith      = "7388000000000000000000000000000000000e02"
		widgetsWithout = "7388000000000000000000000000000000000e03"
		widgetsWith    = "7388000000000000000000000000000000000e04"
		root           = "test-tasks-root-and-lint"
		named          = "named / test"
		excluded       = "excluded / test"
		sameFile       = "same-file / test"
		half           = "half / test"
		oldJob         = "old-job"
		mappedOne      = "m1 / test"
		mappedTwo      = "m2 / test"
		namedYAML      = ".github/workflows/named.yaml"
	)
	server.github.setMainOf(ambiguousAgentInfra, infraWithout, "app_id: 15368\n")
	server.project(t, "RAI", ambiguousAgentInfra)
	server.importRepo(t, "RAI", ambiguousAgentInfra)
	server.project(t, "RBT", ambiguousBench)
	server.github.setMain(widgetsWithout, "app_id: 15368\n")
	server.project(t, "RAW", rulesRepo)
	server.importFrom(t, "RAW")
	linux := server.issue(t, "RAI", "LINUX-3358's two runs of unit-tests-2 / test", "",
		ambiguousCheck("c-unit", ambiguousUnitTests)+ambiguousCheck("c-select", "select"))
	server.openPullRequest(t, linux, ambiguousAgentInfra, ambiguousLinuxNumber, ambiguousLinuxHead)

	t.Run("dispatch results decides LINUX-3358's head, which no delivery recorded, from one listing of its workflow runs: ambiguous", func(t *testing.T) {
		listing := rulesFixture[rulesWorkflowRun](t, "workflow-runs-two-workflows.jsonl")
		server.github.setRuns(ambiguousAgentInfra, ambiguousLinuxHead, rulesFixture[map[string]any](t, "check-runs-two-workflows.jsonl")...)
		server.github.setWorkflowRuns(ambiguousAgentInfra, ambiguousLinuxHead, listing...)
		before := ambiguousListings(server, ambiguousAgentInfra, ambiguousLinuxHead)
		check := server.results(t, linux, "c-unit", "")
		if listed := ambiguousListings(server, ambiguousAgentInfra, ambiguousLinuxHead) - before; listed != 1 {
			t.Errorf("the read listed the workflow runs of %s %d times, want once", ambiguousLinuxHead, listed)
		}
		requireCI(t, check, "no_result", "ambiguous", ambiguousLinuxHead, "")
		requireDetail(t, check, ambiguousPullRequestYAML, ambiguousRequiredJobsYAML, "48668131083", "48668178799", "149587544943", "149586833002")
		ambiguousRequireOffer(t, check, true)
	})

	t.Run("dispatch results reads LINUX-3358's check ambiguous from its workflow_run deliveries, naming both workflow files and workflow runs", func(t *testing.T) {
		attempts := rulesFixture[rulesWorkflowRun](t, "workflow-run-attempts-rerun.jsonl")
		deliveries := slices.DeleteFunc(rulesFixture[rulesWorkflowRun](t, "workflow-runs-two-workflows.jsonl"), func(run rulesWorkflowRun) bool {
			return slices.ContainsFunc(attempts, func(attempt rulesWorkflowRun) bool { return attempt.ID == run.ID })
		})
		ambiguousDeliver(t, server, ambiguousAgentInfra, ambiguousLinuxHead, ambiguousLinuxNumber, append(deliveries, attempts...)...)
		check := server.results(t, linux, "c-unit", "")
		requireCI(t, check, "no_result", "ambiguous", ambiguousLinuxHead, "")
		requireDetail(t, check, ambiguousPullRequestYAML, ambiguousRequiredJobsYAML, "48668131083", "48668178799", "149587544943", "149586833002")
		ambiguousRequireOffer(t, check, true)
		if len(check.Results) != 0 {
			t.Errorf("check c-unit holds %+v, want no result", check.Results)
		}
	})

	t.Run("dispatch architecture-sync imports the infra repository's map, which names run-required-jobs.yaml for unit-tests-2 / test", func(t *testing.T) {
		server.github.setMainOf(ambiguousAgentInfra, infraWith,
			fmt.Sprintf("app_id: 15368\nworkflows:\n  %s: %s\n", ambiguousUnitTests, ambiguousRequiredJobsYAML))
		server.syncRepo(t, "RAI", ambiguousAgentInfra, infraWith)
	})

	t.Run("dispatch results reads LINUX-3358's check a pass from check run 149586833002 of the named workflow", func(t *testing.T) {
		check := server.results(t, linux, "c-unit", "")
		requireCI(t, check, "pass", "success", ambiguousLinuxHead, "ci-run:149586833002")
		requireDerived(t, check, "ci-run:149586833002", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results reads absent, naming it, a head whose one run of unit-tests-2 / test is of pull-request.yaml", func(t *testing.T) {
		scene := ambiguousSceneOf(ambiguousAgentInfra, 1)
		suite := scene.attempt(1, ambiguousPullRequestYAML, "pull_request", 1, scene.at(0, 0), "success")
		only := scene.run(1, suite, ambiguousUnitTests, "success", scene.at(0, 10))
		server.github.setRuns(scene.repo, scene.head, only)
		key := scene.open(t, server, "RAI", "One run of pull-request.yaml", ambiguousUnitTests)
		scene.deliver(t, server, suite)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "absent", scene.head, "")
		requireDetail(t, check, ambiguousPullRequestYAML, fmt.Sprint(only["id"]))
	})

	t.Run("dispatch results reads a pass at a head whose one run of unit-tests-2 / test is of run-required-jobs.yaml", func(t *testing.T) {
		scene := ambiguousSceneOf(ambiguousAgentInfra, 2)
		suite := scene.attempt(1, ambiguousRequiredJobsYAML, "workflow_dispatch", 1, scene.at(0, 0), "success")
		only := scene.run(1, suite, ambiguousUnitTests, "success", scene.at(0, 10))
		server.github.setRuns(scene.repo, scene.head, only)
		key := scene.open(t, server, "RAI", "One run of run-required-jobs.yaml", ambiguousUnitTests)
		scene.deliver(t, server, suite)
		requireCI(t, scene.read(t, server, key), "pass", "success", scene.head, ambiguousResultOf(only))
	})

	t.Run("dispatch results reads BET-2252's check a pass from check run 149628693495, not the skipped run of ci-by-hand.yml", func(t *testing.T) {
		server.github.setRuns(ambiguousBench, ambiguousBetHead, rulesFixture[map[string]any](t, "check-runs-skipped-run.jsonl")...)
		key := server.issue(t, "RBT", "BET-2252's skipped run of test-tasks-root-and-lint", "", ambiguousCheck("c-root", root))
		server.openPullRequest(t, key, ambiguousBench, ambiguousBetNumber, ambiguousBetHead)
		ambiguousDeliver(t, server, ambiguousBench, ambiguousBetHead, ambiguousBetNumber,
			rulesFixture[rulesWorkflowRun](t, "workflow-runs-skipped-run.jsonl")...)
		check := server.results(t, key, "c-root", "")
		requireCI(t, check, "pass", "success", ambiguousBetHead, "ci-run:149628693495")
		requireDerived(t, check, "ci-run:149628693495", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results keeps the first attempt's pass where the re-run of a one-job suite was skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 3)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		passed := scene.run(1, first, "rerun / test", "success", scene.at(0, 10))
		server.github.setRuns(scene.repo, scene.head, passed, scene.run(2, second, "rerun / test", "skipped", scene.at(30, 10)))
		key := scene.open(t, server, "RAW", "A skipped re-run", "rerun / test")
		scene.deliver(t, server, first, second)
		requireCI(t, scene.read(t, server, key), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads the fail of a one-job suite's failed re-run", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 4)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "failure")
		failed := scene.run(2, second, "rerun / test", "failure", scene.at(30, 10))
		server.github.setRuns(scene.repo, scene.head, scene.run(1, first, "rerun / test", "success", scene.at(0, 10)), failed)
		key := scene.open(t, server, "RAW", "A failed re-run", "rerun / test")
		scene.deliver(t, server, first, second)
		requireCI(t, scene.read(t, server, key), "fail", "failure", scene.head, ambiguousResultOf(failed))
	})

	t.Run("dispatch results reads ambiguous two passing runs of one name in one attempt, offering no workflows entry", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 5)
		only := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		runs := []map[string]any{
			scene.run(1, only, "twice / test", "success", scene.at(0, 10)),
			scene.run(2, only, "twice / test", "success", scene.at(0, 12)),
		}
		server.github.setRuns(scene.repo, scene.head, runs...)
		key := scene.open(t, server, "RAW", "Two jobs of one name in one attempt", "twice / test")
		scene.deliver(t, server, only)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, ambiguousURLs(runs...)...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads ambiguous a fail and a later pass of one name in a suite whose attempts are not recorded", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 6)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "unrecorded / test", "failure", scene.at(0, 10)),
			scene.run(2, second, "unrecorded / test", "success", scene.at(30, 10)),
		}
		server.github.setRuns(scene.repo, scene.head, runs...)
		// GitHub lists a run's newest attempt alone, so the listing leaves the first unrecorded.
		server.github.setWorkflowRuns(scene.repo, scene.head, second)
		key := scene.open(t, server, "RAW", "Two runs of a suite whose attempts are not recorded", "unrecorded / test")
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(runs...), "not recorded")...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads not_completed, naming it, a running run beside a pass, then the pass once it completes skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 7)
		done := scene.attempt(1, ".github/workflows/a.yaml", "pull_request", 1, scene.at(0, 0), "success")
		running := scene.attempt(2, ".github/workflows/b.yaml", "workflow_dispatch", 1, scene.at(1, 0), "")
		passed := scene.run(1, done, "wait / test", "success", scene.at(0, 10))
		server.github.setRuns(scene.repo, scene.head, passed, scene.run(2, running, "wait / test", "", scene.at(1, 10)))
		key := scene.open(t, server, "RAW", "A running run beside a pass that completes skipped", "wait / test")
		scene.deliver(t, server, done, running)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "not_completed", scene.head, "")
		requireDetail(t, check, ".github/workflows/b.yaml")

		server.github.setRuns(scene.repo, scene.head, passed, scene.run(2, running, "wait / test", "skipped", scene.at(1, 10)))
		running.Conclusion = "success"
		scene.deliver(t, server, running)
		requireCI(t, scene.read(t, server, key), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads not_completed a running run beside a pass, then ambiguous once it completes with a pass", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 8)
		done := scene.attempt(1, ".github/workflows/a.yaml", "pull_request", 1, scene.at(0, 0), "success")
		running := scene.attempt(2, ".github/workflows/b.yaml", "workflow_dispatch", 1, scene.at(1, 0), "")
		passed := scene.run(1, done, "wait / test", "success", scene.at(0, 10))
		server.github.setRuns(scene.repo, scene.head, passed, scene.run(2, running, "wait / test", "", scene.at(1, 10)))
		key := scene.open(t, server, "RAW", "A running run beside a pass that completes with a pass", "wait / test")
		scene.deliver(t, server, done, running)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "not_completed", scene.head, "")
		requireDetail(t, check, ".github/workflows/b.yaml")

		later := scene.run(2, running, "wait / test", "success", scene.at(1, 10))
		server.github.setRuns(scene.repo, scene.head, passed, later)
		running.Conclusion = "success"
		scene.deliver(t, server, running)
		check = scene.read(t, server, key)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(passed, later), ".github/workflows/a.yaml", ".github/workflows/b.yaml",
			strconv.FormatInt(done.ID, 10), strconv.FormatInt(running.ID, 10))...)
		ambiguousRequireOffer(t, check, true)
	})

	sameFileScene := ambiguousSceneOf(rulesRepo, 9)
	sameFileOld := sameFileScene.attempt(1, ambiguousCIYAML, "push", 1, sameFileScene.at(0, 0), "success")
	sameFileNew := sameFileScene.attempt(2, ambiguousCIYAML, "pull_request", 1, sameFileScene.at(5, 0), "failure")
	sameFileRuns := []map[string]any{
		sameFileScene.run(1, sameFileOld, sameFile, "success", sameFileScene.at(0, 10)),
		sameFileScene.run(2, sameFileNew, sameFile, "failure", sameFileScene.at(5, 10)),
	}
	var sameFileKey string
	t.Run("dispatch results reads ambiguous two suites of one workflow file while the map names no workflow for the name", func(t *testing.T) {
		server.github.setRuns(sameFileScene.repo, sameFileScene.head, sameFileRuns...)
		sameFileKey = sameFileScene.open(t, server, "RAW", "Two suites of one workflow file", sameFile)
		sameFileScene.deliver(t, server, sameFileOld, sameFileNew)
		check := sameFileScene.read(t, server, sameFileKey)
		requireCI(t, check, "no_result", "ambiguous", sameFileScene.head, "")
		requireDetail(t, check, append(ambiguousURLs(sameFileRuns...), ambiguousCIYAML,
			strconv.FormatInt(sameFileOld.ID, 10), strconv.FormatInt(sameFileNew.ID, 10))...)
		ambiguousRequireOffer(t, check, true)
	})

	t.Run("dispatch results gives no result where every run of the name, in two suites, was skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 10)
		one := scene.attempt(1, ".github/workflows/a.yaml", "pull_request", 1, scene.at(0, 0), "success")
		two := scene.attempt(2, ".github/workflows/b.yaml", "workflow_dispatch", 1, scene.at(1, 0), "success")
		server.github.setRuns(scene.repo, scene.head,
			scene.run(1, one, "skipped / test", "skipped", scene.at(0, 10)), scene.run(2, two, "skipped / test", "skipped", scene.at(1, 10)))
		key := scene.open(t, server, "RAW", "Every run skipped", "skipped / test")
		scene.deliver(t, server, one, two)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "skipped", scene.head, "")
		if len(check.Results) != 0 {
			t.Errorf("check c-ci holds %+v, want no result", check.Results)
		}
	})

	t.Run("dispatch results reads the pass of a one-job suite whose failed run was re-run and passed", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 11)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		passed := scene.run(2, second, "rerun / test", "success", scene.at(30, 10))
		server.github.setRuns(scene.repo, scene.head, scene.run(1, first, "rerun / test", "failure", scene.at(0, 10)), passed)
		key := scene.open(t, server, "RAW", "A failed run re-run to a pass", "rerun / test")
		scene.deliver(t, server, first, second)
		requireCI(t, scene.read(t, server, key), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads ambiguous a partial re-run of a suite whose first attempt holds a fail and a pass of the name", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 12)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "jobs / test", "failure", scene.at(0, 10)),
			scene.run(2, first, "jobs / test", "success", scene.at(0, 12)),
			scene.run(3, second, "jobs / test", "success", scene.at(30, 10)),
		}
		server.github.setRuns(scene.repo, scene.head, runs...)
		key := scene.open(t, server, "RAW", "A partial re-run of two jobs", "jobs / test")
		scene.deliver(t, server, first, second)
		ambiguousRequireTwoJobs(t, scene.read(t, server, key), scene.head, []int{1, 2}, runs...)
	})

	partial := ambiguousSceneOf(rulesRepo, 13)
	partialFirst := partial.attempt(1, ambiguousCIYAML, "pull_request", 1, partial.at(0, 0), "failure")
	partialSecond := partial.attempt(1, ambiguousCIYAML, "pull_request", 2, partial.at(30, 0), "success")
	partialRuns := []map[string]any{
		partial.run(1, partialFirst, "jobs / test", "failure", partial.at(0, 10)),
		partial.run(2, partialFirst, "jobs / test", "skipped", partial.at(0, 12)),
		partial.run(3, partialSecond, "jobs / test", "success", partial.at(30, 10)),
	}
	var partialKey string
	t.Run("dispatch results reads ambiguous a partial re-run of a suite whose first attempt holds a fail and a skipped run of the name", func(t *testing.T) {
		server.github.setRuns(partial.repo, partial.head, partialRuns...)
		partialKey = partial.open(t, server, "RAW", "A partial re-run of two jobs, one skipped", "jobs / test")
		partial.deliver(t, server, partialFirst, partialSecond)
		ambiguousRequireTwoJobs(t, partial.read(t, server, partialKey), partial.head, []int{1, 2}, partialRuns[0], partialRuns[2])
	})

	t.Run("dispatch results reads that suite ambiguous once its third attempt holds a pass and a skipped run of the name", func(t *testing.T) {
		third := partial.attempt(1, ambiguousCIYAML, "pull_request", 3, partial.at(60, 0), "success")
		passed := partial.run(4, third, "jobs / test", "success", partial.at(60, 10))
		server.github.setRuns(partial.repo, partial.head, append(slices.Clone(partialRuns), passed,
			partial.run(5, third, "jobs / test", "skipped", partial.at(60, 12)))...)
		partial.deliver(t, server, third)
		ambiguousRequireTwoJobs(t, partial.read(t, server, partialKey), partial.head, []int{1, 2, 3}, partialRuns[0], partialRuns[2], passed)
	})

	t.Run("dispatch results reads the pass of a suite of one attempt that holds a pass and a skipped run of the name", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 14)
		only := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		passed := scene.run(1, only, "jobs / test", "success", scene.at(0, 10))
		server.github.setRuns(scene.repo, scene.head, passed, scene.run(2, only, "jobs / test", "skipped", scene.at(0, 12)))
		key := scene.open(t, server, "RAW", "A pass and a skipped run in one attempt", "jobs / test")
		scene.deliver(t, server, only)
		requireCI(t, scene.read(t, server, key), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads the pass of a suite whose first attempt holds two skipped runs and whose second a pass and a skipped run", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 15)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		passed := scene.run(3, second, "jobs / test", "success", scene.at(30, 10))
		server.github.setRuns(scene.repo, scene.head,
			scene.run(1, first, "jobs / test", "skipped", scene.at(0, 10)), scene.run(2, first, "jobs / test", "skipped", scene.at(0, 12)),
			passed, scene.run(4, second, "jobs / test", "skipped", scene.at(30, 12)))
		key := scene.open(t, server, "RAW", "Two skipped runs, then a pass and a skipped run", "jobs / test")
		scene.deliver(t, server, first, second)
		requireCI(t, scene.read(t, server, key), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads select a pass from check run 149598942422 of the captured re-run of workflow run 48668129440", func(t *testing.T) {
		check := server.results(t, linux, "c-select", "")
		requireCI(t, check, "pass", "success", ambiguousLinuxHead, "ci-run:149598942422")
		requireDerived(t, check, "ci-run:149598942422", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results reads ambiguous a suite whose recorded attempts are [2], naming its runs and saying that earlier attempts are not recorded", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 16)
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, second, "missed / test", "failure", scene.at(0, 10)),
			scene.run(2, second, "missed / test", "success", scene.at(0, 20)),
			scene.run(3, second, "missed / test", "success", scene.at(30, 10)),
		}
		server.github.setRuns(scene.repo, scene.head, runs...)
		key := scene.open(t, server, "RAW", "A suite whose first attempt is not recorded", "missed / test")
		scene.deliver(t, server, second)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(runs...), "not recorded")...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads ambiguous a run with no start beside a re-run's pass of the name", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 17)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "unstarted / test", "failure", ""),
			scene.run(2, second, "unstarted / test", "success", scene.at(30, 10)),
		}
		server.github.setRuns(scene.repo, scene.head, runs...)
		key := scene.open(t, server, "RAW", "A run with no start", "unstarted / test")
		scene.deliver(t, server, first, second)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, ambiguousURLs(runs...)...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads the one run of a name whose attempt is not recorded", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 18)
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		only := scene.run(1, second, "lone / test", "success", scene.at(0, 10))
		server.github.setRuns(scene.repo, scene.head, only)
		key := scene.open(t, server, "RAW", "One run of no recorded attempt", "lone / test")
		scene.deliver(t, server, second)
		requireCI(t, scene.read(t, server, key), "pass", "success", scene.head, ambiguousResultOf(only))
	})

	t.Run("dispatch results reads unread a head whose check runs GitHub could not be read for", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 19)
		server.github.failRuns(scene.repo, scene.head, http.StatusBadGateway)
		key := scene.open(t, server, "RAW", "A head GitHub could not be read for", "unread / test")
		ambiguousRequireUnread(t, scene.read(t, server, key), scene.head)
	})

	t.Run("dispatch results reads ambiguous a suite whose recorded attempts are [1,3], with a fail in attempt 1 and a pass in attempt 3", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 20)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		third := scene.attempt(1, ambiguousCIYAML, "pull_request", 3, scene.at(60, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "gap / test", "failure", scene.at(0, 10)),
			scene.run(2, third, "gap / test", "success", scene.at(60, 10)),
		}
		server.github.setRuns(scene.repo, scene.head, runs...)
		key := scene.open(t, server, "RAW", "A suite whose second attempt is not recorded", "gap / test")
		scene.deliver(t, server, first, third)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, ambiguousURLs(runs...)...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads unread, for github_unreadable, a name whose head's listing of workflow runs GitHub answered with an error", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 26)
		one := scene.attempt(1, ".github/workflows/a.yaml", "pull_request", 1, scene.at(0, 0), "success")
		two := scene.attempt(2, ".github/workflows/b.yaml", "workflow_dispatch", 1, scene.at(1, 0), "success")
		server.github.setRuns(scene.repo, scene.head,
			scene.run(1, one, "listed / test", "success", scene.at(0, 10)), scene.run(2, two, "listed / test", "success", scene.at(1, 10)))
		server.github.failWorkflowRuns(scene.repo, scene.head, http.StatusBadGateway)
		key := scene.open(t, server, "RAW", "A listing GitHub answered with an error", "listed / test")
		before := ambiguousListings(server, scene.repo, scene.head)
		check := scene.read(t, server, key)
		if listed := ambiguousListings(server, scene.repo, scene.head) - before; listed != 1 {
			t.Errorf("the read listed the workflow runs of %s %d times, want once", scene.head, listed)
		}
		ambiguousRequireUnread(t, check, scene.head)
	})

	t.Run("dispatch architecture-sync imports acme/widgets's map, which names workflows, an App and maps old-job to two names", func(t *testing.T) {
		server.github.setMain(widgetsWith, fmt.Sprintf("app_id: 15368\napps:\n  %s: %d\nchecks:\n  %s:\n    - %s\n    - %s\nworkflows:\n  %s: %s\n  %s: %s\n  %s: %s\n  %s: %s\n",
			named, rulesOwnCIApp, oldJob, mappedOne, mappedTwo, named, namedYAML, excluded, namedYAML, sameFile, ambiguousCIYAML, half, namedYAML))
		server.sync(t, "RAW", widgetsWith)
	})

	t.Run("dispatch results reads ambiguous a named workflow's name whose one run stands in a suite of another App, which no delivery or listing gives a workflow", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 21)
		only := rulesSuiteRun(149700000000+int64(scene.k*100+1), named, "success", 131700000000+int64(scene.k*100+1), scene.at(0, 10))
		only["app"] = map[string]any{"id": rulesOwnCIApp, "slug": rulesOwnCIAppSlug}
		only["html_url"] = fmt.Sprintf("https://github.com/%s/runs/%v", scene.repo, only["id"])
		server.github.setRuns(scene.repo, scene.head, only)
		key := scene.open(t, server, "RAW", "A named workflow's name run by another App", named)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(only), "not recorded")...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results takes one listing at a head where one of two suites of a named workflow's name is recorded, and decides from it", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 27)
		recorded := scene.attempt(1, ".github/workflows/other.yaml", "pull_request", 1, scene.at(0, 0), "failure")
		listed := scene.attempt(2, namedYAML, "workflow_dispatch", 1, scene.at(1, 0), "success")
		passed := scene.run(2, listed, half, "success", scene.at(1, 10))
		server.github.setRuns(scene.repo, scene.head, scene.run(1, recorded, half, "failure", scene.at(0, 10)), passed)
		server.github.setWorkflowRuns(scene.repo, scene.head, recorded, listed)
		key := scene.open(t, server, "RAW", "One of two suites recorded", half)
		scene.deliver(t, server, recorded)
		before := ambiguousListings(server, scene.repo, scene.head)
		check := scene.read(t, server, key)
		if count := ambiguousListings(server, scene.repo, scene.head) - before; count != 1 {
			t.Errorf("the read listed the workflow runs of %s %d times, want once", scene.head, count)
		}
		requireCI(t, check, "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads the named workflow's pass beside a running run of a workflow the map excludes", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 22)
		kept := scene.attempt(1, namedYAML, "pull_request", 1, scene.at(0, 0), "success")
		dropped := scene.attempt(2, ".github/workflows/other.yaml", "workflow_dispatch", 1, scene.at(1, 0), "")
		passed := scene.run(1, kept, excluded, "success", scene.at(0, 10))
		server.github.setRuns(scene.repo, scene.head, passed, scene.run(2, dropped, excluded, "", scene.at(1, 10)))
		key := scene.open(t, server, "RAW", "A run of an excluded workflow", excluded)
		scene.deliver(t, server, kept, dropped)
		requireCI(t, scene.read(t, server, key), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads the newest suite's run of two suites of one workflow file once the map names that file", func(t *testing.T) {
		check := sameFileScene.read(t, server, sameFileKey)
		requireCI(t, check, "fail", "failure", sameFileScene.head, ambiguousResultOf(sameFileRuns[1]))
		requireDerived(t, check, ambiguousResultOf(sameFileRuns[1]), "fail", rulesActionsAppSlug)
	})

	t.Run("dispatch results reads ambiguous a check mapped to a name whose runs stand in two suites, beside a pass of its other name", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 23)
		push := scene.attempt(1, ".github/workflows/push.yaml", "push", 1, scene.at(0, 0), "success")
		pullRequest := scene.attempt(2, ambiguousPullRequestYAML, "pull_request", 1, scene.at(1, 0), "success")
		server.github.setRuns(scene.repo, scene.head,
			scene.run(1, push, mappedOne, "success", scene.at(0, 10)), scene.run(2, pullRequest, mappedOne, "success", scene.at(1, 10)),
			scene.run(3, push, mappedTwo, "success", scene.at(0, 20)))
		key := scene.open(t, server, "RAW", "A mapped name read as ambiguous", oldJob)
		scene.deliver(t, server, push, pullRequest)
		check := scene.read(t, server, key)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, mappedOne)
		if len(check.Results) != 0 {
			t.Errorf("check c-ci holds %+v, want no result", check.Results)
		}
	})

	t.Run("dispatch results reads a fail of a check mapped to a name read as ambiguous where its other name's one run failed", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 24)
		push := scene.attempt(1, ".github/workflows/push.yaml", "push", 1, scene.at(0, 0), "failure")
		pullRequest := scene.attempt(2, ambiguousPullRequestYAML, "pull_request", 1, scene.at(1, 0), "success")
		failed := scene.run(3, push, mappedTwo, "failure", scene.at(0, 20))
		server.github.setRuns(scene.repo, scene.head,
			scene.run(1, push, mappedOne, "success", scene.at(0, 10)), scene.run(2, pullRequest, mappedOne, "success", scene.at(1, 10)), failed)
		key := scene.open(t, server, "RAW", "A mapped name read as ambiguous beside a fail", oldJob)
		scene.deliver(t, server, push, pullRequest)
		check := scene.read(t, server, key)
		if check.CI == nil {
			t.Fatalf("check c-ci carries no ci member, want a fail at %s", scene.head)
		}
		t.Logf("check c-ci: ci %s (%s) at %s, result %q: %s", check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, check.CI.Detail)
		if check.CI.State != "fail" || check.CI.Case != "failure" || check.CI.Commit != scene.head || !strings.Contains(check.CI.Result, fmt.Sprint(failed["id"])) {
			t.Errorf("check c-ci reads ci %s (%s) at %s with result %q, want a fail (failure) at %s derived from check run %v",
				check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, scene.head, failed["id"])
		}
		requireDerived(t, check, check.CI.Result, "fail", rulesActionsAppSlug)
	})

	t.Run("dispatch results reads unread, with no derived result, a check mapped to two names at a head whose check runs GitHub could not be read for", func(t *testing.T) {
		scene := ambiguousSceneOf(rulesRepo, 25)
		server.github.failRuns(scene.repo, scene.head, http.StatusBadGateway)
		key := scene.open(t, server, "RAW", "A mapped check at a head GitHub could not be read for", oldJob)
		ambiguousRequireUnread(t, scene.read(t, server, key), scene.head)
	})
}
