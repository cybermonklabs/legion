package main

import (
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

const (
	ambiguousInfraEvent            = "acme/infra"
	ambiguousBenchEvent            = "acme/bench"
	ambiguousLegionEvent           = "cybermonklabs/legion"
	ambiguousLinuxHeadEvent        = "3c49b5c038a1488fa186b1f9cf2982f0a272b697"
	ambiguousLinuxNumberEvent      = 11535
	ambiguousBetHeadEvent          = "6a8e1cf1ea72f54e813e6916406d0ebca9598a94"
	ambiguousBetNumberEvent        = 2252
	ambiguousUIHeadEvent           = "c2e092aa42541f19d5b11b3959fe4df4e6f74641"
	ambiguousUINumberEvent         = 6274
	ambiguousUnitTestsEvent        = "unit-tests-2 / test"
	ambiguousPullRequestYAMLEvent  = ".github/workflows/pull-request.yaml"
	ambiguousRequiredJobsYAMLEvent = ".github/workflows/run-required-jobs.yaml"
	ambiguousCIYAMLEvent           = ".github/workflows/ci.yaml"
	ambiguousAYAMLEvent            = ".github/workflows/a.yaml"
	ambiguousBYAMLEvent            = ".github/workflows/b.yaml"
	ambiguousNamedYAMLEvent        = ".github/workflows/named.yaml"
	ambiguousOtherYAMLEvent        = ".github/workflows/other.yaml"
)

type ambiguousRowsEvent struct {
	server *rulesServerEvent
	mu     sync.Mutex
	keys   []string
	wants  map[string]rulesStateWantEvent
}

func (r *ambiguousRowsEvent) read(t *testing.T, issue, repo, head, check string) rulesCheckEvent {
	t.Helper()
	read := r.server.results(t, issue, check, "")
	key := issue + "/" + check
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, held := r.wants[key]; !held {
		r.keys = append(r.keys, key)
	}
	r.wants[key] = rulesReadWantEvent(t, issue, repo, head, read)
	return read
}

func (r *ambiguousRowsEvent) requireStored(t *testing.T, issue, check string) {
	t.Helper()
	r.mu.Lock()
	want := r.wants[issue+"/"+check]
	r.mu.Unlock()
	r.server.requireStoredStates(t, want)
}

func (r *ambiguousRowsEvent) all() []rulesStateWantEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	wants := make([]rulesStateWantEvent, len(r.keys))
	for index, key := range r.keys {
		wants[index] = r.wants[key]
	}
	return wants
}

type ambiguousSceneEvent struct {
	rows       *ambiguousRowsEvent
	repo, head string
	number, k  int
	issue      string
	placed     map[string]int
}

func ambiguousSceneOfEvent(rows *ambiguousRowsEvent, repo string, k int) *ambiguousSceneEvent {
	return &ambiguousSceneEvent{rows: rows, repo: repo, head: fmt.Sprintf("7388a%035d", k), number: 7300 + k, k: k, placed: map[string]int{}}
}

func (s *ambiguousSceneEvent) at(minute, second int) string {
	return time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC).
		Add(time.Duration(s.k)*time.Hour + time.Duration(minute)*time.Minute + time.Duration(second)*time.Second).
		Format(time.RFC3339)
}

func (s *ambiguousSceneEvent) attempt(n int, path, event string, number int, start, conclusion string) rulesWorkflowRunEvent {
	return rulesWorkflowRunEvent{
		ID: 48700000000 + int64(s.k*100+n), CheckSuiteID: 131700000000 + int64(s.k*100+n),
		Path: path, Event: event, RunAttempt: number, RunStartedAt: start, Conclusion: conclusion,
	}
}

func (s *ambiguousSceneEvent) run(n int, attempt rulesWorkflowRunEvent, name, conclusion, start string) map[string]any {
	id := 149700000000 + int64(s.k*100+n)
	run := rulesSuiteRunEvent(id, name, conclusion, attempt.CheckSuiteID, start)
	run["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", s.repo, attempt.ID, id)
	if started, err := time.Parse(time.RFC3339, start); err == nil && conclusion != "" {
		run["completed_at"] = started.Add(time.Minute).Format(time.RFC3339)
	}
	s.placed[strconv.FormatInt(id, 10)] = attempt.RunAttempt
	return run
}

func (s *ambiguousSceneEvent) open(t *testing.T, project, title, name string) {
	t.Helper()
	s.issue = ambiguousOpenEvent(t, s.rows.server, project, title, s.repo, s.number, s.head, ambiguousCheckEvent("c-ci", name))
}

func (s *ambiguousSceneEvent) post(t *testing.T, runs []map[string]any, attempts ...rulesWorkflowRunEvent) {
	t.Helper()
	ambiguousSendHead(t, s.rows.server, s.repo, s.head, s.number, runs, s.placed, attempts...)
}

func (s *ambiguousSceneEvent) checks(t *testing.T, runs ...map[string]any) {
	t.Helper()
	s.rows.server.listener.sendCheckRuns(t, s.repo, s.head, s.number, runs...)
}

func (s *ambiguousSceneEvent) deliver(t *testing.T, attempts ...rulesWorkflowRunEvent) {
	t.Helper()
	s.rows.server.listener.sendWorkflowRuns(t, s.repo, s.head, s.number, attempts...)
}

func (s *ambiguousSceneEvent) complete(t *testing.T, attempt rulesWorkflowRunEvent, count int) {
	t.Helper()
	s.rows.server.listener.sendCheckSuite(t, s.repo, s.head, s.number, rulesCheckSuite{
		ID: attempt.CheckSuiteID, App: map[string]any{"id": rulesActionsAppEvent, "slug": rulesActionsAppSlugEvent}, Count: count,
	})
}

func (s *ambiguousSceneEvent) read(t *testing.T) rulesCheckEvent {
	t.Helper()
	return s.rows.read(t, s.issue, s.repo, s.head, "c-ci")
}

func ambiguousCheckEvent(id, name string) string {
	return rulesCheckBlockEvent(id, fmt.Sprintf("ci_check=%q ", name), "The job "+name+" passes at the head.")
}

func ambiguousOpenEvent(t *testing.T, server *rulesServerEvent, project, title, repo string, number int, head, checks string) string {
	t.Helper()
	issue := server.issue(t, project, title, repo, checks)
	server.openPullRequest(t, issue, repo, number, head)
	return issue
}

// The captured heads of the check c-ambiguous-surface: through dispatch results, with each
// check_run, workflow_run, workflow_job and check_suite delivery posted to the listener as GitHub
// posts it, whose copy Dispatch's CI-lane intake writes into Dispatch's CI record, the server built
// from the head counts the runs R11d counts, passes the LINUX-3358 case from the workflow the map
// names once it names one, and takes the copies of a partial re-run for no second job. The record of
// a head serves each pull request at that head, whichever pull request its deliveries named. At the
// end the stored check state of each row reads as dispatch results last read it, and no process of
// the test reads CI at GitHub: the results read and the check states settler read Dispatch's record
// alone.
//
// The heads have a test of their own because they post some thousand deliveries, one at a time.
func TestResultsRulesReadTheCapturedHeadsInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
	rows := &ambiguousRowsEvent{server: server, wants: map[string]rulesStateWantEvent{}}
	const (
		infraWithout = "7388000000000000000000000000000000000e01"
		infraWith    = "7388000000000000000000000000000000000e02"
	)
	server.github.setMainOf(ambiguousInfraEvent, infraWithout, "app_id: 15368\n")
	server.project(t, "RAI", "")
	server.importRepo(t, "RAI", ambiguousInfraEvent, "main")

	linuxRuns := rulesFixtureEvent[map[string]any](t, "check-runs-two-workflows.jsonl")
	linuxListing := rulesFixtureEvent[rulesWorkflowRunEvent](t, "workflow-runs-two-workflows.jsonl")
	rerun := rulesFixtureEvent[rulesWorkflowRunEvent](t, "workflow-run-attempts-rerun.jsonl")
	linux := ambiguousOpenEvent(t, server, "RAI", "LINUX-3358's two runs of unit-tests-2 / test", ambiguousInfraEvent, ambiguousLinuxNumberEvent, ambiguousLinuxHeadEvent,
		ambiguousCheckEvent("c-unit", ambiguousUnitTestsEvent)+ambiguousCheckEvent("c-select", "select"))
	linuxAttempts := append(slices.DeleteFunc(slices.Clone(linuxListing), func(run rulesWorkflowRunEvent) bool {
		return slices.ContainsFunc(rerun, func(attempt rulesWorkflowRunEvent) bool { return attempt.ID == run.ID })
	}), rerun...)
	ambiguousPostHead(t, server, ambiguousInfraEvent, ambiguousLinuxHeadEvent, ambiguousLinuxNumberEvent, linuxRuns,
		ambiguousNewestOfEachName(t, linuxRuns, linuxAttempts), linuxAttempts...)

	t.Run("dispatch results reads LINUX-3358's check a pass from check run 149587544943 with no workflows entry, the dispatched run not counted", func(t *testing.T) {
		check := rows.read(t, linux, ambiguousInfraEvent, ambiguousLinuxHeadEvent, "c-unit")
		requireCIEvent(t, check, "pass", "success", ambiguousLinuxHeadEvent, "ci-run:149587544943")
		requireDerivedEvent(t, check, "ci-run:149587544943", "pass", rulesActionsAppSlugEvent)
		rows.requireStored(t, linux, "c-unit")
	})

	t.Run("dispatch results reads select a pass from check run 149598942422 of the captured re-run of workflow run 48668129440", func(t *testing.T) {
		check := rows.read(t, linux, ambiguousInfraEvent, ambiguousLinuxHeadEvent, "c-select")
		requireCIEvent(t, check, "pass", "success", ambiguousLinuxHeadEvent, "ci-run:149598942422")
		requireDerivedEvent(t, check, "ci-run:149598942422", "pass", rulesActionsAppSlugEvent)
	})

	t.Run("dispatch architecture-sync imports the infra repository's map, which names run-required-jobs.yaml for unit-tests-2 / test", func(t *testing.T) {
		server.github.setMainOf(ambiguousInfraEvent, infraWith,
			fmt.Sprintf("app_id: 15368\nworkflows:\n  %s: %s\n", ambiguousUnitTestsEvent, ambiguousRequiredJobsYAMLEvent))
		server.syncRepo(t, "RAI", ambiguousInfraEvent, "main", infraWith)
	})

	t.Run("dispatch results reads LINUX-3358's check a pass from check run 149586833002 of the named workflow", func(t *testing.T) {
		check := rows.read(t, linux, ambiguousInfraEvent, ambiguousLinuxHeadEvent, "c-unit")
		requireCIEvent(t, check, "pass", "success", ambiguousLinuxHeadEvent, "ci-run:149586833002")
		requireDerivedEvent(t, check, "ci-run:149586833002", "pass", rulesActionsAppSlugEvent)
	})

	t.Run("dispatch results reads absent, naming it, a head whose one run of unit-tests-2 / test is of pull-request.yaml", func(t *testing.T) {
		scene := ambiguousSceneOfEvent(rows, ambiguousInfraEvent, 1)
		suite := scene.attempt(1, ambiguousPullRequestYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
		only := scene.run(1, suite, ambiguousUnitTestsEvent, "success", scene.at(0, 10))
		scene.open(t, "RAI", "One run of pull-request.yaml", ambiguousUnitTestsEvent)
		scene.post(t, []map[string]any{only}, suite)
		check := scene.read(t)
		requireCIEvent(t, check, "no_result", "absent", scene.head, "")
		requireDetailEvent(t, check, ambiguousPullRequestYAMLEvent, ambiguousIDEvent(only))
	})

	t.Run("dispatch results reads a pass at a head whose one run of unit-tests-2 / test is of run-required-jobs.yaml", func(t *testing.T) {
		scene := ambiguousSceneOfEvent(rows, ambiguousInfraEvent, 2)
		suite := scene.attempt(1, ambiguousRequiredJobsYAMLEvent, "workflow_dispatch", 1, scene.at(0, 0), "success")
		only := scene.run(1, suite, ambiguousUnitTestsEvent, "success", scene.at(0, 10))
		scene.open(t, "RAI", "One run of run-required-jobs.yaml", ambiguousUnitTestsEvent)
		scene.post(t, []map[string]any{only}, suite)
		requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(only))
	})

	t.Run("dispatch results reads LINUX-3358's check a pass from check run 149586833002 at a second pull request of its head, whose deliveries named only the first, and asks GitHub nothing for CI", func(t *testing.T) {
		withheld := ambiguousOpenEvent(t, server, "RAI", "LINUX-3358's head at a second pull request", ambiguousInfraEvent, ambiguousLinuxNumberEvent+1, ambiguousLinuxHeadEvent,
			ambiguousCheckEvent("c-unit", ambiguousUnitTestsEvent))
		check := rows.read(t, withheld, ambiguousInfraEvent, ambiguousLinuxHeadEvent, "c-unit")
		requireCIEvent(t, check, "pass", "success", ambiguousLinuxHeadEvent, "ci-run:149586833002")
		server.github.requireAskedNothingForCI(t)
	})
	requireAmbiguousRowsEvent(t, rows)
}

func TestResultsRulesReadCapturedRerunsAndSkippedJobsInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
	rows := &ambiguousRowsEvent{server: server, wants: map[string]rulesStateWantEvent{}}
	const (
		infraWith  = "7388000000000000000000000000000000000e02"
		root       = "test-tasks-root-and-lint"
		dispatchUI = "dispatch-ui / dispatch-ui-share"
		superfans  = "superfans-scanners / test"
	)
	server.github.setMainOf(ambiguousInfraEvent, infraWith,
		fmt.Sprintf("app_id: 15368\nworkflows:\n  %s: %s\n", ambiguousUnitTestsEvent, ambiguousRequiredJobsYAMLEvent))
	server.project(t, "RAI", "")
	server.importRepo(t, "RAI", ambiguousInfraEvent, "main")
	server.syncRepo(t, "RAI", ambiguousInfraEvent, "main", infraWith)
	server.project(t, "RAW", "")

	t.Run("dispatch results reads superfans-scanners / test a pass from the captured partial re-run of suite 124668340223, its copy no second job", func(t *testing.T) {
		scene := ambiguousSceneOfEvent(rows, ambiguousInfraEvent, 3)
		runs := rulesFixtureEvent[map[string]any](t, "check-runs-partial-rerun.jsonl")
		attempts := rulesFixtureEvent[rulesWorkflowRunEvent](t, "workflow-run-attempts-partial-rerun.jsonl")
		scene.open(t, "RAI", "The captured partial re-run", superfans)
		ambiguousPostHead(t, server, scene.repo, scene.head, scene.number, runs, ambiguousNewestOfEachName(t, runs, attempts), attempts...)
		check := scene.read(t)
		requireCIEvent(t, check, "pass", "success", scene.head, "ci-run:140785496313")
		requireDerivedEvent(t, check, "ci-run:140785496313", "pass", rulesActionsAppSlugEvent)
	})

	t.Run("dispatch results reads BET-2252's check a pass from check run 149628693495, not the skipped run of ci-by-hand.yml", func(t *testing.T) {
		runs := rulesFixtureEvent[map[string]any](t, "check-runs-skipped-run.jsonl")
		bet := ambiguousOpenEvent(t, server, "RAW", "BET-2252's skipped run of test-tasks-root-and-lint", ambiguousBenchEvent, ambiguousBetNumberEvent, ambiguousBetHeadEvent,
			ambiguousCheckEvent("c-root", root))
		ambiguousPostHead(t, server, ambiguousBenchEvent, ambiguousBetHeadEvent, ambiguousBetNumberEvent, runs, nil,
			rulesFixtureEvent[rulesWorkflowRunEvent](t, "workflow-runs-skipped-run.jsonl")...)
		check := rows.read(t, bet, ambiguousBenchEvent, ambiguousBetHeadEvent, "c-root")
		requireCIEvent(t, check, "pass", "success", ambiguousBetHeadEvent, "ci-run:149628693495")
		requireDerivedEvent(t, check, "ci-run:149628693495", "pass", rulesActionsAppSlugEvent)
	})

	t.Run("dispatch results gives INFRA-6274's check no result: the dispatched pass does not count and the pull request's run was skipped", func(t *testing.T) {
		ui := ambiguousOpenEvent(t, server, "RAW", "INFRA-6274's dispatched pass", ambiguousLegionEvent, ambiguousUINumberEvent, ambiguousUIHeadEvent, ambiguousCheckEvent("c-ui", dispatchUI))
		ambiguousPostHead(t, server, ambiguousLegionEvent, ambiguousUIHeadEvent, ambiguousUINumberEvent, rulesFixtureEvent[map[string]any](t, "check-runs-dispatched-pass.jsonl"), nil,
			rulesFixtureEvent[rulesWorkflowRunEvent](t, "workflow-runs-dispatched-pass.jsonl")...)
		check := rows.read(t, ui, ambiguousLegionEvent, ambiguousUIHeadEvent, "c-ui")
		requireCIEvent(t, check, "no_result", "skipped", ambiguousUIHeadEvent, "")
		ambiguousRequireNoneEvent(t, check)
	})

	t.Run("dispatch results gives INFRA-6274's check no result at a second pull request of its head, whose deliveries named only the first, and asks GitHub nothing for CI", func(t *testing.T) {
		withheld := ambiguousOpenEvent(t, server, "RAW", "INFRA-6274's head at a second pull request", ambiguousLegionEvent, ambiguousUINumberEvent+1, ambiguousUIHeadEvent, ambiguousCheckEvent("c-ui", dispatchUI))
		check := rows.read(t, withheld, ambiguousLegionEvent, ambiguousUIHeadEvent, "c-ui")
		requireCIEvent(t, check, "no_result", "skipped", ambiguousUIHeadEvent, "")
		ambiguousRequireNoneEvent(t, check)
		server.github.requireAskedNothingForCI(t)
	})
	requireAmbiguousRowsEvent(t, rows)
}

func requireAmbiguousRowsEvent(t *testing.T, rows *ambiguousRowsEvent) {
	t.Helper()

	t.Run("the stored check state of each row reads as dispatch results last read it, from the record the webhooks fed", func(t *testing.T) {
		rows.server.requireStoredStates(t, rows.all()...)
	})

	t.Run("no process of the test read CI at GitHub: the results reads and the settles read Dispatch's CI record alone", func(t *testing.T) {
		rows.server.github.requireAskedNothingForCI(t)
	})
}

// The rows of the check c-ambiguous-surface that need no captured head: through dispatch results,
// the server built from the head counts the runs R11d counts, lets the suite of the latest run of
// one workflow decide, tells a re-run from a second job of one name by the recorded attempts, and
// lets no skipped run replace a run of its name. Each row has a head and an issue of its own, so no
// row's runs or suites reach another's read. A name a gap of the record touches reads unread
// (read_failed), with a detail that names the gap, whatever its runs say: a suite that has not
// completed, a GitHub Actions suite with no workflow run, a suite whose attempts the record holds
// with a hole, and a suite whose check_suite counts more runs than the record holds; a head no
// delivery reached reads unread at every name. Where a row needs a completed suite that holds a run
// not yet concluded, the suite's check_suite completion reaches Dispatch before the run's own
// completion, as GitHub's deliveries can arrive in any order. The missing deliveries of three rows
// arrive late, and their reads follow. Before the late deliveries and after them, the stored check
// state of each row reads as dispatch results last read it, and no process of the test reads CI at
// GitHub.
//
// The mutants each changed row catches are named above it.
func TestResultsRulesReadTwoRunsOfOneNameAsAmbiguousInEventMode(t *testing.T) {
	runAmbiguousResultCasesEvent(t, "workflow transitions")
}

func TestResultsRulesSelectWorkflowsAndJobsInEventMode(t *testing.T) {
	runAmbiguousResultCasesEvent(t, "workflow and job selection")
}

func TestResultsRulesSelectJobsAndAppsInEventMode(t *testing.T) {
	runAmbiguousResultCasesEvent(t, "job and app selection")
}

func TestResultsRulesReadLateAndMissingDeliveriesInEventMode(t *testing.T) {
	runAmbiguousResultCasesEvent(t, "late and missing deliveries")
}

func runAmbiguousResultCasesEvent(t *testing.T, group string) {
	t.Helper()
	t.Parallel()
	const (
		widgetsMap = "7388000000000000000000000000000000000e03"
		named      = "named / test"
		excluded   = "excluded / test"
		rise       = "rise / test"
		fall       = "fall / test"
		half       = "half / test"
		otherApp   = "other-app / test"
		oldJob     = "old-job"
		mappedOne  = "m1 / test"
		mappedTwo  = "m2 / test"
	)
	ran := false
	runGroup := func(name string, cases func(*testing.T, *ambiguousRowsEvent, *ambiguousHeadCasesEvent)) {
		if name != group {
			return
		}
		ran = true
		t.Run(name, func(t *testing.T) {
			server := startRulesServerEvent(t)
			rows := &ambiguousRowsEvent{server: server, wants: map[string]rulesStateWantEvent{}}
			server.github.setMain(widgetsMap, fmt.Sprintf(
				"app_id: 15368\napps:\n  %s: %d\nchecks:\n  %s:\n    - %s\n    - %s\nworkflows:\n  %s: %s\n  %s: %s\n  %s: %s\n  %s: %s\n  %s: %s\n",
				otherApp, rulesOwnCIAppEvent, oldJob, mappedOne, mappedTwo,
				named, ambiguousNamedYAMLEvent, excluded, ambiguousNamedYAMLEvent, rise, ambiguousNamedYAMLEvent, fall, ambiguousNamedYAMLEvent, half, ambiguousNamedYAMLEvent))
			server.project(t, "RAW", "")
			server.importFrom(t, "RAW")
			t.Run("dispatch architecture-sync imports acme/widgets's map, which names workflows, an App and maps old-job to two names", func(t *testing.T) {
				server.sync(t, "RAW", widgetsMap)
			})
			cases(t, rows, &ambiguousHeadCasesEvent{})
			requireAmbiguousRowsEvent(t, rows)
		})
	}

	runGroup("workflow transitions", func(t *testing.T, rows *ambiguousRowsEvent, heads *ambiguousHeadCasesEvent) {
		addHead := heads.add

		addHead("dispatch results reads unread, with no result, a check at a head no delivery reached, saying that Dispatch's CI record holds no row of it", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 41)
			scene.open(t, "RAW", "A head no delivery reached", "bare / test")
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "unread", "read_failed", scene.head, "")
			requireDetailEvent(t, check, "no row of the head")
			ambiguousRequireNoneEvent(t, check)
		})

		addHead("dispatch results reads absent, naming its event, a run of a workflow_dispatch suite alone", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 4)
			suite := scene.attempt(1, ".github/workflows/by-hand.yaml", "workflow_dispatch", 1, scene.at(0, 0), "success")
			only := scene.run(1, suite, "by-hand / test", "success", scene.at(0, 10))
			scene.open(t, "RAW", "A dispatched run alone", "by-hand / test")
			scene.post(t, []map[string]any{only}, suite)
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "no_result", "absent", scene.head, "")
			requireDetailEvent(t, check, ambiguousIDEvent(only), "event workflow_dispatch")
		})

		addHead("dispatch results reads the pass of a counted suite beside a skipped run of a counted suite of another file", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 5)
			pullRequest := scene.attempt(1, ambiguousAYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			push := scene.attempt(2, ambiguousBYAMLEvent, "push", 1, scene.at(1, 0), "success")
			passed := scene.run(1, pullRequest, "beside / test", "success", scene.at(0, 10))
			scene.open(t, "RAW", "A skipped run beside a pass", "beside / test")
			scene.post(t, []map[string]any{passed, scene.run(2, push, "beside / test", "skipped", scene.at(1, 10))}, pullRequest, push)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(passed))
		})

		addHead("dispatch results keeps the first attempt's pass where the re-run of a one-job suite was skipped", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 6)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			passed := scene.run(1, first, "rerun / test", "success", scene.at(0, 10))
			scene.open(t, "RAW", "A skipped re-run", "rerun / test")
			scene.post(t, []map[string]any{passed, scene.run(2, second, "rerun / test", "skipped", scene.at(30, 10))}, first, second)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(passed))
		})

		addHead("dispatch results reads the fail of a one-job suite's failed re-run", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 7)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "failure")
			failed := scene.run(2, second, "rerun / test", "failure", scene.at(30, 10))
			scene.open(t, "RAW", "A failed re-run", "rerun / test")
			scene.post(t, []map[string]any{scene.run(1, first, "rerun / test", "success", scene.at(0, 10)), failed}, first, second)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOfEvent(failed))
		})

		addHead("dispatch results reads ambiguous two jobs of one name in one attempt that disagree, naming each with its attempt", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 8)
			only := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			runs := []map[string]any{
				scene.run(1, only, "twice / test", "failure", scene.at(0, 10)),
				scene.run(2, only, "twice / test", "success", scene.at(0, 12)),
			}
			scene.open(t, "RAW", "Two jobs of one name that disagree", "twice / test")
			scene.post(t, runs, only)
			t.Parallel()
			ambiguousRequireTwoJobsEvent(t, scene.read(t), scene.head, []int{1}, runs...)
		})

		addHead("dispatch results reads the pass of two jobs of one name in one attempt that both passed", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 9)
			only := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			later := scene.run(2, only, "twice / test", "success", scene.at(0, 12))
			scene.open(t, "RAW", "Two jobs of one name that both passed", "twice / test")
			scene.post(t, []map[string]any{scene.run(1, only, "twice / test", "success", scene.at(0, 10)), later}, only)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(later))
		})

		addHead("dispatch results reads unread, with no result, a fail and a later pass of one name in a suite whose first attempt the record lacks", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 10)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			runs := []map[string]any{
				scene.run(1, first, "unrecorded / test", "failure", scene.at(0, 10)),
				scene.run(2, second, "unrecorded / test", "success", scene.at(30, 10)),
			}
			scene.open(t, "RAW", "A fail and a pass of a suite whose attempts are not recorded", "unrecorded / test")
			scene.post(t, runs, second)
			t.Parallel()
			ambiguousRequireGap(t, scene.read(t), scene.head, second.CheckSuiteID, ambiguousAttemptHole)
		})

		addHead("dispatch results reads unread, with no result, two passes of one name in a suite whose first attempt the record lacks", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 11)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			later := scene.run(2, second, "unrecorded / test", "success", scene.at(30, 10))
			scene.open(t, "RAW", "Two passes of a suite whose attempts are not recorded", "unrecorded / test")
			scene.post(t, []map[string]any{scene.run(1, first, "unrecorded / test", "success", scene.at(0, 10)), later}, second)
			t.Parallel()
			ambiguousRequireGap(t, scene.read(t), scene.head, second.CheckSuiteID, ambiguousAttemptHole)
		})

		addHead("dispatch results reads unread a running run's suite beside a pass, not_completed, naming the run, once the suite's completion reaches the record ahead of the run's, then the pass once it completes skipped", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 12)
			done := scene.attempt(1, ambiguousAYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			running := scene.attempt(2, ambiguousBYAMLEvent, "pull_request", 1, scene.at(1, 0), "")
			passed := scene.run(1, done, "wait / test", "success", scene.at(0, 10))
			pending := scene.run(2, running, "wait / test", "", scene.at(1, 10))
			scene.open(t, "RAW", "A running run beside a pass that completes skipped", "wait / test")
			scene.post(t, []map[string]any{passed}, done)
			scene.checks(t, pending)
			scene.deliver(t, running)
			t.Parallel()
			ambiguousRequireGap(t, scene.read(t), scene.head, running.CheckSuiteID, ambiguousSuiteRunning)

			scene.complete(t, running, 1)
			check := scene.read(t)
			requireCIEvent(t, check, "no_result", "not_completed", scene.head, "")
			requireDetailEvent(t, check, ambiguousIDEvent(pending), ambiguousBYAMLEvent, scene.at(1, 10))
			rows.requireStored(t, scene.issue, "c-ci")

			scene.checks(t, scene.run(2, running, "wait / test", "skipped", scene.at(1, 10)))
			running.Conclusion = "success"
			scene.deliver(t, running)
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(passed))
		})

		addHead("dispatch results reads not_completed a running run beside a pass, its suite's completion recorded ahead of the run's, then ambiguous once it completes with a pass of another file", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 13)
			done := scene.attempt(1, ambiguousAYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			running := scene.attempt(2, ambiguousBYAMLEvent, "pull_request", 1, scene.at(1, 0), "")
			passed := scene.run(1, done, "wait / test", "success", scene.at(0, 10))
			pending := scene.run(2, running, "wait / test", "", scene.at(1, 10))
			scene.open(t, "RAW", "A running run beside a pass that completes with a pass", "wait / test")
			scene.post(t, []map[string]any{passed}, done)
			scene.checks(t, pending)
			scene.deliver(t, running)
			scene.complete(t, running, 1)
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "no_result", "not_completed", scene.head, "")
			requireDetailEvent(t, check, ambiguousIDEvent(pending), ambiguousBYAMLEvent)
			rows.requireStored(t, scene.issue, "c-ci")

			later := scene.run(2, running, "wait / test", "success", scene.at(1, 10))
			scene.checks(t, later)
			running.Conclusion = "success"
			scene.deliver(t, running)
			check = scene.read(t)
			requireCIEvent(t, check, "no_result", "ambiguous", scene.head, "")
			requireDetailEvent(t, check, append(ambiguousURLsEvent(passed, later), ambiguousAYAMLEvent, ambiguousBYAMLEvent,
				strconv.FormatInt(done.ID, 10), strconv.FormatInt(running.ID, 10))...)
			ambiguousRequireOfferEvent(t, check, true)
			ambiguousRequireNoneEvent(t, check)
		})

		addHead("dispatch results reads unread the named workflow's pass beside a running suite of a workflow the map excludes, then the pass once that suite's completion reaches the record ahead of its run's", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 14)
			kept := scene.attempt(1, ambiguousNamedYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			dropped := scene.attempt(2, ambiguousOtherYAMLEvent, "pull_request", 1, scene.at(1, 0), "")
			passed := scene.run(1, kept, excluded, "success", scene.at(0, 10))
			scene.open(t, "RAW", "A run of an excluded workflow", excluded)
			scene.post(t, []map[string]any{passed}, kept)
			scene.checks(t, scene.run(2, dropped, excluded, "", scene.at(1, 10)))
			scene.deliver(t, dropped)
			t.Parallel()
			ambiguousRequireGap(t, scene.read(t), scene.head, dropped.CheckSuiteID, ambiguousSuiteRunning)

			scene.complete(t, dropped, 1)
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(passed))
		})
		heads.run(t, "read initial heads")
	})

	runGroup("workflow and job selection", func(t *testing.T, rows *ambiguousRowsEvent, heads *ambiguousHeadCasesEvent) {
		addHead := heads.add

		addHead("dispatch results reads two pull_request suites of one workflow file by the suite of the latest run", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 15)
			older := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			newer := scene.attempt(2, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(5, 0), "success")
			latest := scene.run(2, newer, "same-file / test", "success", scene.at(5, 10))
			scene.open(t, "RAW", "Two pull_request suites of one file", "same-file / test")
			scene.post(t, []map[string]any{scene.run(1, older, "same-file / test", "failure", scene.at(0, 10)), latest}, older, newer)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(latest))
		})

		addHead("dispatch results reads a push and a pull_request suite of one workflow file by the suite of the latest run", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 16)
			push := scene.attempt(1, ambiguousCIYAMLEvent, "push", 1, scene.at(0, 0), "success")
			pullRequest := scene.attempt(2, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(5, 0), "failure")
			latest := scene.run(2, pullRequest, "same-file / test", "failure", scene.at(5, 10))
			scene.open(t, "RAW", "A push and a pull_request suite of one file", "same-file / test")
			scene.post(t, []map[string]any{scene.run(1, push, "same-file / test", "success", scene.at(0, 10)), latest}, push, pullRequest)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOfEvent(latest))
		})

		addHead("dispatch results reads the older suite's run of one workflow file where the newer suite's run was skipped", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 17)
			older := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			newer := scene.attempt(2, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(5, 0), "success")
			passed := scene.run(1, older, "same-file / test", "success", scene.at(0, 10))
			scene.open(t, "RAW", "The newer suite's run skipped", "same-file / test")
			scene.post(t, []map[string]any{passed, scene.run(2, newer, "same-file / test", "skipped", scene.at(5, 10))}, older, newer)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(passed))
		})

		addHead("dispatch results reads ambiguous two counting suites of two workflow files whose runs both passed", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 18)
			one := scene.attempt(1, ambiguousAYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			two := scene.attempt(2, ambiguousBYAMLEvent, "push", 1, scene.at(1, 0), "success")
			runs := []map[string]any{
				scene.run(1, one, "files / test", "success", scene.at(0, 10)),
				scene.run(2, two, "files / test", "success", scene.at(1, 10)),
			}
			scene.open(t, "RAW", "Two files whose runs both passed", "files / test")
			scene.post(t, runs, one, two)
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "no_result", "ambiguous", scene.head, "")
			requireDetailEvent(t, check, append(ambiguousURLsEvent(runs...), ambiguousAYAMLEvent, ambiguousBYAMLEvent,
				strconv.FormatInt(one.ID, 10), strconv.FormatInt(two.ID, 10))...)
			ambiguousRequireOfferEvent(t, check, true)
			ambiguousRequireNoneEvent(t, check)
		})

		addHead("dispatch results reads ambiguous two suites of one workflow file whose older suite holds the run of the higher id with another outcome", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 19)
			older := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			newer := scene.attempt(2, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(5, 0), "failure")
			runs := []map[string]any{
				scene.run(1, newer, "same-file / test", "failure", scene.at(5, 10)),
				scene.run(2, older, "same-file / test", "success", scene.at(6, 10)),
			}
			scene.open(t, "RAW", "The older suite holds the higher run id", "same-file / test")
			scene.post(t, runs, older, newer)
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "no_result", "ambiguous", scene.head, "")
			requireDetailEvent(t, check, append(ambiguousURLsEvent(runs...), strconv.FormatInt(older.ID, 10), strconv.FormatInt(newer.ID, 10),
				"Re-run the job in the newest workflow run, or push a new head.")...)
			ambiguousRequireOfferEvent(t, check, false)
			ambiguousRequireNoneEvent(t, check)
		})

		addHead("dispatch results reads the pass of two suites of one workflow file whose older suite holds the run of the higher id with the same outcome", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 44)
			older := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			newer := scene.attempt(2, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(5, 0), "success")
			latest := scene.run(2, older, "same-file / test", "success", scene.at(6, 10))
			scene.open(t, "RAW", "Two suites of one file agree", "same-file / test")
			scene.post(t, []map[string]any{scene.run(1, newer, "same-file / test", "success", scene.at(5, 10)), latest}, older, newer)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(latest))
		})

		addHead("dispatch results reads ambiguous a suite whose copy of its fail, made by a partial re-run of another job, is the latest run of the name, beside a newer suite's pass", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 43)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			other := scene.attempt(2, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(5, 0), "success")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "failure")
			runs := []map[string]any{
				scene.run(1, first, "rank / test", "failure", scene.at(0, 10)),
				scene.run(2, other, "rank / test", "success", scene.at(5, 10)),
			}
			scene.open(t, "RAW", "A copy is the latest run", "rank / test")
			scene.post(t, append(slices.Clone(runs), scene.run(3, second, "rank / test", "failure", scene.at(0, 10)),
				scene.run(4, second, "another / test", "success", scene.at(30, 10))), first, other, second)
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "no_result", "ambiguous", scene.head, "")
			requireDetailEvent(t, check, append(ambiguousURLsEvent(runs...), strconv.FormatInt(first.ID, 10), strconv.FormatInt(other.ID, 10),
				"Re-run the job in the newest workflow run, or push a new head.")...)
			ambiguousRequireNoneEvent(t, check)
		})

		addHead("dispatch results reads the fail of a suite whose copy of its fail, made by a partial re-run of another job, is the latest run of the name, beside a newer suite's fail", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 45)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			other := scene.attempt(2, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(5, 0), "failure")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "failure")
			failed := scene.run(1, first, "rank / test", "failure", scene.at(0, 10))
			scene.open(t, "RAW", "A copy is the latest run of an agreeing suite", "rank / test")
			scene.post(t, []map[string]any{failed, scene.run(2, other, "rank / test", "failure", scene.at(5, 10)),
				scene.run(3, second, "rank / test", "failure", scene.at(0, 10)),
				scene.run(4, second, "another / test", "success", scene.at(30, 10))}, first, other, second)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOfEvent(failed))
		})

		addHead("dispatch results reads a pass from a passing suite of the named workflow that followed a failed one", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 20)
			failedSuite := scene.attempt(1, ambiguousNamedYAMLEvent, "workflow_dispatch", 1, scene.at(0, 0), "failure")
			passedSuite := scene.attempt(2, ambiguousNamedYAMLEvent, "workflow_dispatch", 1, scene.at(5, 0), "success")
			latest := scene.run(2, passedSuite, rise, "success", scene.at(5, 10))
			scene.open(t, "RAW", "The named workflow failed, then passed", rise)
			scene.post(t, []map[string]any{scene.run(1, failedSuite, rise, "failure", scene.at(0, 10)), latest}, failedSuite, passedSuite)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(latest))
		})

		addHead("dispatch results reads a fail from a failing suite of the named workflow that followed a passing one", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 21)
			passedSuite := scene.attempt(1, ambiguousNamedYAMLEvent, "workflow_dispatch", 1, scene.at(0, 0), "success")
			failedSuite := scene.attempt(2, ambiguousNamedYAMLEvent, "workflow_dispatch", 1, scene.at(5, 0), "failure")
			latest := scene.run(2, failedSuite, fall, "failure", scene.at(5, 10))
			scene.open(t, "RAW", "The named workflow passed, then failed", fall)
			scene.post(t, []map[string]any{scene.run(1, passedSuite, fall, "success", scene.at(0, 10)), latest}, passedSuite, failedSuite)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "fail", "failure", scene.head, ambiguousResultOfEvent(latest))
		})
		heads.run(t, "read initial heads")
	})

	runGroup("job and app selection", func(t *testing.T, rows *ambiguousRowsEvent, heads *ambiguousHeadCasesEvent) {
		addHead := heads.add

		addHead("dispatch results reads the pass of a re-run whose copy a third attempt made, a partial re-run of another job", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 22)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			third := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 3, scene.at(60, 0), "success")
			passed := scene.run(2, second, "copy / test", "success", scene.at(30, 10))
			scene.open(t, "RAW", "A fail, a passing re-run and its copy", "copy / test")
			scene.post(t, []map[string]any{scene.run(1, first, "copy / test", "failure", scene.at(0, 10)), passed,
				scene.run(3, third, "copy / test", "success", scene.at(30, 10)),
				scene.run(4, third, "another / test", "success", scene.at(60, 10))}, first, second, third)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(passed))
		})

		addHead("dispatch results reads ambiguous two jobs that failed in one second, where attempt 2 re-runs one to a pass and copies the other", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 46)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "failure")
			runs := []map[string]any{
				scene.run(1, first, "twins / test", "failure", scene.at(0, 10)),
				scene.run(2, first, "twins / test", "failure", scene.at(0, 10)),
				scene.run(3, second, "twins / test", "success", scene.at(30, 10)),
				scene.run(4, second, "twins / test", "failure", scene.at(0, 10)),
			}
			scene.open(t, "RAW", "Two jobs failed in one second, one re-run to a pass", "twins / test")
			scene.post(t, runs, first, second)
			t.Parallel()
			ambiguousRequireTwoJobsEvent(t, scene.read(t), scene.head, []int{1, 2}, runs...)
		})

		addHead("dispatch results reads ambiguous two jobs that failed in one second, where attempt 2 re-runs the first to a fail and attempt 3 the second to a pass", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 42)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "failure")
			third := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 3, scene.at(60, 0), "failure")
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
			t.Parallel()
			ambiguousRequireTwoJobsEvent(t, scene.read(t), scene.head, []int{1, 2, 3}, runs...)
		})

		addHead("dispatch results reads the pass that follows a fail of the name in a suite of another App", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 23)
			suite := int64(131700000000 + scene.k*100 + 1)
			appRun := func(n int, conclusion, start string) map[string]any {
				run := rulesCheckRunEvent(149700000000+int64(scene.k*100+n), otherApp, conclusion, rulesOwnCIAppEvent, rulesOwnCIAppSlugEvent)
				started, _ := time.Parse(time.RFC3339, start)
				run["check_suite"], run["started_at"] = map[string]any{"id": suite}, start
				run["completed_at"] = started.Add(time.Minute).Format(time.RFC3339)
				return run
			}
			passed := appRun(2, "success", scene.at(5, 10))
			scene.open(t, "RAW", "Another App's fail, then its pass", otherApp)
			scene.post(t, []map[string]any{appRun(1, "failure", scene.at(0, 10)), passed})
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "pass", "success", scene.head, ambiguousResultOfEvent(passed))
			requireDerivedEvent(t, check, ambiguousResultOfEvent(passed), "pass", rulesOwnCIAppSlugEvent)
		})

		addHead("dispatch results reads ambiguous a check mapped to a name whose runs of two files both passed, beside a pass of its other name", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 24)
			pullRequest := scene.attempt(1, ambiguousAYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			push := scene.attempt(2, ambiguousBYAMLEvent, "push", 1, scene.at(1, 0), "success")
			scene.open(t, "RAW", "A mapped name read as ambiguous", oldJob)
			scene.post(t, []map[string]any{scene.run(1, pullRequest, mappedOne, "success", scene.at(0, 10)), scene.run(2, push, mappedOne, "success", scene.at(1, 10)),
				scene.run(3, pullRequest, mappedTwo, "success", scene.at(0, 20))}, pullRequest, push)
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "no_result", "ambiguous", scene.head, "")
			requireDetailEvent(t, check, mappedOne, ambiguousAYAMLEvent, ambiguousBYAMLEvent)
			ambiguousRequireNoneEvent(t, check)
		})

		addHead("dispatch results reads a fail of a check mapped to a name read as ambiguous where its other name's one run failed", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 25)
			pullRequest := scene.attempt(1, ambiguousAYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			push := scene.attempt(2, ambiguousBYAMLEvent, "push", 1, scene.at(1, 0), "success")
			failed := scene.run(3, pullRequest, mappedTwo, "failure", scene.at(0, 20))
			scene.open(t, "RAW", "A mapped name read as ambiguous beside a fail", oldJob)
			scene.post(t, []map[string]any{scene.run(1, pullRequest, mappedOne, "success", scene.at(0, 10)), scene.run(2, push, mappedOne, "success", scene.at(1, 10)), failed},
				pullRequest, push)
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "fail", "failure", scene.head, ambiguousResultOfEvent(failed))
			requireDerivedEvent(t, check, ambiguousResultOfEvent(failed), "fail", rulesActionsAppSlugEvent)
		})

		addHead("dispatch results gives no result where every run of the name, in two suites, was skipped", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 26)
			one := scene.attempt(1, ambiguousAYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			two := scene.attempt(2, ambiguousBYAMLEvent, "pull_request", 1, scene.at(1, 0), "success")
			scene.open(t, "RAW", "Every run skipped", "skipped / test")
			scene.post(t, []map[string]any{scene.run(1, one, "skipped / test", "skipped", scene.at(0, 10)), scene.run(2, two, "skipped / test", "skipped", scene.at(1, 10))}, one, two)
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "no_result", "skipped", scene.head, "")
			ambiguousRequireNoneEvent(t, check)
		})

		addHead("dispatch results reads the pass of a one-job suite whose failed run was re-run and passed", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 27)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			passed := scene.run(2, second, "rerun / test", "success", scene.at(30, 10))
			scene.open(t, "RAW", "A failed run re-run to a pass", "rerun / test")
			scene.post(t, []map[string]any{scene.run(1, first, "rerun / test", "failure", scene.at(0, 10)), passed}, first, second)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(passed))
		})

		addHead("dispatch results reads ambiguous a suite whose first attempt holds a fail and a pass of the name and whose second a pass", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 28)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			runs := []map[string]any{
				scene.run(1, first, "jobs / test", "failure", scene.at(0, 10)),
				scene.run(2, first, "jobs / test", "success", scene.at(0, 12)),
				scene.run(3, second, "jobs / test", "success", scene.at(30, 10)),
			}
			scene.open(t, "RAW", "A partial re-run of two jobs", "jobs / test")
			scene.post(t, runs, first, second)
			t.Parallel()
			ambiguousRequireTwoJobsEvent(t, scene.read(t), scene.head, []int{1, 2}, runs...)
		})
		heads.run(t, "read initial heads")
	})

	runGroup("late and missing deliveries", func(t *testing.T, rows *ambiguousRowsEvent, heads *ambiguousHeadCasesEvent) {
		addHead := heads.add

		skippedJob := ambiguousSceneOfEvent(rows, rulesRepoEvent, 29)
		skippedFirst := skippedJob.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, skippedJob.at(0, 0), "failure")
		skippedSecond := skippedJob.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, skippedJob.at(30, 0), "success")
		skippedRuns := []map[string]any{
			skippedJob.run(1, skippedFirst, "jobs / test", "failure", skippedJob.at(0, 10)),
			skippedJob.run(2, skippedFirst, "jobs / test", "skipped", skippedJob.at(0, 12)),
			skippedJob.run(3, skippedSecond, "jobs / test", "success", skippedJob.at(30, 10)),
		}
		addHead("dispatch results reads ambiguous that suite with the first attempt's pass skipped", func(t *testing.T) {
			skippedJob.open(t, "RAW", "A partial re-run of two jobs, one skipped", "jobs / test")
			skippedJob.post(t, skippedRuns, skippedFirst, skippedSecond)
			t.Parallel()
			ambiguousRequireTwoJobsEvent(t, skippedJob.read(t), skippedJob.head, []int{1, 2}, skippedRuns...)
		})

		addHead("dispatch results reads the pass of a suite of one attempt that holds a pass and a skipped run of the name", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 30)
			only := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			passed := scene.run(1, only, "jobs / test", "success", scene.at(0, 10))
			scene.open(t, "RAW", "A pass and a skipped run in one attempt", "jobs / test")
			scene.post(t, []map[string]any{passed, scene.run(2, only, "jobs / test", "skipped", scene.at(0, 12))}, only)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(passed))
		})

		addHead("dispatch results reads the pass of a suite whose first attempt holds two skipped runs and whose second a pass and a skipped run", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 31)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			passed := scene.run(3, second, "jobs / test", "success", scene.at(30, 10))
			scene.open(t, "RAW", "Two skipped runs, then a pass and a skipped run", "jobs / test")
			scene.post(t, []map[string]any{scene.run(1, first, "jobs / test", "skipped", scene.at(0, 10)), scene.run(2, first, "jobs / test", "skipped", scene.at(0, 12)),
				passed, scene.run(4, second, "jobs / test", "skipped", scene.at(30, 12))}, first, second)
			t.Parallel()
			requireCIEvent(t, scene.read(t), "pass", "success", scene.head, ambiguousResultOfEvent(passed))
		})

		addHead("dispatch results reads unread, with no result, a suite whose recorded attempts are [2], whatever its three runs say", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 32)
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			runs := []map[string]any{
				scene.run(1, second, "missed / test", "failure", scene.at(0, 10)),
				scene.run(2, second, "missed / test", "success", scene.at(0, 20)),
				scene.run(3, second, "missed / test", "success", scene.at(30, 10)),
			}
			scene.open(t, "RAW", "A suite whose first attempt is not recorded", "missed / test")
			scene.post(t, runs, second)
			t.Parallel()
			ambiguousRequireGap(t, scene.read(t), scene.head, second.CheckSuiteID, ambiguousAttemptHole)
		})

		addHead("dispatch results reads ambiguous a run with no start beside a re-run's pass of the name, saying that earlier attempts are not recorded", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 33)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			runs := []map[string]any{
				scene.run(1, first, "unstarted / test", "failure", ""),
				scene.run(2, second, "unstarted / test", "success", scene.at(30, 10)),
			}
			scene.open(t, "RAW", "A run with no start", "unstarted / test")
			scene.post(t, runs, first, second)
			t.Parallel()
			check := scene.read(t)
			requireCIEvent(t, check, "no_result", "ambiguous", scene.head, "")
			requireDetailEvent(t, check, append(ambiguousURLsEvent(runs...), "not recorded", "new head")...)
			ambiguousRequireOfferEvent(t, check, false)
		})

		addHead("dispatch results reads unread, with no result, the one run of a name whose attempt is the only one the record holds of its suite, attempt 2", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 34)
			second := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 2, scene.at(30, 0), "success")
			only := scene.run(1, second, "lone / test", "success", scene.at(0, 10))
			scene.open(t, "RAW", "One run of no recorded attempt", "lone / test")
			scene.post(t, []map[string]any{only}, second)
			t.Parallel()
			ambiguousRequireGap(t, scene.read(t), scene.head, second.CheckSuiteID, ambiguousAttemptHole)
		})

		addHead("dispatch results reads unread, with no result, a suite whose recorded attempts are [1,3], a fail in attempt 1 and a pass in attempt 3", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 36)
			first := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, scene.at(0, 0), "failure")
			third := scene.attempt(1, ambiguousCIYAMLEvent, "pull_request", 3, scene.at(60, 0), "success")
			runs := []map[string]any{
				scene.run(1, first, "gap / test", "failure", scene.at(0, 10)),
				scene.run(2, third, "gap / test", "success", scene.at(60, 10)),
			}
			scene.open(t, "RAW", "A suite whose second attempt is not recorded", "gap / test")
			scene.post(t, runs, first, third)
			t.Parallel()
			ambiguousRequireGap(t, scene.read(t), scene.head, third.CheckSuiteID, ambiguousAttemptHole)
		})

		shortHead := ambiguousSceneOfEvent(rows, rulesRepoEvent, 35)
		shortSuite := shortHead.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, shortHead.at(0, 0), "success")
		shortPassed := shortHead.run(1, shortSuite, "short / test", "success", shortHead.at(0, 10))
		shortLate := shortHead.run(2, shortSuite, "late / test", "success", shortHead.at(0, 12))
		addHead("dispatch results reads unread, with no result, a head whose check suite counts more runs than Dispatch's CI record holds", func(t *testing.T) {
			shortHead.open(t, "RAW", "A suite short of a run", "short / test")
			shortHead.checks(t, shortPassed)
			shortHead.deliver(t, shortSuite)
			shortHead.complete(t, shortSuite, 2)
			t.Parallel()
			ambiguousRequireGap(t, shortHead.read(t), shortHead.head, shortSuite.CheckSuiteID, ambiguousSuiteShort)
		})

		shortMapped := ambiguousSceneOfEvent(rows, rulesRepoEvent, 37)
		mappedSuite := shortMapped.attempt(1, ambiguousCIYAMLEvent, "pull_request", 1, shortMapped.at(0, 0), "success")
		mappedRunOne := shortMapped.run(1, mappedSuite, mappedOne, "success", shortMapped.at(0, 10))
		mappedRunTwo := shortMapped.run(2, mappedSuite, mappedTwo, "success", shortMapped.at(0, 12))
		mappedLate := shortMapped.run(3, mappedSuite, "late / test", "success", shortMapped.at(0, 14))
		addHead("dispatch results reads unread, with no derived result, a check mapped to two names at a head whose check suite counts more runs than the record holds", func(t *testing.T) {
			shortMapped.open(t, "RAW", "A mapped check at a head short of a run", oldJob)
			shortMapped.checks(t, mappedRunOne, mappedRunTwo)
			shortMapped.deliver(t, mappedSuite)
			shortMapped.complete(t, mappedSuite, 3)
			t.Parallel()
			ambiguousRequireGap(t, shortMapped.read(t), shortMapped.head, mappedSuite.CheckSuiteID, ambiguousSuiteShort)
		})

		unknownSuite := ambiguousSceneOfEvent(rows, rulesRepoEvent, 38)
		unknownKept := unknownSuite.attempt(1, ambiguousNamedYAMLEvent, "pull_request", 1, unknownSuite.at(0, 0), "success")
		unknownOther := unknownSuite.attempt(2, ambiguousOtherYAMLEvent, "pull_request", 1, unknownSuite.at(1, 0), "success")
		addHead("dispatch results reads unread a named workflow's name beside a run of a completed suite that no delivery gives a workflow run", func(t *testing.T) {
			unknownSuite.open(t, "RAW", "A run of a suite no delivery gives a workflow run", named)
			unknownSuite.checks(t, unknownSuite.run(1, unknownKept, named, "success", unknownSuite.at(0, 10)),
				unknownSuite.run(2, unknownOther, named, "success", unknownSuite.at(1, 10)))
			unknownSuite.deliver(t, unknownKept)
			unknownSuite.complete(t, unknownKept, 1)
			unknownSuite.complete(t, unknownOther, 1)
			t.Parallel()
			ambiguousRequireGap(t, unknownSuite.read(t), unknownSuite.head, unknownOther.CheckSuiteID, ambiguousNoWorkflow)
		})

		halfRecorded := ambiguousSceneOfEvent(rows, rulesRepoEvent, 39)
		halfFailed := halfRecorded.attempt(1, ambiguousOtherYAMLEvent, "pull_request", 1, halfRecorded.at(0, 0), "failure")
		halfNamed := halfRecorded.attempt(2, ambiguousNamedYAMLEvent, "workflow_dispatch", 1, halfRecorded.at(1, 0), "success")
		halfPassed := halfRecorded.run(2, halfNamed, half, "success", halfRecorded.at(1, 10))
		addHead("dispatch results reads unread a head where one of two suites of a name has its workflow run in the record and the other has none", func(t *testing.T) {
			halfRecorded.open(t, "RAW", "One of two suites recorded", half)
			halfRecorded.checks(t, halfRecorded.run(1, halfFailed, half, "failure", halfRecorded.at(0, 10)), halfPassed)
			halfRecorded.deliver(t, halfFailed)
			halfRecorded.complete(t, halfFailed, 1)
			halfRecorded.complete(t, halfNamed, 1)
			t.Parallel()
			ambiguousRequireGap(t, halfRecorded.read(t), halfRecorded.head, halfNamed.CheckSuiteID, ambiguousNoWorkflow)
		})

		addHead("dispatch results reads unread a name whose check runs reached the record but whose suites no delivery recorded", func(t *testing.T) {
			scene := ambiguousSceneOfEvent(rows, rulesRepoEvent, 40)
			one := scene.attempt(1, ambiguousAYAMLEvent, "pull_request", 1, scene.at(0, 0), "success")
			two := scene.attempt(2, ambiguousBYAMLEvent, "pull_request", 1, scene.at(1, 0), "success")
			scene.open(t, "RAW", "Two suites no delivery recorded", "listed / test")
			scene.checks(t, scene.run(1, one, "listed / test", "success", scene.at(0, 10)),
				scene.run(2, two, "listed / test", "success", scene.at(1, 10)))
			t.Parallel()
			ambiguousRequireGap(t, scene.read(t), scene.head, one.CheckSuiteID, ambiguousSuiteRunning)
		})

		heads.run(t, "read initial heads")

		t.Run("dispatch results reads that suite ambiguous once its third attempt holds a pass and a skipped run of the name", func(t *testing.T) {
			third := skippedJob.attempt(1, ambiguousCIYAMLEvent, "pull_request", 3, skippedJob.at(60, 0), "success")
			added := []map[string]any{
				skippedJob.run(4, third, "jobs / test", "success", skippedJob.at(60, 10)),
				skippedJob.run(5, third, "jobs / test", "skipped", skippedJob.at(60, 12)),
			}
			skippedJob.post(t, added, third)
			ambiguousRequireTwoJobsEvent(t, skippedJob.read(t), skippedJob.head, []int{1, 2, 3}, append(slices.Clone(skippedRuns), added...)...)
		})

		t.Run("before the late deliveries, the stored check state of each row reads as dispatch results read it, unread where the record holds a gap", func(t *testing.T) {
			rows.server.requireStoredStates(t, rows.all()...)
		})

		t.Run("the late deliveries reach Dispatch's CI record: the run each short suite counts, and the half-recorded head's workflow run of its named suite", func(t *testing.T) {
			shortHead.checks(t, shortLate)
			shortMapped.checks(t, mappedLate)
			halfRecorded.deliver(t, halfNamed)
			rows.server.listener.awaitCIApplied(t)
		})

		var later ambiguousHeadCasesEvent
		later.add("dispatch results reads the short head's pass once the run its check suite counts reached the record", func(t *testing.T) {
			t.Parallel()
			requireCIEvent(t, shortHead.read(t), "pass", "success", shortHead.head, ambiguousResultOfEvent(shortPassed))
		})

		later.add("dispatch results reads the mapped check a pass from both its names' runs once the run its check suite counts reached the record", func(t *testing.T) {
			t.Parallel()
			requireCIEvent(t, shortMapped.read(t), "pass", "success", shortMapped.head, "ci-run:"+ambiguousIDEvent(mappedRunOne)+"+"+ambiguousIDEvent(mappedRunTwo))
		})

		later.add("dispatch results reads the half-recorded head's pass from the named workflow once that suite's workflow run reached the record", func(t *testing.T) {
			t.Parallel()
			requireCIEvent(t, halfRecorded.read(t), "pass", "success", halfRecorded.head, ambiguousResultOfEvent(halfPassed))
		})

		later.run(t, "read heads after late deliveries")
	})
	if !ran {
		t.Fatalf("unknown results fixture group %q", group)
	}
}

type ambiguousHeadCasesEvent []func(*testing.T)

func (h *ambiguousHeadCasesEvent) add(name string, run func(*testing.T)) {
	*h = append(*h, func(t *testing.T) { t.Run(name, run) })
}

func (h ambiguousHeadCasesEvent) run(t *testing.T, name string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		for _, run := range h {
			run(t)
		}
	})
}
