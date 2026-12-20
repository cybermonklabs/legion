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

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/testwait"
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
// runs and times are its own, so no row's record of a suite reaches another row's head.
type ambiguousScene struct {
	rows       *ambiguousRows
	repo, head string
	number, k  int
	issue      string
}

// ambiguousSceneOf is row k's head in repo.
func ambiguousSceneOf(rows *ambiguousRows, repo string, k int) *ambiguousScene {
	return &ambiguousScene{rows: rows, repo: repo, head: fmt.Sprintf("7388a%035d", k), number: 7300 + k, k: k}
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

// run is the row's check run n of name in attempt's suite, as GitHub lists it at the head: started
// at start ("" for a run GitHub gives no start), concluded conclusion a minute later ("" while it
// runs), with the URL of its job in attempt's workflow run. Two runs of one suite with one start
// and one conclusion are a run and its copy.
func (s *ambiguousScene) run(n int, attempt rulesWorkflowRun, name, conclusion, start string) map[string]any {
	id := 149700000000 + int64(s.k*100+n)
	run := rulesSuiteRun(id, name, conclusion, attempt.CheckSuiteID, start)
	run["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", s.repo, attempt.ID, id)
	if started, err := time.Parse(time.RFC3339, start); err == nil && conclusion != "" {
		run["completed_at"] = started.Add(time.Minute).Format(time.RFC3339)
	}
	return run
}

// open makes the row's issue in project, titled title and holding check c-ci, whose ci_check is
// name, and opens its pull request at the row's head, its event dated past the CI reconcile's
// grace, so the test's one reconcile pass takes the head up.
func (s *ambiguousScene) open(t *testing.T, project, title, name string) {
	t.Helper()
	s.issue = ambiguousOpen(t, s.rows.server, project, title, s.repo, s.number, s.head, ambiguousCheck("c-ci", name))
}

// serve is runs, the check runs GitHub lists at the row's head, each posted to the listener as its
// check_run delivery for the row's pull request.
func (s *ambiguousScene) serve(t *testing.T, runs ...map[string]any) {
	t.Helper()
	s.rows.server.github.setRuns(s.repo, s.head, runs...)
	s.rows.server.listener.postCheckRuns(t, s.repo, s.head, s.number, runs...)
}

// deliver posts each of attempts to the listener as GitHub's workflow_run delivery at the row's
// head, for its pull request (rulesListener.postWorkflowRuns).
func (s *ambiguousScene) deliver(t *testing.T, attempts ...rulesWorkflowRun) {
	t.Helper()
	s.rows.server.listener.postWorkflowRuns(t, s.repo, s.head, s.number, attempts...)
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
// checks, opens its pull request number at head, its event dated past cireconcile.UnreadGrace, and
// answers the issue.
func ambiguousOpen(t *testing.T, server *rulesServer, project, title, repo string, number int, head, checks string) string {
	t.Helper()
	issue := server.issue(t, project, title, repo, checks)
	server.openPullRequestAt(t, issue, repo, number, head, time.Now().Add(-2*cireconcile.UnreadGrace))
	return issue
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

// ambiguousWholeRead is the commit the row of pull request number of repo asks the CI reconcile to
// read whole (pull_request_heads.ci_read_whole_sha), "" where it asks for none.
func ambiguousWholeRead(t *testing.T, server *rulesServer, repo string, number int) string {
	t.Helper()
	var asked string
	if err := server.database.Pool.QueryRow(t.Context(),
		`select coalesce(ci_read_whole_sha, '') from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&asked); err != nil {
		t.Fatalf("read the whole-read request of %s#%d: %v", repo, number, err)
	}
	return asked
}

// ambiguousOwes says whether issue holds a check-state mark the settler has not settled yet.
func ambiguousOwes(t *testing.T, server *rulesServer, issue string) bool {
	t.Helper()
	var owes bool
	if err := server.database.Pool.QueryRow(t.Context(),
		`select exists (select 1 from check_states_owed where issue_key = $1)`, issue).Scan(&owes); err != nil {
		t.Fatalf("read the check-state marks of %s: %v", issue, err)
	}
	return owes
}

// The check c-ambiguous-surface: through dispatch results, with each check_run and workflow_run
// posted to the listener built from the head as GitHub posts it, the server built from the head
// counts the runs R11d counts, passes the LINUX-3358 case from the workflow the map names once it
// names one, lets the suite of the latest run of one workflow decide, tells a re-run from a second
// job of one name by the recorded attempts, and lets no skipped run replace a run of its name.
// Each synthetic row has a head and an issue of its own, so no row's runs or recorded suites reach
// another's read. The rows whose record lacks a suite's facts read unread until the test's one CI
// reconcile pass, which every pull request's event, dated past cireconcile.UnreadGrace, lets take
// their heads up. Before it and after it, the stored check state of each row reads as dispatch
// results last read it, except at the two heads whose check runs GitHub could not be read for,
// where it takes the verdict of the whole record the webhooks fed.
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
	server.github.setRuns(ambiguousInfra, ambiguousLinuxHead, linuxRuns...)
	server.github.setWorkflowRuns(ambiguousInfra, ambiguousLinuxHead, linuxListing...)
	linux := ambiguousOpen(t, server, "RAI", "LINUX-3358's two runs of unit-tests-2 / test", ambiguousInfra, ambiguousLinuxNumber, ambiguousLinuxHead,
		ambiguousCheck("c-unit", ambiguousUnitTests)+ambiguousCheck("c-select", "select"))
	server.listener.postCheckRuns(t, ambiguousInfra, ambiguousLinuxHead, ambiguousLinuxNumber, linuxRuns...)
	// GitHub lists a run's newest attempt alone; the deliveries give each attempt of the re-run.
	deliveries := slices.DeleteFunc(slices.Clone(linuxListing), func(run rulesWorkflowRun) bool {
		return slices.ContainsFunc(rerun, func(attempt rulesWorkflowRun) bool { return attempt.ID == run.ID })
	})
	server.listener.postWorkflowRuns(t, ambiguousInfra, ambiguousLinuxHead, ambiguousLinuxNumber, append(deliveries, rerun...)...)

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
		scene.serve(t, only)
		scene.deliver(t, suite)
		check := scene.read(t)
		requireCI(t, check, "no_result", "absent", scene.head, "")
		requireDetail(t, check, ambiguousPullRequestYAML, ambiguousID(only))
	})

	t.Run("dispatch results reads a pass at a head whose one run of unit-tests-2 / test is of run-required-jobs.yaml", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, ambiguousInfra, 2)
		suite := scene.attempt(1, ambiguousRequiredJobsYAML, "workflow_dispatch", 1, scene.at(0, 0), "success")
		only := scene.run(1, suite, ambiguousUnitTests, "success", scene.at(0, 10))
		scene.open(t, "RAI", "One run of run-required-jobs.yaml", ambiguousUnitTests)
		scene.serve(t, only)
		scene.deliver(t, suite)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(only))
	})

	var linuxWithheld string
	t.Run("dispatch results reads unread LINUX-3358's check at a pull request whose deliveries no listener recorded, and lists no workflow run", func(t *testing.T) {
		linuxWithheld = ambiguousOpen(t, server, "RAI", "LINUX-3358's head with no delivery", ambiguousInfra, ambiguousLinuxNumber+1, ambiguousLinuxHead,
			ambiguousCheck("c-unit", ambiguousUnitTests))
		check := rows.read(t, linuxWithheld, ambiguousInfra, ambiguousLinuxHead, "c-unit")
		requireCI(t, check, "unread", "read_failed", ambiguousLinuxHead, "")
		ambiguousRequireNone(t, check)
		if listed := ambiguousListings(server, ambiguousInfra, ambiguousLinuxHead); listed != 0 {
			t.Errorf("the results read listed the workflow runs of %s %d times, want none", ambiguousLinuxHead, listed)
		}
	})

	t.Run("dispatch results reads superfans-scanners / test a pass from the captured partial re-run of suite 124668340223, its copy no second job", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, ambiguousInfra, 3)
		scene.open(t, "RAI", "The captured partial re-run", superfans)
		scene.serve(t, rulesFixture[map[string]any](t, "check-runs-partial-rerun.jsonl")...)
		scene.deliver(t, rulesFixture[rulesWorkflowRun](t, "workflow-run-attempts-partial-rerun.jsonl")...)
		check := scene.read(t)
		requireCI(t, check, "pass", "success", scene.head, "ci-run:140785496313")
		requireDerived(t, check, "ci-run:140785496313", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results reads BET-2252's check a pass from check run 149628693495, not the skipped run of ci-by-hand.yml", func(t *testing.T) {
		runs := rulesFixture[map[string]any](t, "check-runs-skipped-run.jsonl")
		server.github.setRuns(ambiguousBench, ambiguousBetHead, runs...)
		bet := ambiguousOpen(t, server, "RAW", "BET-2252's skipped run of test-tasks-root-and-lint", ambiguousBench, ambiguousBetNumber, ambiguousBetHead,
			ambiguousCheck("c-root", root))
		server.listener.postCheckRuns(t, ambiguousBench, ambiguousBetHead, ambiguousBetNumber, runs...)
		server.listener.postWorkflowRuns(t, ambiguousBench, ambiguousBetHead, ambiguousBetNumber, rulesFixture[rulesWorkflowRun](t, "workflow-runs-skipped-run.jsonl")...)
		check := rows.read(t, bet, ambiguousBench, ambiguousBetHead, "c-root")
		requireCI(t, check, "pass", "success", ambiguousBetHead, "ci-run:149628693495")
		requireDerived(t, check, "ci-run:149628693495", "pass", rulesActionsAppSlug)
	})

	uiRuns := rulesFixture[map[string]any](t, "check-runs-dispatched-pass.jsonl")
	server.github.setRuns(ambiguousLegion, ambiguousUIHead, uiRuns...)
	server.github.setWorkflowRuns(ambiguousLegion, ambiguousUIHead, rulesFixture[rulesWorkflowRun](t, "workflow-runs-dispatched-pass.jsonl")...)
	t.Run("dispatch results gives INFRA-6274's check no result: the dispatched pass does not count and the pull request's run was skipped", func(t *testing.T) {
		ui := ambiguousOpen(t, server, "RAW", "INFRA-6274's dispatched pass", ambiguousLegion, ambiguousUINumber, ambiguousUIHead, ambiguousCheck("c-ui", dispatchUI))
		server.listener.postCheckRuns(t, ambiguousLegion, ambiguousUIHead, ambiguousUINumber, uiRuns...)
		server.listener.postWorkflowRuns(t, ambiguousLegion, ambiguousUIHead, ambiguousUINumber, rulesFixture[rulesWorkflowRun](t, "workflow-runs-dispatched-pass.jsonl")...)
		check := rows.read(t, ui, ambiguousLegion, ambiguousUIHead, "c-ui")
		requireCI(t, check, "no_result", "skipped", ambiguousUIHead, "")
		ambiguousRequireNone(t, check)
	})

	var uiWithheld string
	t.Run("dispatch results reads unread INFRA-6274's check at a pull request whose deliveries no listener recorded", func(t *testing.T) {
		uiWithheld = ambiguousOpen(t, server, "RAW", "INFRA-6274's head with no delivery", ambiguousLegion, ambiguousUINumber+1, ambiguousUIHead, ambiguousCheck("c-ui", dispatchUI))
		check := rows.read(t, uiWithheld, ambiguousLegion, ambiguousUIHead, "c-ui")
		requireCI(t, check, "unread", "read_failed", ambiguousUIHead, "")
		ambiguousRequireNone(t, check)
		if listed := ambiguousListings(server, ambiguousLegion, ambiguousUIHead); listed != 0 {
			t.Errorf("the results read listed the workflow runs of %s %d times, want none", ambiguousUIHead, listed)
		}
	})

	t.Run("dispatch results reads absent, naming its event, a run of a workflow_dispatch suite alone", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 4)
		suite := scene.attempt(1, ".github/workflows/by-hand.yaml", "workflow_dispatch", 1, scene.at(0, 0), "success")
		only := scene.run(1, suite, "by-hand / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "A dispatched run alone", "by-hand / test")
		scene.serve(t, only)
		scene.deliver(t, suite)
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
		scene.serve(t, passed, scene.run(2, push, "beside / test", "skipped", scene.at(1, 10)))
		scene.deliver(t, pullRequest, push)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results keeps the first attempt's pass where the re-run of a one-job suite was skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 6)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		passed := scene.run(1, first, "rerun / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "A skipped re-run", "rerun / test")
		scene.serve(t, passed, scene.run(2, second, "rerun / test", "skipped", scene.at(30, 10)))
		scene.deliver(t, first, second)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads the fail of a one-job suite's failed re-run", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 7)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "failure")
		failed := scene.run(2, second, "rerun / test", "failure", scene.at(30, 10))
		scene.open(t, "RAW", "A failed re-run", "rerun / test")
		scene.serve(t, scene.run(1, first, "rerun / test", "success", scene.at(0, 10)), failed)
		scene.deliver(t, first, second)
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
		scene.serve(t, runs...)
		scene.deliver(t, only)
		ambiguousRequireTwoJobs(t, scene.read(t), scene.head, []int{1}, runs...)
	})

	t.Run("dispatch results reads the pass of two jobs of one name in one attempt that both passed", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 9)
		only := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		later := scene.run(2, only, "twice / test", "success", scene.at(0, 12))
		scene.open(t, "RAW", "Two jobs of one name that both passed", "twice / test")
		scene.serve(t, scene.run(1, only, "twice / test", "success", scene.at(0, 10)), later)
		scene.deliver(t, only)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(later))
	})

	t.Run("dispatch results reads ambiguous a fail and a later pass of one name in a suite whose first attempt is not recorded", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 10)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "unrecorded / test", "failure", scene.at(0, 10)),
			scene.run(2, second, "unrecorded / test", "success", scene.at(30, 10)),
		}
		scene.open(t, "RAW", "A fail and a pass of a suite whose attempts are not recorded", "unrecorded / test")
		scene.serve(t, runs...)
		scene.deliver(t, second)
		check := scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(runs...), "not recorded")...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads the pass of two passes of one name in a suite whose first attempt is not recorded", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 11)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		later := scene.run(2, second, "unrecorded / test", "success", scene.at(30, 10))
		scene.open(t, "RAW", "Two passes of a suite whose attempts are not recorded", "unrecorded / test")
		scene.serve(t, scene.run(1, first, "unrecorded / test", "success", scene.at(0, 10)), later)
		scene.deliver(t, second)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(later))
	})

	t.Run("dispatch results reads not_completed, naming it, a running run beside a pass, then the pass once it completes skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 12)
		done := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		running := scene.attempt(2, ambiguousBYAML, "pull_request", 1, scene.at(1, 0), "")
		passed := scene.run(1, done, "wait / test", "success", scene.at(0, 10))
		pending := scene.run(2, running, "wait / test", "", scene.at(1, 10))
		scene.open(t, "RAW", "A running run beside a pass that completes skipped", "wait / test")
		scene.serve(t, passed, pending)
		scene.deliver(t, done, running)
		check := scene.read(t)
		requireCI(t, check, "no_result", "not_completed", scene.head, "")
		requireDetail(t, check, ambiguousID(pending), ambiguousBYAML, scene.at(1, 10))
		rows.requireStored(t, scene.issue, "c-ci")

		scene.serve(t, passed, scene.run(2, running, "wait / test", "skipped", scene.at(1, 10)))
		running.Conclusion = "success"
		scene.deliver(t, running)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads not_completed a running run beside a pass, then ambiguous once it completes with a pass of another file", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 13)
		done := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		running := scene.attempt(2, ambiguousBYAML, "pull_request", 1, scene.at(1, 0), "")
		passed := scene.run(1, done, "wait / test", "success", scene.at(0, 10))
		pending := scene.run(2, running, "wait / test", "", scene.at(1, 10))
		scene.open(t, "RAW", "A running run beside a pass that completes with a pass", "wait / test")
		scene.serve(t, passed, pending)
		scene.deliver(t, done, running)
		check := scene.read(t)
		requireCI(t, check, "no_result", "not_completed", scene.head, "")
		requireDetail(t, check, ambiguousID(pending), ambiguousBYAML)
		rows.requireStored(t, scene.issue, "c-ci")

		later := scene.run(2, running, "wait / test", "success", scene.at(1, 10))
		scene.serve(t, passed, later)
		running.Conclusion = "success"
		scene.deliver(t, running)
		check = scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(passed, later), ambiguousAYAML, ambiguousBYAML,
			strconv.FormatInt(done.ID, 10), strconv.FormatInt(running.ID, 10))...)
		ambiguousRequireOffer(t, check, true)
		ambiguousRequireNone(t, check)
	})

	t.Run("dispatch results reads the named workflow's pass beside a running run of a workflow the map excludes", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 14)
		kept := scene.attempt(1, ambiguousNamedYAML, "pull_request", 1, scene.at(0, 0), "success")
		dropped := scene.attempt(2, ambiguousOtherYAML, "pull_request", 1, scene.at(1, 0), "")
		passed := scene.run(1, kept, excluded, "success", scene.at(0, 10))
		scene.open(t, "RAW", "A run of an excluded workflow", excluded)
		scene.serve(t, passed, scene.run(2, dropped, excluded, "", scene.at(1, 10)))
		scene.deliver(t, kept, dropped)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads two pull_request suites of one workflow file by the suite of the latest run", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 15)
		older := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		newer := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "success")
		latest := scene.run(2, newer, "same-file / test", "success", scene.at(5, 10))
		scene.open(t, "RAW", "Two pull_request suites of one file", "same-file / test")
		scene.serve(t, scene.run(1, older, "same-file / test", "failure", scene.at(0, 10)), latest)
		scene.deliver(t, older, newer)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(latest))
	})

	t.Run("dispatch results reads a push and a pull_request suite of one workflow file by the suite of the latest run", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 16)
		push := scene.attempt(1, ambiguousCIYAML, "push", 1, scene.at(0, 0), "success")
		pullRequest := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "failure")
		latest := scene.run(2, pullRequest, "same-file / test", "failure", scene.at(5, 10))
		scene.open(t, "RAW", "A push and a pull_request suite of one file", "same-file / test")
		scene.serve(t, scene.run(1, push, "same-file / test", "success", scene.at(0, 10)), latest)
		scene.deliver(t, push, pullRequest)
		requireCI(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOf(latest))
	})

	t.Run("dispatch results reads the older suite's run of one workflow file where the newer suite's run was skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 17)
		older := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		newer := scene.attempt(2, ambiguousCIYAML, "pull_request", 1, scene.at(5, 0), "success")
		passed := scene.run(1, older, "same-file / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "The newer suite's run skipped", "same-file / test")
		scene.serve(t, passed, scene.run(2, newer, "same-file / test", "skipped", scene.at(5, 10)))
		scene.deliver(t, older, newer)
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
		scene.serve(t, runs...)
		scene.deliver(t, one, two)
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
		scene.serve(t, runs...)
		scene.deliver(t, older, newer)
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
		scene.serve(t, scene.run(1, newer, "same-file / test", "success", scene.at(5, 10)), latest)
		scene.deliver(t, older, newer)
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
		scene.serve(t, append(slices.Clone(runs), scene.run(3, second, "rank / test", "failure", scene.at(0, 10)),
			scene.run(4, second, "another / test", "success", scene.at(30, 10)))...)
		scene.deliver(t, first, other, second)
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
		scene.serve(t, failed, scene.run(2, other, "rank / test", "failure", scene.at(5, 10)),
			scene.run(3, second, "rank / test", "failure", scene.at(0, 10)),
			scene.run(4, second, "another / test", "success", scene.at(30, 10)))
		scene.deliver(t, first, other, second)
		requireCI(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOf(failed))
	})

	t.Run("dispatch results reads a pass from a passing suite of the named workflow that followed a failed one", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 20)
		failedSuite := scene.attempt(1, ambiguousNamedYAML, "workflow_dispatch", 1, scene.at(0, 0), "failure")
		passedSuite := scene.attempt(2, ambiguousNamedYAML, "workflow_dispatch", 1, scene.at(5, 0), "success")
		latest := scene.run(2, passedSuite, rise, "success", scene.at(5, 10))
		scene.open(t, "RAW", "The named workflow failed, then passed", rise)
		scene.serve(t, scene.run(1, failedSuite, rise, "failure", scene.at(0, 10)), latest)
		scene.deliver(t, failedSuite, passedSuite)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(latest))
	})

	t.Run("dispatch results reads a fail from a failing suite of the named workflow that followed a passing one", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 21)
		passedSuite := scene.attempt(1, ambiguousNamedYAML, "workflow_dispatch", 1, scene.at(0, 0), "success")
		failedSuite := scene.attempt(2, ambiguousNamedYAML, "workflow_dispatch", 1, scene.at(5, 0), "failure")
		latest := scene.run(2, failedSuite, fall, "failure", scene.at(5, 10))
		scene.open(t, "RAW", "The named workflow passed, then failed", fall)
		scene.serve(t, scene.run(1, passedSuite, fall, "success", scene.at(0, 10)), latest)
		scene.deliver(t, passedSuite, failedSuite)
		requireCI(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOf(latest))
	})

	t.Run("dispatch results reads the pass of a re-run whose copy a third attempt made, a partial re-run of another job", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 22)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		third := scene.attempt(1, ambiguousCIYAML, "pull_request", 3, scene.at(60, 0), "success")
		passed := scene.run(2, second, "copy / test", "success", scene.at(30, 10))
		scene.open(t, "RAW", "A fail, a passing re-run and its copy", "copy / test")
		scene.serve(t, scene.run(1, first, "copy / test", "failure", scene.at(0, 10)), passed,
			scene.run(3, third, "copy / test", "success", scene.at(30, 10)),
			scene.run(4, third, "another / test", "success", scene.at(60, 10)))
		scene.deliver(t, first, second, third)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads ambiguous two jobs that failed in one second, where attempt 2 re-runs one to a pass and copies the other", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 41)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "failure")
		runs := []map[string]any{
			scene.run(1, first, "twins / test", "failure", scene.at(0, 10)),
			scene.run(2, first, "twins / test", "failure", scene.at(0, 10)),
			scene.run(3, second, "twins / test", "success", scene.at(30, 10)),
			scene.run(4, second, "twins / test", "failure", scene.at(0, 10)),
		}
		scene.open(t, "RAW", "Two jobs failed in one second, one re-run to a pass", "twins / test")
		scene.serve(t, runs...)
		scene.deliver(t, first, second)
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
		scene.serve(t, runs...)
		scene.deliver(t, first, second, third)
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
		scene.serve(t, appRun(1, "failure", scene.at(0, 10)), passed)
		check := scene.read(t)
		requireCI(t, check, "pass", "success", scene.head, ambiguousResultOf(passed))
		requireDerived(t, check, ambiguousResultOf(passed), "pass", rulesOwnCIAppSlug)
	})

	t.Run("dispatch results reads ambiguous a check mapped to a name whose runs of two files both passed, beside a pass of its other name", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 24)
		pullRequest := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		push := scene.attempt(2, ambiguousBYAML, "push", 1, scene.at(1, 0), "success")
		scene.open(t, "RAW", "A mapped name read as ambiguous", oldJob)
		scene.serve(t, scene.run(1, pullRequest, mappedOne, "success", scene.at(0, 10)), scene.run(2, push, mappedOne, "success", scene.at(1, 10)),
			scene.run(3, pullRequest, mappedTwo, "success", scene.at(0, 20)))
		scene.deliver(t, pullRequest, push)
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
		scene.serve(t, scene.run(1, pullRequest, mappedOne, "success", scene.at(0, 10)), scene.run(2, push, mappedOne, "success", scene.at(1, 10)), failed)
		scene.deliver(t, pullRequest, push)
		check := scene.read(t)
		requireCI(t, check, "fail", "failure", scene.head, ambiguousResultOf(failed))
		requireDerived(t, check, ambiguousResultOf(failed), "fail", rulesActionsAppSlug)
	})

	t.Run("dispatch results gives no result where every run of the name, in two suites, was skipped", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 26)
		one := scene.attempt(1, ambiguousAYAML, "pull_request", 1, scene.at(0, 0), "success")
		two := scene.attempt(2, ambiguousBYAML, "pull_request", 1, scene.at(1, 0), "success")
		scene.open(t, "RAW", "Every run skipped", "skipped / test")
		scene.serve(t, scene.run(1, one, "skipped / test", "skipped", scene.at(0, 10)), scene.run(2, two, "skipped / test", "skipped", scene.at(1, 10)))
		scene.deliver(t, one, two)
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
		scene.serve(t, scene.run(1, first, "rerun / test", "failure", scene.at(0, 10)), passed)
		scene.deliver(t, first, second)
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
		scene.serve(t, runs...)
		scene.deliver(t, first, second)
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
		skippedJob.serve(t, skippedRuns...)
		skippedJob.deliver(t, skippedFirst, skippedSecond)
		ambiguousRequireTwoJobs(t, skippedJob.read(t), skippedJob.head, []int{1, 2}, skippedRuns...)
	})

	t.Run("dispatch results reads that suite ambiguous once its third attempt holds a pass and a skipped run of the name", func(t *testing.T) {
		third := skippedJob.attempt(1, ambiguousCIYAML, "pull_request", 3, skippedJob.at(60, 0), "success")
		runs := append(slices.Clone(skippedRuns),
			skippedJob.run(4, third, "jobs / test", "success", skippedJob.at(60, 10)),
			skippedJob.run(5, third, "jobs / test", "skipped", skippedJob.at(60, 12)))
		skippedJob.serve(t, runs...)
		skippedJob.deliver(t, third)
		ambiguousRequireTwoJobs(t, skippedJob.read(t), skippedJob.head, []int{1, 2, 3}, runs...)
	})

	t.Run("dispatch results reads the pass of a suite of one attempt that holds a pass and a skipped run of the name", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 30)
		only := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		passed := scene.run(1, only, "jobs / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "A pass and a skipped run in one attempt", "jobs / test")
		scene.serve(t, passed, scene.run(2, only, "jobs / test", "skipped", scene.at(0, 12)))
		scene.deliver(t, only)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads the pass of a suite whose first attempt holds two skipped runs and whose second a pass and a skipped run", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 31)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		passed := scene.run(3, second, "jobs / test", "success", scene.at(30, 10))
		scene.open(t, "RAW", "Two skipped runs, then a pass and a skipped run", "jobs / test")
		scene.serve(t, scene.run(1, first, "jobs / test", "skipped", scene.at(0, 10)), scene.run(2, first, "jobs / test", "skipped", scene.at(0, 12)),
			passed, scene.run(4, second, "jobs / test", "skipped", scene.at(30, 12)))
		scene.deliver(t, first, second)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
	})

	t.Run("dispatch results reads ambiguous a suite whose recorded attempts are [2], naming its runs and saying that earlier attempts are not recorded", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 32)
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, second, "missed / test", "failure", scene.at(0, 10)),
			scene.run(2, second, "missed / test", "success", scene.at(0, 20)),
			scene.run(3, second, "missed / test", "success", scene.at(30, 10)),
		}
		scene.open(t, "RAW", "A suite whose first attempt is not recorded", "missed / test")
		scene.serve(t, runs...)
		scene.deliver(t, second)
		check := scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, append(ambiguousURLs(runs...), "not recorded", "new head")...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads ambiguous a run with no start beside a re-run's pass of the name", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 33)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "unstarted / test", "failure", ""),
			scene.run(2, second, "unstarted / test", "success", scene.at(30, 10)),
		}
		scene.open(t, "RAW", "A run with no start", "unstarted / test")
		scene.serve(t, runs...)
		scene.deliver(t, first, second)
		check := scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, ambiguousURLs(runs...)...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads the one run of a name whose attempt is not recorded", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 34)
		second := scene.attempt(1, ambiguousCIYAML, "pull_request", 2, scene.at(30, 0), "success")
		only := scene.run(1, second, "lone / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "One run of no recorded attempt", "lone / test")
		scene.serve(t, only)
		scene.deliver(t, second)
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(only))
	})

	t.Run("dispatch results reads unread, with no result, a head whose check runs GitHub could not be read for", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 35)
		suite := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		passed := scene.run(1, suite, "unread / test", "success", scene.at(0, 10))
		scene.open(t, "RAW", "A head GitHub could not be read for", "unread / test")
		scene.serve(t, passed)
		scene.deliver(t, suite)
		// Read while GitHub answers, the head's runs are the record's: the stored state is to take
		// this verdict, the whole record's.
		requireCI(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOf(passed))
		server.github.failRuns(scene.repo, scene.head, http.StatusBadGateway)
		check := server.results(t, scene.issue, "c-ci", "")
		requireCI(t, check, "unread", "github_unreadable", scene.head, "")
		ambiguousRequireNone(t, check)
	})

	t.Run("dispatch results reads ambiguous a suite whose recorded attempts are [1,3], a fail in attempt 1 and a pass in attempt 3", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 36)
		first := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "failure")
		third := scene.attempt(1, ambiguousCIYAML, "pull_request", 3, scene.at(60, 0), "success")
		runs := []map[string]any{
			scene.run(1, first, "gap / test", "failure", scene.at(0, 10)),
			scene.run(2, third, "gap / test", "success", scene.at(60, 10)),
		}
		scene.open(t, "RAW", "A suite whose second attempt is not recorded", "gap / test")
		scene.serve(t, runs...)
		scene.deliver(t, first, third)
		check := scene.read(t)
		requireCI(t, check, "no_result", "ambiguous", scene.head, "")
		requireDetail(t, check, ambiguousURLs(runs...)...)
		ambiguousRequireOffer(t, check, false)
	})

	t.Run("dispatch results reads unread, with no derived result, a check mapped to two names at a head whose check runs GitHub could not be read for", func(t *testing.T) {
		scene := ambiguousSceneOf(rows, rulesRepo, 37)
		suite := scene.attempt(1, ambiguousCIYAML, "pull_request", 1, scene.at(0, 0), "success")
		one := scene.run(1, suite, mappedOne, "success", scene.at(0, 10))
		two := scene.run(2, suite, mappedTwo, "success", scene.at(0, 12))
		scene.open(t, "RAW", "A mapped check at a head GitHub could not be read for", oldJob)
		scene.serve(t, one, two)
		scene.deliver(t, suite)
		requireCI(t, scene.read(t), "pass", "success", scene.head, "ci-run:"+ambiguousID(one)+"+"+ambiguousID(two))
		server.github.failRuns(scene.repo, scene.head, http.StatusBadGateway)
		check := server.results(t, scene.issue, "c-ci", "")
		requireCI(t, check, "unread", "github_unreadable", scene.head, "")
		ambiguousRequireNone(t, check)
	})

	// The rows the CI reconcile's one pass reads. Their records lack a needed suite's facts, so
	// each reads unread (read_failed) before the pass, and each settle asks for a whole read.
	unknownSuite := ambiguousSceneOf(rows, rulesRepo, 38)
	unknownKept := unknownSuite.attempt(1, ambiguousNamedYAML, "pull_request", 1, unknownSuite.at(0, 0), "success")
	unknownOther := unknownSuite.attempt(2, ambiguousOtherYAML, "pull_request", 1, unknownSuite.at(1, 0), "success")
	t.Run("dispatch results reads unread a named workflow's name beside a run of a suite that no delivery gives a workflow", func(t *testing.T) {
		unknownSuite.open(t, "RAW", "A run of a suite no delivery or listing gives", named)
		unknownSuite.serve(t, unknownSuite.run(1, unknownKept, named, "success", unknownSuite.at(0, 10)),
			unknownSuite.run(2, unknownOther, named, "success", unknownSuite.at(1, 10)))
		unknownSuite.deliver(t, unknownKept)
		server.github.setWorkflowRuns(unknownSuite.repo, unknownSuite.head, unknownKept)
		check := unknownSuite.read(t)
		requireCI(t, check, "unread", "read_failed", unknownSuite.head, "")
		requireDetail(t, check, strconv.FormatInt(unknownOther.CheckSuiteID, 10))
	})

	halfRecorded := ambiguousSceneOf(rows, rulesRepo, 39)
	halfFailed := halfRecorded.attempt(1, ambiguousOtherYAML, "pull_request", 1, halfRecorded.at(0, 0), "failure")
	halfNamed := halfRecorded.attempt(2, ambiguousNamedYAML, "workflow_dispatch", 1, halfRecorded.at(1, 0), "success")
	halfPassed := halfRecorded.run(2, halfNamed, half, "success", halfRecorded.at(1, 10))
	t.Run("dispatch results reads unread a head where one of two suites of a name is recorded and the other is not", func(t *testing.T) {
		halfRecorded.open(t, "RAW", "One of two suites recorded", half)
		halfRecorded.serve(t, halfRecorded.run(1, halfFailed, half, "failure", halfRecorded.at(0, 10)), halfPassed)
		halfRecorded.deliver(t, halfFailed)
		server.github.setWorkflowRuns(halfRecorded.repo, halfRecorded.head, halfFailed, halfNamed)
		requireCI(t, halfRecorded.read(t), "unread", "read_failed", halfRecorded.head, "")
	})

	listingFails := ambiguousSceneOf(rows, rulesRepo, 40)
	t.Run("dispatch results reads unread a name whose suites no delivery recorded, at a head whose listing GitHub answers with an error", func(t *testing.T) {
		one := listingFails.attempt(1, ambiguousAYAML, "pull_request", 1, listingFails.at(0, 0), "success")
		two := listingFails.attempt(2, ambiguousBYAML, "pull_request", 1, listingFails.at(1, 0), "success")
		listingFails.open(t, "RAW", "A listing GitHub answers with an error", "listed / test")
		listingFails.serve(t, listingFails.run(1, one, "listed / test", "success", listingFails.at(0, 10)),
			listingFails.run(2, two, "listed / test", "success", listingFails.at(1, 10)))
		server.github.failWorkflowRuns(listingFails.repo, listingFails.head, http.StatusBadGateway)
		requireCI(t, listingFails.read(t), "unread", "read_failed", listingFails.head, "")
	})

	t.Run("before the CI reconcile's pass, the stored check state of each row reads as dispatch results read it, unread where the record lacks a suite", func(t *testing.T) {
		server.requireStoredStates(t, rows.all()...)
	})

	t.Run("the CI reconcile's one pass reads whole each head whose settle asked for it", func(t *testing.T) {
		for _, scene := range []*ambiguousScene{unknownSuite, halfRecorded, listingFails} {
			testwait.Eventually(t, fmt.Sprintf("a settle to ask for a whole read of %s#%d at %s", scene.repo, scene.number, scene.head), func() bool {
				return ambiguousWholeRead(t, server, scene.repo, scene.number) == scene.head
			})
		}
		server.reconcileOnce(t)
	})

	t.Run("dispatch results reads LINUX-3358's check without deliveries a pass from check run 149586833002 once the reconcile listed its workflow runs", func(t *testing.T) {
		check := rows.read(t, linuxWithheld, ambiguousInfra, ambiguousLinuxHead, "c-unit")
		requireCI(t, check, "pass", "success", ambiguousLinuxHead, "ci-run:149586833002")
		if listed := ambiguousListings(server, ambiguousInfra, ambiguousLinuxHead); listed != 1 {
			t.Errorf("GitHub was asked for the workflow runs of %s %d times, want once, by the reconcile", ambiguousLinuxHead, listed)
		}
	})

	t.Run("dispatch results gives INFRA-6274's check without deliveries no result once the reconcile listed its workflow runs", func(t *testing.T) {
		check := rows.read(t, uiWithheld, ambiguousLegion, ambiguousUIHead, "c-ui")
		requireCI(t, check, "no_result", "skipped", ambiguousUIHead, "")
		ambiguousRequireNone(t, check)
	})

	t.Run("dispatch results reads the half-recorded head's pass from the named workflow once the reconcile listed the missing suite", func(t *testing.T) {
		requireCI(t, halfRecorded.read(t), "pass", "success", halfRecorded.head, ambiguousResultOf(halfPassed))
	})

	t.Run("dispatch results still reads unread the name whose head's listing GitHub answered with an error", func(t *testing.T) {
		requireCI(t, listingFails.read(t), "unread", "read_failed", listingFails.head, "")
		if listed := ambiguousListings(server, listingFails.repo, listingFails.head); listed != 1 {
			t.Errorf("GitHub was asked for the workflow runs of %s %d times, want once, by the reconcile's pass", listingFails.head, listed)
		}
	})

	t.Run("dispatch results reads unread the named workflow's name whose other suite the listing did not give, and no settle asks again", func(t *testing.T) {
		check := unknownSuite.read(t)
		requireCI(t, check, "unread", "read_failed", unknownSuite.head, "")
		requireDetail(t, check, strconv.FormatInt(unknownOther.CheckSuiteID, 10), "did not give")
		testwait.Eventually(t, "the settles after the pass to leave the head asking for no whole read", func() bool {
			return !ambiguousOwes(t, server, unknownSuite.issue) && ambiguousWholeRead(t, server, unknownSuite.repo, unknownSuite.number) == ""
		})
		if listed := ambiguousListings(server, unknownSuite.repo, unknownSuite.head); listed != 1 {
			t.Errorf("GitHub was asked for the workflow runs of %s %d times, want once", unknownSuite.head, listed)
		}
	})

	t.Run("the stored check state of each row reads as dispatch results read it, from the records the webhooks fed", func(t *testing.T) {
		server.requireStoredStates(t, rows.all()...)
	})
}
