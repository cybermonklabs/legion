//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	rulesOwnerEvent   = "acme"
	rulesNameEvent    = "widgets"
	rulesRepoEvent    = rulesOwnerEvent + "/" + rulesNameEvent
	rulesOwnRepoEvent = "acme/gadgets"
)

const rulesSessionEvent = "0195d1a0-7388-7000-8000-0000000073e2"

const (
	rulesActionsAppEvent     = 15368
	rulesActionsAppSlugEvent = "github-actions"
	rulesOtherAppEvent       = 57789
	rulesOtherAppSlugEvent   = "codeql"
	rulesOwnCIAppEvent       = 99999
	rulesOwnCIAppSlugEvent   = "acme-ci"
)

const rulesNegativeControlEvent = "Broke the check's command and watched its run fail."

const rulesEmptyTreeEvent = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

var rulesBackgroundLeasesEvent = []string{
	"architecture-import", "delivery-reconcile", "merge-window-reconcile", "webhook-redelivery",
}

type rulesServerEvent struct {
	process   *dispatchProcess
	database  *store.Store
	github    *rulesGitHubEvent
	listener  *rulesListenerEvent
	natsURL   string
	publisher *bus.Client
	leases    *pgx.Conn
	env       map[string]string
	bun, cli  string
}

func startRulesServerEvent(t *testing.T) *rulesServerEvent {
	t.Helper()
	return startRulesServerOnEvent(t, "", "")
}

const (
	rulesBaseDispatchBinEnvEvent = "RESULTS_RULES_BASE_DISPATCH_BIN"
	rulesBaseListenerBinEnvEvent = "RESULTS_RULES_BASE_LISTENER_BIN"
)

func rulesBaseBinariesEvent(t *testing.T) (dispatch, listener string) {
	t.Helper()
	dispatch, listener = os.Getenv(rulesBaseDispatchBinEnvEvent), os.Getenv(rulesBaseListenerBinEnvEvent)
	var unset []string
	for name, value := range map[string]string{rulesBaseDispatchBinEnvEvent: dispatch, rulesBaseListenerBinEnvEvent: listener} {
		if value == "" {
			unset = append(unset, name)
		}
	}
	if len(unset) > 0 {
		slices.Sort(unset)
		t.Fatalf("%s unset: each names a build of the pull request's base commit, which this test compares with", strings.Join(unset, " and "))
	}
	return dispatch, listener
}

func startRulesServerOnEvent(t *testing.T, dispatchBinary, listenerBinary string) *rulesServerEvent {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: these tests run envoy-dispatch on a database of their own there", storetest.DatabaseURLEnv)
	}
	bun, cli := e2eDispatchCLI(t)
	github := newRulesGitHubEvent(t)
	github.counter = githubtest.NewCounter(t, githubtest.Spec{Record: github.record, Handle: github.serve})
	githubURL := github.counter.URL()
	var database *store.Store
	var databaseURL string
	if dispatchBinary == "" {
		database = storetest.Open(t)
		databaseURL = database.Pool.Config().ConnString()
	} else {
		databaseURL = storetest.Empty(t)
	}
	leases := holdBackgroundLeasesEvent(t, databaseURL)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	env := githubAppEnv(t, githubURL)
	env["DISPATCH_TEST_HOOKS"] = "1"
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, Env: env, Binary: dispatchBinary, SigningKey: rulesSigningKeyEvent})
	logOutputOnFailureEvent(t, "envoy-dispatch", process)
	process.waitHealthy(t)
	if database == nil {
		opened, err := store.Open(t.Context(), databaseURL)
		if err != nil {
			t.Fatalf("open the database %s migrated: %v", dispatchBinary, err)
		}
		t.Cleanup(opened.Pool.Close)
		database = opened
	}
	if dispatchBinary == "" {
		cieventstest.ServeForTest(t, database.Pool)
	} else {
		cieventstest.ActivateLongAgo(t, database.Pool)
	}
	listener := startRulesListenerFromEvent(t, natsURL, listenerBinary, "results-rules")
	publisher, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	return &rulesServerEvent{
		process: process, database: database, github: github, listener: listener, natsURL: natsURL,
		publisher: publisher, leases: leases, env: env, bun: bun, cli: cli,
	}
}

func (s *rulesServerEvent) startAnother(t *testing.T, label string) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, s.database.Pool.Config().ConnString(), dispatchOptions{Env: s.env, SigningKey: rulesSigningKeyEvent})
	logOutputOnFailureEvent(t, label, process)
	process.waitHealthy(t)
	return process
}

const rulesSigningKeyEvent = "results-rules-signing-key"

func logOutputOnFailureEvent(t *testing.T, label string, process *dispatchProcess) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of %s:\n%s", label, process.Output.String())
		}
	})
}

func holdBackgroundLeasesEvent(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("connect to hold the background loops' leases: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, name := range rulesBackgroundLeasesEvent {
		var taken bool
		if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, blockIndexLeaseNamespace, name).Scan(&taken); err != nil || !taken {
			t.Fatalf("take the lease %s: taken %v, %v", name, taken, err)
		}
	}
	return conn
}

type rulesResultRouteEvent struct {
	name, path string
	took       int
}

var rulesResultRoutesEvent = []rulesResultRouteEvent{
	{"v1 POST results", "/api/v1/issues/%s/results", http.StatusCreated},
	{"v2 POST results", "/api/v2/issues/%s/results", http.StatusCreated},
	{"v1 POST results dry-run", "/api/v1/issues/%s/results/dry-run", http.StatusOK},
	{"v2 POST results dry-run", "/api/v2/issues/%s/results/dry-run", http.StatusOK},
}

func (s *rulesServerEvent) postResult(t *testing.T, route rulesResultRouteEvent, issue, check, verdict, commit string, control *string) httpAnswer {
	t.Helper()
	body := map[string]any{"check": check, "verdict": verdict, "commit": commit}
	if control != nil {
		body["negative_control"] = *control
	}
	return s.process.send(t, http.MethodPost, fmt.Sprintf(route.path, issue), encodedBody(t, body), asUser(dispatchTestLogin))
}

func requireRefusalEvent(t *testing.T, answer httpAnswer, status int, code string) {
	t.Helper()
	if answer.status != status || answer.code() != code {
		t.Errorf("the answer is %d %s, want %d %s: %s", answer.status, answer.code(), status, code, answer.body)
	}
}

// Each writer requires negative_control for a pre-merge pass and accepts later passes without it.
// The same policy applies to dispatch result with and without --dry-run.
func TestResultsRulesRefuseAPassWithNoNegativeControlInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
	server.project(t, "RRN", "")
	checks := []struct {
		id, attributes, when string
		requiresControl      bool
	}{
		{"c-before", `when="before_merge" `, "before_merge", true},
		{"c-after", `when="after_merge" `, "after_merge", true},
		{"c-default", `when="default_branch" `, "default_branch", true},
		{"c-none", "", "no when", true},
	}
	var verification strings.Builder
	for _, check := range checks {
		verification.WriteString(rulesCheckBlockEvent(check.id, check.attributes, "The server builds at the head."))
	}
	open := server.issue(t, "RRN", "A pass names its negative control", "", verification.String())
	closed := server.issue(t, "RRN", "A closed issue refuses a pass with no control", "", verification.String())
	server.process.call(t, http.MethodPatch, "/api/v1/issues/"+closed, `{"status":"done"}`, http.StatusOK)
	const commit = "7388000000000000000000000000000000000001"
	empty, spaces, control := "", "   ", rulesNegativeControlEvent
	noControls := []struct {
		name    string
		control *string
	}{{"absent", nil}, {"empty", &empty}, {"spaces alone", &spaces}}
	requireNoResults := func(t *testing.T, issue, id string) {
		t.Helper()
		if check := server.storedResults(t, issue, id); len(check.Results) != 0 {
			t.Errorf("check %s of %s holds %+v after the refused call, want no result", id, issue, check.Results)
		}
	}

	for _, route := range rulesResultRoutesEvent {
		for _, check := range checks {
			for _, missing := range noControls {
				if !check.requiresControl {
					t.Run(fmt.Sprintf("%s takes a pass of the %s check without a negative control (%s)", route.name, check.when, missing.name), func(t *testing.T) {
						answer := server.postResult(t, route, open, check.id, "pass", commit, missing.control)
						if answer.status != route.took {
							t.Fatalf("the answer is %d %s, want %d: %s", answer.status, answer.code(), route.took, answer.body)
						}
					})
					continue
				}
				t.Run(fmt.Sprintf("%s refuses a pass of the %s check whose negative_control is %s with 400 NEGATIVE_CONTROL_REQUIRED", route.name, check.when, missing.name), func(t *testing.T) {
					requireRefusalEvent(t, server.postResult(t, route, open, check.id, "pass", commit, missing.control), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
					if route.took == http.StatusCreated {
						requireNoResults(t, open, check.id)
					}
				})
			}
		}
	}

	for _, route := range rulesResultRoutesEvent {
		t.Run(route.name+" answers a pass with no negative_control of an unknown check 400 UNKNOWN_CHECK", func(t *testing.T) {
			requireRefusalEvent(t, server.postResult(t, route, open, "c-missing", "pass", commit, nil), http.StatusBadRequest, "UNKNOWN_CHECK")
		})
	}

	for _, route := range rulesResultRoutesEvent[:2] {
		t.Run(route.name+" on a closed issue answers a pass with no negative_control of the before_merge check 409 ISSUE_CLOSED", func(t *testing.T) {
			requireRefusalEvent(t, server.postResult(t, route, closed, "c-before", "pass", commit, nil), http.StatusConflict, "ISSUE_CLOSED")
			requireNoResults(t, closed, "c-before")
		})
		for _, check := range checks[1:3] {
			t.Run(fmt.Sprintf("%s on a closed issue refuses a pass of the %s check with no negative_control with 400 NEGATIVE_CONTROL_REQUIRED", route.name, check.when), func(t *testing.T) {
				requireRefusalEvent(t, server.postResult(t, route, closed, check.id, "pass", commit, nil), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
				requireNoResults(t, closed, check.id)
			})
		}
	}

	for _, check := range checks {
		pass := []string{"result", "--issue", open, "--check", check.id, "--verdict", "pass", "--commit", commit}
		for _, dryRun := range []bool{false, true} {
			args, with := pass, ""
			if dryRun {
				args, with = slices.Concat(pass, []string{"--dry-run"}), " and --dry-run"
			}
			if !check.requiresControl {
				t.Run(fmt.Sprintf("dispatch result takes a pass of the %s check without a negative control%s", check.when, with), func(t *testing.T) {
					run := server.dispatch(t, args...)
					if run.code != 0 {
						t.Errorf("dispatch %s exited %d, want success:\n%s", strings.Join(args, " "), run.code, run.said())
					}
				})
				continue
			}
			t.Run(fmt.Sprintf("dispatch result --verdict pass of the %s check with no --negative-control%s is refused NEGATIVE_CONTROL_REQUIRED", check.when, with), func(t *testing.T) {
				run := server.dispatch(t, args...)
				if run.code == 0 || !strings.Contains(run.said(), "NEGATIVE_CONTROL_REQUIRED") {
					t.Errorf("dispatch %s exited %d, want a refusal naming NEGATIVE_CONTROL_REQUIRED:\n%s", strings.Join(args, " "), run.code, run.said())
				}
				if !dryRun {
					requireNoResults(t, open, check.id)
				}
			})
		}
	}

	for _, route := range rulesResultRoutesEvent {
		for _, check := range checks {
			for _, row := range []struct {
				verdict string
				control *string
				what    string
			}{{"fail", nil, "a fail with no negative_control"}, {"pass", &control, "a pass with a negative_control"}} {
				t.Run(fmt.Sprintf("%s takes %s of the %s check", route.name, row.what, check.when), func(t *testing.T) {
					answer := server.postResult(t, route, open, check.id, row.verdict, commit, row.control)
					if answer.status != route.took {
						t.Fatalf("the answer is %d %s, want %d: %s", answer.status, answer.code(), route.took, answer.body)
					}
					if route.took != http.StatusCreated {
						return
					}
					var recorded struct {
						Result rulesResultEvent `json:"result"`
					}
					if err := json.Unmarshal(answer.body, &recorded); err != nil {
						t.Fatalf("decode the record's answer: %v: %s", err, answer.body)
					}
					want := ""
					if row.control != nil {
						want = *row.control
					}
					if recorded.Result.Verdict != row.verdict || recorded.Result.NegativeControl != want {
						t.Errorf("the record holds a %s with negative_control %q, want a %s with %q", recorded.Result.Verdict, recorded.Result.NegativeControl, row.verdict, want)
					}
				})
			}
		}
	}

	t.Run("dispatch result --verdict pass of the after_merge check with --negative-control is recorded", func(t *testing.T) {
		run := server.dispatch(t, "result", "--issue", open, "--check", "c-after", "--verdict", "pass", "--commit", commit, "--negative-control", rulesNegativeControlEvent)
		if want := fmt.Sprintf("Recorded pass for check c-after of %s at %s", open, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
			t.Fatalf("dispatch result with --negative-control exited %d, want 0 and %q:\n%s", run.code, want, run.said())
		}
		held := server.storedResults(t, open, "c-after").Results
		if !slices.ContainsFunc(held, func(result rulesResultEvent) bool {
			return result.Verdict == "pass" && result.NegativeControl == rulesNegativeControlEvent && result.Actor.ID == rulesSessionEvent
		}) {
			t.Errorf("check c-after holds %+v, want among them the session's pass naming the negative control %q", held, rulesNegativeControlEvent)
		}
	})
}

// The check c-ci-app-surface: at a head where the only run named as a check's ci_check is another
// App's, dispatch results reads the check absent, naming that App, and once GitHub Actions' run of
// that name is there too, though its id is the lower, it reads the pass that run derives. Once the
// repository's CI checks map names App 57789 for CodeQL in apps, that App's run proves the check
// of CodeQL and GitHub Actions' run of the name does not; once the map names another App in
// app_id, that App's run decides each other name. Each head is the head of the one pull request of
// an issue of its own, each of its runs is a run of that head alone, under an id of its own, as
// GitHub's are, and its runs reach Dispatch's CI record whole, through the listener's CI copies, as
// GitHub's webhooks deliver them (serveHead), so the stored check state of each row reads as
// dispatch results reads it. The branch first points at a commit whose map names no App,
// so an import at any moment before the first sync changes no step's answer. The loopback GitHub
// is given no run: every answer comes from the record, and the last step fails where a results read
// or a settle reads CI at GitHub (a check-runs, check-suites, status or workflow-runs request, or a
// GraphQL rollup), as the read before Dispatch's record did.
func TestResultsRulesCountOnlyTheCIAppsRunInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
	const (
		job     = "build / test"
		codeQL  = "CodeQL"
		noApps  = "7388000000000000000000000000000000000a01"
		apps    = "7388000000000000000000000000000000000a02"
		ownCIID = "7388000000000000000000000000000000000a03"
	)
	server.github.setMain(noApps, "app_id: 15368\n")
	server.project(t, "RRA", rulesRepoEvent)
	server.importFrom(t, "RRA")
	checks := rulesCheckBlockEvent("c-build", fmt.Sprintf("ci_check=%q ", job), "The build job passes at the head.") +
		rulesCheckBlockEvent("c-codeql", fmt.Sprintf("ci_check=%q ", codeQL), "CodeQL finds nothing at the head.")
	actionsBuild := rulesCheckRunEvent(2101, job, "success", rulesActionsAppEvent, rulesActionsAppSlugEvent)
	otherBuild := rulesCheckRunEvent(2102, job, "success", rulesOtherAppEvent, rulesOtherAppSlugEvent)
	codeQLRun := rulesCheckRunEvent(2103, codeQL, "success", rulesOtherAppEvent, rulesOtherAppSlugEvent)
	actionsCodeQL := rulesCheckRunEvent(2104, codeQL, "failure", rulesActionsAppEvent, rulesActionsAppSlugEvent)
	ownCIBuild := rulesCheckRunEvent(2105, job, "failure", rulesOwnCIAppEvent, rulesOwnCIAppSlugEvent)
	at := func(number int, run map[string]any) map[string]any {
		id := int64(number)*100 + run["id"].(int64)%100
		moved := maps.Clone(run)
		moved["id"], moved["html_url"] = id, fmt.Sprintf("https://github.com/%s/runs/%d", rulesRepoEvent, id)
		return moved
	}
	open := func(t *testing.T, number int, title string, runs ...map[string]any) (string, string) {
		t.Helper()
		head := fmt.Sprintf("7388%036d", number)
		issue := server.issue(t, "RRA", title, "", checks)
		server.openPullRequest(t, issue, rulesRepoEvent, number, head)
		server.serveHead(t, rulesRepoEvent, head, number, runs...)
		return issue, head
	}
	read := func(t *testing.T, issue, head, check string) rulesCheckEvent {
		t.Helper()
		read := server.results(t, issue, check, "")
		server.requireStoredStates(t, rulesReadWantEvent(t, issue, rulesRepoEvent, head, read))
		return read
	}
	var key, head string

	t.Run("dispatch results and the stored state read the check absent, naming the App, where only another App's run carries its name", func(t *testing.T) {
		key, head = open(t, 21, "A check CI proves counts only its CI App's run", otherBuild)
		check := read(t, key, head, "c-build")
		requireCIEvent(t, check, "no_result", "absent", head, "")
		requireDetailEvent(t, check, fmt.Sprintf("App %d (%s)", rulesOtherAppEvent, rulesOtherAppSlugEvent))
		if len(check.Results) != 0 {
			t.Errorf("check c-build holds %d results, want none", len(check.Results))
		}
	})

	t.Run("dispatch results and the stored state read the check a pass where GitHub Actions' run carries its name", func(t *testing.T) {
		server.serveHead(t, rulesRepoEvent, head, 21, actionsBuild, otherBuild)
		check := read(t, key, head, "c-build")
		requireCIEvent(t, check, "pass", "success", head, "ci-run:2101")
		requireDerivedEvent(t, check, "ci-run:2101", "pass", rulesActionsAppSlugEvent)
	})

	t.Run("dispatch results and the stored state read CodeQL's check from GitHub Actions' run while the map names no App for it", func(t *testing.T) {
		server.serveHead(t, rulesRepoEvent, head, 21, actionsBuild, otherBuild, codeQLRun, actionsCodeQL)
		requireCIEvent(t, read(t, key, head, "c-codeql"), "fail", "failure", head, "ci-run:2104")
	})

	t.Run("dispatch architecture-sync imports the commit whose map names App 57789 for CodeQL", func(t *testing.T) {
		server.github.setMain(apps, fmt.Sprintf("app_id: 15368\napps:\n  %s: %d\n", codeQL, rulesOtherAppEvent))
		server.sync(t, "RRA", apps)
	})

	t.Run("dispatch results and the stored state read CodeQL's check a pass from App 57789's run, not GitHub Actions' fail", func(t *testing.T) {
		check := read(t, key, head, "c-codeql")
		requireCIEvent(t, check, "pass", "success", head, "ci-run:2103")
		requireDerivedEvent(t, check, "ci-run:2103", "pass", rulesOtherAppSlugEvent)
		requireCIEvent(t, read(t, key, head, "c-build"), "pass", "success", head, "ci-run:2101")
	})

	t.Run("dispatch results and the stored state read CodeQL's check absent, naming GitHub Actions, where only GitHub Actions' run carries its name", func(t *testing.T) {
		issue, actionsOnly := open(t, 22, "Only GitHub Actions' run of CodeQL", at(22, actionsBuild), at(22, actionsCodeQL))
		check := read(t, issue, actionsOnly, "c-codeql")
		requireCIEvent(t, check, "no_result", "absent", actionsOnly, "")
		requireDetailEvent(t, check, fmt.Sprintf("App %d (%s)", rulesActionsAppEvent, rulesActionsAppSlugEvent))
	})

	t.Run("dispatch architecture-sync imports the commit whose map names App 99999 in app_id", func(t *testing.T) {
		server.github.setMain(ownCIID, fmt.Sprintf("app_id: %d\napps:\n  %s: %d\n", rulesOwnCIAppEvent, codeQL, rulesOtherAppEvent))
		server.sync(t, "RRA", ownCIID)
	})

	t.Run("dispatch results and the stored state read the build check from App 99999's run, not GitHub Actions'", func(t *testing.T) {
		issue, ownCI := open(t, 23, "A run of the CI App app_id names", at(23, actionsBuild), ownCIBuild)
		check := read(t, issue, ownCI, "c-build")
		requireCIEvent(t, check, "fail", "failure", ownCI, "ci-run:2105")
		requireDerivedEvent(t, check, "ci-run:2105", "fail", rulesOwnCIAppSlugEvent)
	})

	t.Run("dispatch results and the stored state read the build check absent, naming GitHub Actions, where only GitHub Actions' run carries its name", func(t *testing.T) {
		issue, actionsOnly := open(t, 24, "Only GitHub Actions' run of the build", at(24, actionsBuild))
		check := read(t, issue, actionsOnly, "c-build")
		requireCIEvent(t, check, "no_result", "absent", actionsOnly, "")
		requireDetailEvent(t, check, fmt.Sprintf("App %d (%s)", rulesActionsAppEvent, rulesActionsAppSlugEvent))
	})

	t.Run("GitHub was asked nothing for CI: dispatch results and the check states settler read Dispatch's record alone", func(t *testing.T) {
		server.github.requireAskedNothingForCI(t)
	})
}

// The check c-name-map-surface: CI renamed the job a check's ci_check names and split it in two,
// and the repository's .dispatch/ci-checks.yaml maps the old name to the two new ones. The old head
// of the issue's first pull request holds the old job's run beside runs of the new names, one of
// which failed, so it reads the old job's run, before and after the map. At the new head, which
// holds runs of the new names alone, dispatch results reads the check absent while the map
// Dispatch holds names no new job for it; after dispatch architecture-sync imports the commit whose
// file names them, it reads a pass through the map, and a fail once a re-run of one mapped job
// fails. At a head where only one new name has a run, it reads absent, naming the missing name, and
// at a head with a run of neither, naming both; those heads read absent with or without the map.
// At a head whose one run of a new name failed, the check reads absent before the import and a fail
// through the map after it. Each head's runs reach Dispatch's CI record whole, through the
// listener's CI copies, as GitHub's webhooks deliver them (serveHead), so the stored check state of
// each row reads as dispatch results reads it, and the import of the map, which brings no new CI,
// moves the stored state of the new head and of the failed head to the map's answer: before the
// import, the listener's settlement of each head and each settle a CI delivery asked for have
// landed (ciSettled). The re-run's suite counts the one run of its newest attempt, which its
// workflow_job delivery places there (cievents.Suite.Short, which the store function
// ci_suite_short computes). The branch first points at a commit whose file names no new job, so an
// import at any moment before the sync reads that commit and changes no step's answer. The
// loopback GitHub is given no run, and the last step fails where a results read or a settle reads
// CI at GitHub.
func TestResultsRulesResolveARenamedJobThroughTheMapInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
	const (
		oldJob   = "test / test"
		unitJob  = "go / unit"
		raceJob  = "go / race"
		before   = "7388000000000000000000000000000000000c01"
		mapped   = "7388000000000000000000000000000000000c02"
		oldHead  = "7388000000000000000000000000000000000031"
		newHead  = "7388000000000000000000000000000000000032"
		bare     = "7388000000000000000000000000000000000033"
		unitHead = "7388000000000000000000000000000000000034"
		failHead = "7388000000000000000000000000000000000035"
	)
	server.github.setMain(before, "app_id: 15368\n")
	server.project(t, "RRM", rulesRepoEvent)
	server.importFrom(t, "RRM")
	key := server.issue(t, "RRM", "A renamed job resolves through the map", "",
		rulesCheckBlockEvent("c-test", fmt.Sprintf("ci_check=%q ", oldJob), "The test job passes at the head."))
	server.openPullRequest(t, key, rulesRepoEvent, 31, oldHead)
	server.openPullRequest(t, key, rulesRepoEvent, 32, newHead)
	server.openPullRequest(t, key, rulesRepoEvent, 33, bare)
	server.openPullRequest(t, key, rulesRepoEvent, 34, unitHead)
	server.openPullRequest(t, key, rulesRepoEvent, 35, failHead)
	server.serveHead(t, rulesRepoEvent, oldHead, 31, rulesCheckRunEvent(3101, oldJob, "success", rulesActionsAppEvent, rulesActionsAppSlugEvent),
		rulesCheckRunEvent(3102, unitJob, "success", rulesActionsAppEvent, rulesActionsAppSlugEvent),
		rulesCheckRunEvent(3103, raceJob, "failure", rulesActionsAppEvent, rulesActionsAppSlugEvent))
	server.serveHead(t, rulesRepoEvent, newHead, 32, rulesCheckRunEvent(3201, unitJob, "success", rulesActionsAppEvent, rulesActionsAppSlugEvent),
		rulesCheckRunEvent(3202, raceJob, "success", rulesActionsAppEvent, rulesActionsAppSlugEvent))
	server.serveHead(t, rulesRepoEvent, bare, 33, rulesCheckRunEvent(3301, "lint / lint", "success", rulesActionsAppEvent, rulesActionsAppSlugEvent))
	server.serveHead(t, rulesRepoEvent, unitHead, 34, rulesCheckRunEvent(3401, unitJob, "success", rulesActionsAppEvent, rulesActionsAppSlugEvent))
	server.serveHead(t, rulesRepoEvent, failHead, 35, rulesCheckRunEvent(3501, unitJob, "failure", rulesActionsAppEvent, rulesActionsAppSlugEvent))

	t.Run("dispatch results --at the old head reads the old job's run there before the map, as the stored state does", func(t *testing.T) {
		requireCIEvent(t, server.results(t, key, "c-test", oldHead), "pass", "success", oldHead, "ci-run:3101")
		server.requireStoredAsRead(t, key, rulesRepoEvent, oldHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the renamed job's check absent while the map names no new job, as the stored state does", func(t *testing.T) {
		requireCIEvent(t, server.results(t, key, "c-test", newHead), "no_result", "absent", newHead, "")
		server.requireStoredAsRead(t, key, rulesRepoEvent, newHead, "c-test")
	})

	t.Run("dispatch results --at the head whose one run of a new name failed reads the check absent while the map names no new job, as the stored state does", func(t *testing.T) {
		requireCIEvent(t, server.results(t, key, "c-test", failHead), "no_result", "absent", failHead, "")
		server.requireStoredStates(t, rulesStateWantEvent{Issue: key, Repo: rulesRepoEvent, Head: failHead, Check: "c-test",
			Want: rulesCheckStateEvent{Answer: "no", Reason: "no_result", CICase: "absent"}})
	})

	for number, head := range map[int]string{31: oldHead, 32: newHead, 33: bare, 34: unitHead, 35: failHead} {
		server.ciSettled(t, key, number, head)
	}

	t.Run("dispatch architecture-sync imports the commit whose .dispatch/ci-checks.yaml maps the old job to the new ones", func(t *testing.T) {
		server.github.setMain(mapped, fmt.Sprintf("app_id: 15368\nchecks:\n  %s:\n    - %s\n    - %s\n", oldJob, unitJob, raceJob))
		server.sync(t, "RRM", mapped)
		imported := server.process.logLines(`msg="dispatch: imported the CI checks map"`, "repo="+rulesRepoEvent, "commit="+mapped)
		t.Logf("the process's lines of the import: %q", imported)
		if len(imported) == 0 {
			t.Errorf("the process logged no line of importing the CI checks map of %s at %s", rulesRepoEvent, mapped)
		}
	})

	t.Run("dispatch results --at the head whose one run of a new name failed reads the check a fail through the map, and the stored state moves to it with no new CI", func(t *testing.T) {
		check := server.results(t, key, "c-test", failHead)
		requireCIEvent(t, check, "fail", "failure", failHead, "ci-run:3501")
		requireDerivedEvent(t, check, "ci-run:3501", "fail", rulesActionsAppSlugEvent)
		server.requireStoredAsRead(t, key, rulesRepoEvent, failHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the renamed job's check a pass through the map, and the stored state moves to it with no new CI", func(t *testing.T) {
		check := server.results(t, key, "c-test", newHead)
		requireCIEvent(t, check, "pass", "success", newHead, "ci-run:3201+3202")
		requireDerivedEvent(t, check, "ci-run:3201+3202", "pass", rulesActionsAppSlugEvent)
		if check.CI != nil && check.CI.Run != oldJob {
			t.Errorf("check c-test's ci names the run %q, want the old job %q", check.CI.Run, oldJob)
		}
		server.requireStoredAsRead(t, key, rulesRepoEvent, newHead, "c-test")
	})

	t.Run("dispatch results --at the old head reads the old job's run there after the map, not the mapped runs' fail, as the stored state does", func(t *testing.T) {
		requireCIEvent(t, server.results(t, key, "c-test", oldHead), "pass", "success", oldHead, "ci-run:3101")
		server.requireStoredAsRead(t, key, rulesRepoEvent, oldHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the check a fail once a re-run of one mapped job fails, as the stored state does", func(t *testing.T) {
		rerun := rulesCountedSuiteEvent(32)
		rerun.RunAttempt, rerun.RunStartedAt, rerun.Conclusion = 2, "2026-12-03T10:30:00Z", "failure"
		failed := rulesCheckRunEvent(3203, raceJob, "failure", rulesActionsAppEvent, rulesActionsAppSlugEvent)
		failed["check_suite"] = map[string]any{"id": rerun.CheckSuiteID}
		failed["started_at"], failed["completed_at"] = "2026-12-03T10:31:00Z", "2026-12-03T10:40:00Z"
		server.listener.postWorkflowRuns(t, rulesRepoEvent, newHead, 32, rerun)
		server.listener.postCheckRuns(t, rulesRepoEvent, newHead, 32, failed)
		server.listener.postWorkflowJobs(t, rulesRepoEvent, newHead, rerun, failed)
		server.listener.postCheckSuite(t, rulesRepoEvent, newHead, 32, rulesSuitesOf([]map[string]any{failed})[0])
		check := server.results(t, key, "c-test", newHead)
		requireCIEvent(t, check, "fail", "failure", newHead, "ci-run:3201+3203")
		requireDerivedEvent(t, check, "ci-run:3201+3203", "fail", rulesActionsAppSlugEvent)
		server.requireStoredAsRead(t, key, rulesRepoEvent, newHead, "c-test")
	})

	t.Run("dispatch results --at a head where only go / unit has a run reads the check absent, naming go / race, as the stored state does", func(t *testing.T) {
		check := server.results(t, key, "c-test", unitHead)
		requireCIEvent(t, check, "no_result", "absent", unitHead, "")
		requireDetailEvent(t, check, raceJob)
		server.requireStoredAsRead(t, key, rulesRepoEvent, unitHead, "c-test")
	})

	t.Run("dispatch results --at a head with no run of either mapped name reads the check absent, naming both, as the stored state does", func(t *testing.T) {
		check := server.results(t, key, "c-test", bare)
		requireCIEvent(t, check, "no_result", "absent", bare, "")
		requireDetailEvent(t, check, unitJob, raceJob)
		server.requireStoredAsRead(t, key, rulesRepoEvent, bare, "c-test")
	})

	t.Run("GitHub was asked nothing for CI: dispatch results and the check states settler read Dispatch's record alone", func(t *testing.T) {
		server.github.requireAskedNothingForCI(t)
	})
}

// The check c-owner-repo-surface: GET /api/v1/issues/{key}/results, which dispatch api reads, and
// GET /api/v2/issues/{key}/checks answer repo on each check, the repository its own issue resolves
// to. The project's default repository is acme/widgets. The parent names none, so its check k1
// carries the project's default; the child names acme/gadgets, which differs from it, and its check
// c1 carries that; the grandchild names none under the child, so its check g1 carries the child's.
// The child records a pass against the parent's k1, and k1 still carries the parent's repository.
// An issue of a project with no default repository resolves to none, and its check carries no
// repo. A read of the parent's results at a cut leaves repo out. The child records at the head of a
// pull request attributed to the parent, so the record asks GitHub nothing about the commit
// (refuseUnknownCommit).
func TestResultsRulesNameEachChecksRepositoryInEventMode(t *testing.T) {
	t.Parallel()
	server := startRulesServerEvent(t)
	server.project(t, "RRR", rulesRepoEvent)
	server.project(t, "RRU", "")
	parent := server.issue(t, "RRR", "The parent names no repository", "",
		rulesCheckBlockEvent("k1", "", "The parent's work holds."))
	child := server.issueUnder(t, "RRR", "The child names a repository of its own", rulesOwnRepoEvent, parent,
		rulesCheckBlockEvent("c1", "", "The child's work holds."))
	grandchild := server.issueUnder(t, "RRR", "The grandchild names none", "", child,
		rulesCheckBlockEvent("g1", "", "The grandchild's work holds."))
	unresolved := server.issue(t, "RRU", "An issue in no repository", "",
		rulesCheckBlockEvent("n1", "", "Work in no repository holds."))
	const head = "7388000000000000000000000000000000000071"
	server.openPullRequest(t, parent, rulesRepoEvent, 71, head)
	recorded := server.dispatch(t, "result", "--issue", child, "--check", "k1", "--verdict", "pass", "--commit", head, "--negative-control", rulesNegativeControlEvent)
	if recorded.code != 0 {
		t.Fatalf("the child's record of a pass of the parent's k1 exited %d:\n%s", recorded.code, recorded.said())
	}
	rows := []struct {
		issue, check, repo, why string
	}{
		{parent, "k1", rulesRepoEvent, "the project's default repository, not " + rulesOwnRepoEvent + " of the child that recorded its pass"},
		{child, "c1", rulesOwnRepoEvent, "the child's own repository, which differs from the project's default"},
		{grandchild, "g1", rulesOwnRepoEvent, "the child's repository, which the grandchild takes from its parent"},
		{unresolved, "n1", "", "no repository, since its issue resolves to none"},
	}
	reads := []struct {
		name string
		read func(t *testing.T, issue, check string) rulesCheckEvent
	}{
		{"dispatch api reads GET /api/v1/issues/{key}/results", func(t *testing.T, issue, check string) rulesCheckEvent {
			run := server.dispatch(t, "api", "--path", "/api/v1/issues/"+issue+"/results")
			if run.code != 0 {
				t.Fatalf("dispatch api exited %d:\n%s", run.code, run.said())
			}
			return rulesChecksEvent(t, run.stdout, "checks", check)
		}},
		{"GET /api/v2/issues/{key}/checks", func(t *testing.T, issue, check string) rulesCheckEvent {
			return rulesChecksEvent(t, string(server.process.call(t, http.MethodGet, "/api/v2/issues/"+issue+"/checks", "", http.StatusOK)), "items", check)
		}},
	}

	for _, read := range reads {
		for _, row := range rows {
			t.Run(fmt.Sprintf("%s with check %s of %s carrying %s", read.name, row.check, row.issue, row.why), func(t *testing.T) {
				check := read.read(t, row.issue, row.check)
				switch {
				case row.repo == "" && check.Repo != nil:
					t.Errorf("check %s of %s carries repo %s, want none", row.check, row.issue, *check.Repo)
				case row.repo == "":
				case check.Repo == nil:
					t.Errorf("check %s of %s carries no repo, want %s", row.check, row.issue, row.repo)
				case *check.Repo != row.repo:
					t.Errorf("check %s of %s carries repo %s, want %s", row.check, row.issue, *check.Repo, row.repo)
				}
				if row.check == "k1" && !slices.ContainsFunc(check.Results, func(result rulesResultEvent) bool { return result.IssueKey == child }) {
					t.Errorf("the parent's k1 holds %+v, want among them the pass the child %s recorded", check.Results, child)
				}
			})
		}
	}

	t.Run("dispatch results --as-of a cut after the writes reads the parent's k1 with no repo", func(t *testing.T) {
		var now time.Time
		if err := server.database.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
			t.Fatalf("read the database's time: %v", err)
		}
		run := server.dispatch(t, "results", "--issue", parent, "--as-of", asof.CutAt(now).String(), "--json")
		if run.code != 0 {
			t.Fatalf("dispatch results --as-of exited %d:\n%s", run.code, run.said())
		}
		if check := rulesChecksEvent(t, run.stdout, "checks", "k1"); check.Repo != nil {
			t.Errorf("check k1 of %s carries repo %s at the cut, want it left out", parent, *check.Repo)
		}
	})
}
