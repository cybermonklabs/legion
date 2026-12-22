//go:build e2e

package main

// The live proof of INFRA-7388's checks c-pass-control-surface, c-ci-app-surface,
// c-name-map-surface and c-owner-repo-surface, and the harness of its other result-rule tests
// (results_rules_*_e2e_test.go): each test starts this checkout's envoy-dispatch on a Postgres
// database of its own and this checkout's listener beside it, both on a NATS server of their own
// that holds the stream ENVOY_NOTIFICATIONS, with a GitHub App whose every call goes to a loopback
// GitHub that answers only the requests the test plans for, and drives the server with this
// checkout's dispatch command, which bun runs as an agent session on the shared agent token. The
// harness posts each check_run, check_suite, workflow_run and workflow_job webhook, signed, to the
// listener as GitHub posts it (postCheckRun, postCheckSuite, postWorkflowRun, postWorkflowJob). The
// listener publishes each delivery's copy on GitHub's lane, and the server's CI intake applies the
// copy to Dispatch's CI record in Postgres, the one source dispatch results, the check states
// settler and the merge bot's gate read a head's CI from. They ask GitHub nothing for CI
// (requireAskedNothingForCI), and neither the listener's own record nor the CI reconcile feeds
// their answers. A pull request head reaches the server as the Envoy listener hands it a webhook's
// event, on NATS, and the server's delivery intake writes the head row. Each step is one subtest,
// named after what it checks, so a result names the subtest it ran, and none is skipped: a missing
// Postgres or bun fails the test by name.
//
// This file holds the four tests and the server each test starts (startRulesServer);
// results_rules_github_e2e_test.go holds the loopback GitHub, results_rules_record_e2e_test.go the
// listener and the webhooks that feed Dispatch's CI record, and results_rules_dispatch_e2e_test.go
// what a test does at Dispatch and reads there.
//
// From packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres server and this
// checkout's packages/envoy-client holding its Bun dependencies (`bun install --frozen-lockfile
// --ignore-scripts --filter @legion/envoy-client` from the repository root), or
// SERVED_ADDRESSES_E2E_DISPATCH_CLI naming the dispatch.ts of a copy that holds them
// (e2eDispatchCLI):
//
//	go test -tags e2e -count=1 -run '^TestResultsRules' ./cmd/dispatch/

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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rulesOwner and rulesName make rulesRepo, the repository whose branch main the architecture
// sources of these tests import and whose CI checks map they read: the projects of the CI tests
// name it as their default repository, so their issues resolve to it and its pull requests are
// attributed to them. rulesOwnRepo is the repository an issue of the repository test names as its
// own, on which the App is not installed.
const (
	rulesOwner   = "acme"
	rulesName    = "widgets"
	rulesRepo    = rulesOwner + "/" + rulesName
	rulesOwnRepo = "acme/gadgets"
)

// rulesSession is the agent session the dispatch command runs as (DISPATCH_SESSION_ID), on the
// shared agent token every test process takes (dispatchTestAgentToken).
const rulesSession = "0195d1a0-7388-7000-8000-0000000073e2"

// The Apps whose check runs the loopback GitHub lists: GitHub Actions, the CI App of a repository
// whose CI checks map names no other; CodeQL's App, which an installation with checks:write lets
// write a run of any name; and another CI App a map can name in app_id.
const (
	rulesActionsApp     = 15368
	rulesActionsAppSlug = "github-actions"
	rulesOtherApp       = 57789
	rulesOtherAppSlug   = "codeql"
	rulesOwnCIApp       = 99999
	rulesOwnCIAppSlug   = "acme-ci"
)

// rulesNegativeControl is the negative control of every check these tests write, and of each pass
// they record.
const rulesNegativeControl = "Broke the check's command and watched its run fail."

// rulesEmptyTree is the id git gives a tree with no entries: the .dispatch/architecture of every
// commit the loopback GitHub serves, which holds no note, so an import reads no note's blob.
const rulesEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// rulesBackgroundLeases are the leases of the background loops that call GitHub (the architecture
// import, the CI reconcile and verify loops, the delivery and merge window reconciles and the
// webhook redelivery sweep). Each test holds them from before its first process starts, so the
// loopback GitHub serves no request a test did not make, and an import runs only where a test
// runs `dispatch architecture-sync`.
var rulesBackgroundLeases = []string{
	"architecture-import", "ci-reconcile", "ci-verify", "delivery-reconcile", "merge-window-reconcile", "webhook-redelivery",
}

// rulesServer is the envoy-dispatch process of a test, its database, which holds Dispatch's CI
// record, the loopback GitHub its App calls, the listener beside it, whose CI copies the process's
// CI intake applies to that record, and what the test drives it with: a NATS client that publishes
// as the Envoy listener does, this checkout's dispatch command, and the connection that holds the
// leases of the background loops that call GitHub (holdBackgroundLeases).
type rulesServer struct {
	process   *dispatchProcess
	database  *store.Store
	github    *rulesGitHub
	listener  *rulesListener
	natsURL   string
	publisher *bus.Client
	leases    *pgx.Conn
	// env is the process's GitHub App, which another process of the same database takes too
	// (startAnother).
	env      map[string]string
	bun, cli string
}

// startRulesServer is startRulesServerOn this checkout's envoy-dispatch and listener.
func startRulesServer(t *testing.T) *rulesServer {
	t.Helper()
	return startRulesServerOn(t, "", "")
}

// The variables that name the builds of the pull request's base commit, which a test that compares
// the head with the base runs (rulesBaseBinaries).
const (
	rulesBaseDispatchBinEnv = "RESULTS_RULES_BASE_DISPATCH_BIN"
	rulesBaseListenerBinEnv = "RESULTS_RULES_BASE_LISTENER_BIN"
)

// rulesBaseBinaries are the base commit's envoy-dispatch and envoy-listener, which
// RESULTS_RULES_BASE_DISPATCH_BIN and RESULTS_RULES_BASE_LISTENER_BIN name. It fails the test,
// naming each variable that is unset.
func rulesBaseBinaries(t *testing.T) (dispatch, listener string) {
	t.Helper()
	dispatch, listener = os.Getenv(rulesBaseDispatchBinEnv), os.Getenv(rulesBaseListenerBinEnv)
	var unset []string
	for name, value := range map[string]string{rulesBaseDispatchBinEnv: dispatch, rulesBaseListenerBinEnv: listener} {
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

// startRulesServerOn starts dispatchBinary, an envoy-dispatch ("" builds this checkout's), on a
// Postgres database of its own and listenerBinary, an envoy-listener ("" builds this checkout's),
// beside it (startRulesListenerFrom), both on a NATS server of their own whose buckets a listener
// copies are provisioned (bustest.ProvisionURL, as the operator does before a listener starts),
// with a GitHub App whose calls go to a loopback GitHub (rulesGitHub), once both are healthy, with
// the leases of the background loops that call GitHub held (holdBackgroundLeases). The process's
// CI intake, which needs NATS and no GitHub App, applies each CI copy the listener publishes to
// Dispatch's CI record in the database, and marks owed the check states of each head a copy
// changed: the record is all a results read, the check states settler and the merge bot's gate
// read of a head's CI, and neither the listener's own record nor the CI reconcile writes it. The
// database records the CI lane active since long before any time a test delivers
// (cieventstest.ActivateLongAgo), so the record reads a head whole from the deliveries alone. The
// CI reconcile loop ticks each second and a pass of it ends at the test's give-up, so a pass that
// the test lets run (reconcileOnce) starts at once and reads every head it takes up.
//
// This checkout's build runs on a clone of its own migrated template (storetest.Open). Another
// build runs on an empty database that it migrates at its boot (storetest.Empty): the template
// records this checkout's migrations with their checksums, and a build that knows other checksums
// refuses that database.
func startRulesServerOn(t *testing.T, dispatchBinary, listenerBinary string) *rulesServer {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: these tests run envoy-dispatch on a database of their own there", storetest.DatabaseURLEnv)
	}
	bun, cli := e2eDispatchCLI(t)
	github := newRulesGitHub(t)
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
	leases := holdBackgroundLeases(t, databaseURL)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	env := githubAppEnv(t, githubURL)
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1s"
	env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, Env: env, Binary: dispatchBinary, SigningKey: rulesSigningKey})
	logOutputOnFailure(t, "envoy-dispatch", process)
	process.waitHealthy(t)
	if database == nil {
		opened, err := store.Open(t.Context(), databaseURL)
		if err != nil {
			t.Fatalf("open the database %s migrated: %v", dispatchBinary, err)
		}
		t.Cleanup(opened.Pool.Close)
		database = opened
	}
	cieventstest.ActivateLongAgo(t, database.Pool)
	listener := startRulesListenerFrom(t, natsURL, listenerBinary, "results-rules")
	publisher, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	return &rulesServer{
		process: process, database: database, github: github, listener: listener, natsURL: natsURL,
		publisher: publisher, leases: leases, env: env, bun: bun, cli: cli,
	}
}

// reconcileOnce lets the CI reconcile run one pass: it gives back the lease ci-reconcile, waits
// for the loop's next tick, within the second, to take it, and asks for the lease again at once,
// which Postgres grants as that pass gives the lease back, so no second pass runs. It answers the
// pass's `msg="ci reconcile pass"` line, once the process has logged it.
func (s *rulesServer) reconcileOnce(t *testing.T) string {
	t.Helper()
	const passLine = `msg="ci reconcile pass"`
	before := len(s.process.logLines(passLine))
	if _, err := s.leases.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, blockIndexLeaseNamespace, "ci-reconcile"); err != nil {
		t.Fatalf("give back the lease ci-reconcile: %v", err)
	}
	testwait.Eventually(t, "the CI reconcile loop to take its lease", func() bool {
		var taken bool
		// pg_locks lists the locks of every database of the server, and a test running beside this
		// one holds a lease of the same name on a database of its own.
		err := s.database.Pool.QueryRow(t.Context(), `select exists (select 1 from pg_locks
			where locktype = 'advisory' and granted and objsubid = 2 and classid = $1::int4::oid and objid = hashtext($2)::oid
			and database = (select oid from pg_database where datname = current_database()))`,
			blockIndexLeaseNamespace, "ci-reconcile").Scan(&taken)
		return err == nil && taken || len(s.process.logLines(passLine)) > before
	})
	if _, err := s.leases.Exec(t.Context(), `select pg_advisory_lock($1, hashtext($2))`, blockIndexLeaseNamespace, "ci-reconcile"); err != nil {
		t.Fatalf("take the lease ci-reconcile again: %v", err)
	}
	var lines []string
	testwait.Eventually(t, "the CI reconcile pass to log its line", func() bool {
		lines = s.process.logLines(passLine)
		return len(lines) > before
	})
	t.Logf("the CI reconcile pass: %s", lines[before])
	return lines[before]
}

// startAnother starts a second envoy-dispatch on the server's database, with the same GitHub App
// and signing key and no NATS, once it is healthy.
func (s *rulesServer) startAnother(t *testing.T, label string) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, s.database.Pool.Config().ConnString(), dispatchOptions{Env: s.env, SigningKey: rulesSigningKey})
	logOutputOnFailure(t, label, process)
	process.waitHealthy(t)
	return process
}

// rulesSigningKey is the DISPATCH_SIGNING_KEY of every process of a test: processes that serve one
// database refuse to start beside one that signs with another key.
const rulesSigningKey = "results-rules-signing-key"

// logOutputOnFailure logs the output of process, called label, when the test fails.
func logOutputOnFailure(t *testing.T, label string, process *dispatchProcess) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of %s:\n%s", label, process.Output.String())
		}
	})
}

// holdBackgroundLeases takes each of rulesBackgroundLeases on a connection of its own to the
// database databaseURL names, until the test ends, and answers that connection. duty.Exclusive
// skips a pass whose lease another session holds, and a session-level advisory lock is given back
// when its session closes.
func holdBackgroundLeases(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("connect to hold the background loops' leases: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, name := range rulesBackgroundLeases {
		var taken bool
		if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, blockIndexLeaseNamespace, name).Scan(&taken); err != nil || !taken {
			t.Fatalf("take the lease %s: taken %v, %v", name, taken, err)
		}
	}
	return conn
}

// rulesResultRoute is one writer of a role's result: its path for an issue, and the status it
// answers a result it takes.
type rulesResultRoute struct {
	name, path string
	took       int
}

// rulesResultRoutes are the four writers of a role's result: the record and its dry run, in each
// version of the API.
var rulesResultRoutes = []rulesResultRoute{
	{"v1 POST results", "/api/v1/issues/%s/results", http.StatusCreated},
	{"v2 POST results", "/api/v2/issues/%s/results", http.StatusCreated},
	{"v1 POST results dry-run", "/api/v1/issues/%s/results/dry-run", http.StatusOK},
	{"v2 POST results dry-run", "/api/v2/issues/%s/results/dry-run", http.StatusOK},
}

// postResult sends the test's person's result of check, verdict at commit, to route for issue,
// with negative_control where control is not nil, and answers what the server answered.
func (s *rulesServer) postResult(t *testing.T, route rulesResultRoute, issue, check, verdict, commit string, control *string) httpAnswer {
	t.Helper()
	body := map[string]any{"check": check, "verdict": verdict, "commit": commit}
	if control != nil {
		body["negative_control"] = *control
	}
	return s.process.send(t, http.MethodPost, fmt.Sprintf(route.path, issue), encodedBody(t, body), asUser(dispatchTestLogin))
}

// requireRefusal fails the test unless answer is status with code.
func requireRefusal(t *testing.T, answer httpAnswer, status int, code string) {
	t.Helper()
	if answer.status != status || answer.code() != code {
		t.Errorf("the answer is %d %s, want %d %s: %s", answer.status, answer.code(), status, code, answer.body)
	}
}

// The check c-pass-control-surface: each writer of a role's result refuses a pass whose
// negative_control is absent, empty or spaces alone, 400 NEGATIVE_CONTROL_REQUIRED, whatever the
// check's when, after UNKNOWN_CHECK, and on a closed issue after ISSUE_CLOSED for a before_merge
// check; it takes a fail with no control and a pass with one; and dispatch result meets the same
// refusal with and without --dry-run. The issues' project names no repository, so a record asks
// GitHub nothing about the commit (readResultRequest).
func TestResultsRulesRefuseAPassWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, "RRN", "")
	checks := []struct{ id, attributes, when string }{
		{"c-before", `when="before_merge" `, "before_merge"},
		{"c-after", `when="after_merge" `, "after_merge"},
		{"c-default", `when="default_branch" `, "default_branch"},
		{"c-none", "", "no when"},
	}
	var verification strings.Builder
	for _, check := range checks {
		verification.WriteString(rulesCheckBlock(check.id, check.attributes, "The server builds at the head."))
	}
	open := server.issue(t, "RRN", "A pass names its negative control", "", verification.String())
	closed := server.issue(t, "RRN", "A closed issue refuses a pass with no control", "", verification.String())
	server.process.call(t, http.MethodPatch, "/api/v1/issues/"+closed, `{"status":"done"}`, http.StatusOK)
	const commit = "7388000000000000000000000000000000000001"
	empty, spaces, control := "", "   ", rulesNegativeControl
	noControls := []struct {
		name    string
		control *string
	}{{"absent", nil}, {"empty", &empty}, {"spaces alone", &spaces}}
	// A dry run stores nothing whatever it answers, so only a refusal by a route or a command that
	// stores can show that the refused pass left no result.
	requireNoResults := func(t *testing.T, issue, id string) {
		t.Helper()
		if check := server.storedResults(t, issue, id); len(check.Results) != 0 {
			t.Errorf("check %s of %s holds %+v after the refused call, want no result", id, issue, check.Results)
		}
	}

	for _, route := range rulesResultRoutes {
		for _, check := range checks {
			for _, missing := range noControls {
				t.Run(fmt.Sprintf("%s refuses a pass of the %s check whose negative_control is %s with 400 NEGATIVE_CONTROL_REQUIRED", route.name, check.when, missing.name), func(t *testing.T) {
					requireRefusal(t, server.postResult(t, route, open, check.id, "pass", commit, missing.control), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
					if route.took == http.StatusCreated {
						requireNoResults(t, open, check.id)
					}
				})
			}
		}
	}

	for _, route := range rulesResultRoutes {
		t.Run(route.name+" answers a pass with no negative_control of an unknown check 400 UNKNOWN_CHECK", func(t *testing.T) {
			requireRefusal(t, server.postResult(t, route, open, "c-missing", "pass", commit, nil), http.StatusBadRequest, "UNKNOWN_CHECK")
		})
	}

	for _, route := range rulesResultRoutes[:2] {
		t.Run(route.name+" on a closed issue answers a pass with no negative_control of the before_merge check 409 ISSUE_CLOSED", func(t *testing.T) {
			requireRefusal(t, server.postResult(t, route, closed, "c-before", "pass", commit, nil), http.StatusConflict, "ISSUE_CLOSED")
			requireNoResults(t, closed, "c-before")
		})
		for _, check := range checks[1:3] {
			t.Run(fmt.Sprintf("%s on a closed issue refuses a pass of the %s check with no negative_control with 400 NEGATIVE_CONTROL_REQUIRED", route.name, check.when), func(t *testing.T) {
				requireRefusal(t, server.postResult(t, route, closed, check.id, "pass", commit, nil), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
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

	for _, route := range rulesResultRoutes {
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
						Result rulesResult `json:"result"`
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
		run := server.dispatch(t, "result", "--issue", open, "--check", "c-after", "--verdict", "pass", "--commit", commit, "--negative-control", rulesNegativeControl)
		if want := fmt.Sprintf("Recorded pass for check c-after of %s at %s", open, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
			t.Fatalf("dispatch result with --negative-control exited %d, want 0 and %q:\n%s", run.code, want, run.said())
		}
		held := server.storedResults(t, open, "c-after").Results
		if !slices.ContainsFunc(held, func(result rulesResult) bool {
			return result.Verdict == "pass" && result.NegativeControl == rulesNegativeControl && result.Actor.ID == rulesSession
		}) {
			t.Errorf("check c-after holds %+v, want among them the session's pass naming the negative control %q", held, rulesNegativeControl)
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
func TestResultsRulesCountOnlyTheCIAppsRun(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		job     = "build / test"
		codeQL  = "CodeQL"
		noApps  = "7388000000000000000000000000000000000a01"
		apps    = "7388000000000000000000000000000000000a02"
		ownCIID = "7388000000000000000000000000000000000a03"
	)
	server.github.setMain(noApps, "app_id: 15368\n")
	server.project(t, "RRA", rulesRepo)
	server.importFrom(t, "RRA")
	checks := rulesCheckBlock("c-build", fmt.Sprintf("ci_check=%q ", job), "The build job passes at the head.") +
		rulesCheckBlock("c-codeql", fmt.Sprintf("ci_check=%q ", codeQL), "CodeQL finds nothing at the head.")
	actionsBuild := rulesCheckRun(2101, job, "success", rulesActionsApp, rulesActionsAppSlug)
	otherBuild := rulesCheckRun(2102, job, "success", rulesOtherApp, rulesOtherAppSlug)
	codeQLRun := rulesCheckRun(2103, codeQL, "success", rulesOtherApp, rulesOtherAppSlug)
	actionsCodeQL := rulesCheckRun(2104, codeQL, "failure", rulesActionsApp, rulesActionsAppSlug)
	ownCIBuild := rulesCheckRun(2105, job, "failure", rulesOwnCIApp, rulesOwnCIAppSlug)
	// at is run as a run of the head of pull request number: GitHub gives each run of each head an id
	// of its own, and Dispatch's record keeps a run at the head and the suite its first delivery
	// names, taking a delivery of the same id at another head for the same observation of it
	// (cievidence.CompareRun), so the run a later head holds is a new run, whose id is number * 100
	// plus the last two digits of run's.
	at := func(number int, run map[string]any) map[string]any {
		id := int64(number)*100 + run["id"].(int64)%100
		moved := maps.Clone(run)
		moved["id"], moved["html_url"] = id, fmt.Sprintf("https://github.com/%s/runs/%d", rulesRepo, id)
		return moved
	}
	// open makes an issue titled title holding both checks, opens its pull request number at a head
	// of its own, and feeds that head runs (serveHead); it answers the issue and the head.
	open := func(t *testing.T, number int, title string, runs ...map[string]any) (string, string) {
		t.Helper()
		head := fmt.Sprintf("7388%036d", number)
		issue := server.issue(t, "RRA", title, "", checks)
		server.openPullRequest(t, issue, rulesRepo, number, head)
		server.serveHead(t, rulesRepo, head, number, runs...)
		return issue, head
	}
	// read is check of issue at head as dispatch results reads it, once the check states settler
	// stores the same state there (rulesReadWant).
	read := func(t *testing.T, issue, head, check string) rulesCheck {
		t.Helper()
		read := server.results(t, issue, check, "")
		server.requireStoredStates(t, rulesReadWant(t, issue, rulesRepo, head, read))
		return read
	}
	var key, head string

	t.Run("dispatch results and the stored state read the check absent, naming the App, where only another App's run carries its name", func(t *testing.T) {
		key, head = open(t, 21, "A check CI proves counts only its CI App's run", otherBuild)
		check := read(t, key, head, "c-build")
		requireCI(t, check, "no_result", "absent", head, "")
		requireDetail(t, check, fmt.Sprintf("App %d (%s)", rulesOtherApp, rulesOtherAppSlug))
		if len(check.Results) != 0 {
			t.Errorf("check c-build holds %d results, want none", len(check.Results))
		}
	})

	t.Run("dispatch results and the stored state read the check a pass where GitHub Actions' run carries its name", func(t *testing.T) {
		server.serveHead(t, rulesRepo, head, 21, actionsBuild, otherBuild)
		check := read(t, key, head, "c-build")
		requireCI(t, check, "pass", "success", head, "ci-run:2101")
		requireDerived(t, check, "ci-run:2101", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results and the stored state read CodeQL's check from GitHub Actions' run while the map names no App for it", func(t *testing.T) {
		server.serveHead(t, rulesRepo, head, 21, actionsBuild, otherBuild, codeQLRun, actionsCodeQL)
		requireCI(t, read(t, key, head, "c-codeql"), "fail", "failure", head, "ci-run:2104")
	})

	t.Run("dispatch architecture-sync imports the commit whose map names App 57789 for CodeQL", func(t *testing.T) {
		server.github.setMain(apps, fmt.Sprintf("app_id: 15368\napps:\n  %s: %d\n", codeQL, rulesOtherApp))
		server.sync(t, "RRA", apps)
	})

	t.Run("dispatch results and the stored state read CodeQL's check a pass from App 57789's run, not GitHub Actions' fail", func(t *testing.T) {
		check := read(t, key, head, "c-codeql")
		requireCI(t, check, "pass", "success", head, "ci-run:2103")
		requireDerived(t, check, "ci-run:2103", "pass", rulesOtherAppSlug)
		requireCI(t, read(t, key, head, "c-build"), "pass", "success", head, "ci-run:2101")
	})

	t.Run("dispatch results and the stored state read CodeQL's check absent, naming GitHub Actions, where only GitHub Actions' run carries its name", func(t *testing.T) {
		issue, actionsOnly := open(t, 22, "Only GitHub Actions' run of CodeQL", at(22, actionsBuild), at(22, actionsCodeQL))
		check := read(t, issue, actionsOnly, "c-codeql")
		requireCI(t, check, "no_result", "absent", actionsOnly, "")
		requireDetail(t, check, fmt.Sprintf("App %d (%s)", rulesActionsApp, rulesActionsAppSlug))
	})

	t.Run("dispatch architecture-sync imports the commit whose map names App 99999 in app_id", func(t *testing.T) {
		server.github.setMain(ownCIID, fmt.Sprintf("app_id: %d\napps:\n  %s: %d\n", rulesOwnCIApp, codeQL, rulesOtherApp))
		server.sync(t, "RRA", ownCIID)
	})

	t.Run("dispatch results and the stored state read the build check from App 99999's run, not GitHub Actions'", func(t *testing.T) {
		issue, ownCI := open(t, 23, "A run of the CI App app_id names", at(23, actionsBuild), ownCIBuild)
		check := read(t, issue, ownCI, "c-build")
		requireCI(t, check, "fail", "failure", ownCI, "ci-run:2105")
		requireDerived(t, check, "ci-run:2105", "fail", rulesOwnCIAppSlug)
	})

	t.Run("dispatch results and the stored state read the build check absent, naming GitHub Actions, where only GitHub Actions' run carries its name", func(t *testing.T) {
		issue, actionsOnly := open(t, 24, "Only GitHub Actions' run of the build", at(24, actionsBuild))
		check := read(t, issue, actionsOnly, "c-build")
		requireCI(t, check, "no_result", "absent", actionsOnly, "")
		requireDetail(t, check, fmt.Sprintf("App %d (%s)", rulesActionsApp, rulesActionsAppSlug))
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
func TestResultsRulesResolveARenamedJobThroughTheMap(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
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
	server.project(t, "RRM", rulesRepo)
	server.importFrom(t, "RRM")
	key := server.issue(t, "RRM", "A renamed job resolves through the map", "",
		rulesCheckBlock("c-test", fmt.Sprintf("ci_check=%q ", oldJob), "The test job passes at the head."))
	server.openPullRequest(t, key, rulesRepo, 31, oldHead)
	server.openPullRequest(t, key, rulesRepo, 32, newHead)
	server.openPullRequest(t, key, rulesRepo, 33, bare)
	server.openPullRequest(t, key, rulesRepo, 34, unitHead)
	server.openPullRequest(t, key, rulesRepo, 35, failHead)
	server.serveHead(t, rulesRepo, oldHead, 31, rulesCheckRun(3101, oldJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3102, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3103, raceJob, "failure", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, newHead, 32, rulesCheckRun(3201, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3202, raceJob, "success", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, bare, 33, rulesCheckRun(3301, "lint / lint", "success", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, unitHead, 34, rulesCheckRun(3401, unitJob, "success", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, failHead, 35, rulesCheckRun(3501, unitJob, "failure", rulesActionsApp, rulesActionsAppSlug))

	t.Run("dispatch results --at the old head reads the old job's run there before the map, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", oldHead), "pass", "success", oldHead, "ci-run:3101")
		server.requireStoredAsRead(t, key, rulesRepo, oldHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the renamed job's check absent while the map names no new job, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", newHead), "no_result", "absent", newHead, "")
		server.requireStoredAsRead(t, key, rulesRepo, newHead, "c-test")
	})

	t.Run("dispatch results --at the head whose one run of a new name failed reads the check absent while the map names no new job, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", failHead), "no_result", "absent", failHead, "")
		server.requireStoredStates(t, rulesStateWant{Issue: key, Repo: rulesRepo, Head: failHead, Check: "c-test",
			Want: rulesCheckState{Answer: "no", Reason: "no_result", CICase: "absent"}})
	})

	// The listener's settlement of each head's check runs, and each settle a CI delivery asked for,
	// must land before the import: a settle asked for after it would move the stored state with no
	// mark from the map's change.
	for number, head := range map[int]string{31: oldHead, 32: newHead, 33: bare, 34: unitHead, 35: failHead} {
		server.ciSettled(t, key, number, head)
	}

	t.Run("dispatch architecture-sync imports the commit whose .dispatch/ci-checks.yaml maps the old job to the new ones", func(t *testing.T) {
		server.github.setMain(mapped, fmt.Sprintf("app_id: 15368\nchecks:\n  %s:\n    - %s\n    - %s\n", oldJob, unitJob, raceJob))
		server.sync(t, "RRM", mapped)
		imported := server.process.logLines(`msg="dispatch: imported the CI checks map"`, "repo="+rulesRepo, "commit="+mapped)
		t.Logf("the process's lines of the import: %q", imported)
		if len(imported) == 0 {
			t.Errorf("the process logged no line of importing the CI checks map of %s at %s", rulesRepo, mapped)
		}
	})

	t.Run("dispatch results --at the head whose one run of a new name failed reads the check a fail through the map, and the stored state moves to it with no new CI", func(t *testing.T) {
		check := server.results(t, key, "c-test", failHead)
		requireCI(t, check, "fail", "failure", failHead, "ci-run:3501")
		requireDerived(t, check, "ci-run:3501", "fail", rulesActionsAppSlug)
		server.requireStoredAsRead(t, key, rulesRepo, failHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the renamed job's check a pass through the map, and the stored state moves to it with no new CI", func(t *testing.T) {
		check := server.results(t, key, "c-test", newHead)
		requireCI(t, check, "pass", "success", newHead, "ci-run:3201+3202")
		requireDerived(t, check, "ci-run:3201+3202", "pass", rulesActionsAppSlug)
		if check.CI != nil && check.CI.Run != oldJob {
			t.Errorf("check c-test's ci names the run %q, want the old job %q", check.CI.Run, oldJob)
		}
		server.requireStoredAsRead(t, key, rulesRepo, newHead, "c-test")
	})

	t.Run("dispatch results --at the old head reads the old job's run there after the map, not the mapped runs' fail, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", oldHead), "pass", "success", oldHead, "ci-run:3101")
		server.requireStoredAsRead(t, key, rulesRepo, oldHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the check a fail once a re-run of one mapped job fails, as the stored state does", func(t *testing.T) {
		rerun := rulesCountedSuite(32)
		rerun.RunAttempt, rerun.RunStartedAt, rerun.Conclusion = 2, "2026-12-03T10:30:00Z", "failure"
		failed := rulesCheckRun(3203, raceJob, "failure", rulesActionsApp, rulesActionsAppSlug)
		failed["check_suite"] = map[string]any{"id": rerun.CheckSuiteID}
		failed["started_at"], failed["completed_at"] = "2026-12-03T10:31:00Z", "2026-12-03T10:40:00Z"
		// GitHub's latest_check_runs_count counts the check runs of a suite's newest attempt alone,
		// and Dispatch's record counts those its workflow_job deliveries place in that attempt.
		server.listener.postWorkflowRuns(t, rulesRepo, newHead, 32, rerun)
		server.listener.postCheckRuns(t, rulesRepo, newHead, 32, failed)
		server.listener.postWorkflowJobs(t, rulesRepo, newHead, rerun, failed)
		server.listener.postCheckSuite(t, rulesRepo, newHead, 32, rulesSuitesOf([]map[string]any{failed})[0])
		check := server.results(t, key, "c-test", newHead)
		requireCI(t, check, "fail", "failure", newHead, "ci-run:3201+3203")
		requireDerived(t, check, "ci-run:3201+3203", "fail", rulesActionsAppSlug)
		server.requireStoredAsRead(t, key, rulesRepo, newHead, "c-test")
	})

	t.Run("dispatch results --at a head where only go / unit has a run reads the check absent, naming go / race, as the stored state does", func(t *testing.T) {
		check := server.results(t, key, "c-test", unitHead)
		requireCI(t, check, "no_result", "absent", unitHead, "")
		requireDetail(t, check, raceJob)
		server.requireStoredAsRead(t, key, rulesRepo, unitHead, "c-test")
	})

	t.Run("dispatch results --at a head with no run of either mapped name reads the check absent, naming both, as the stored state does", func(t *testing.T) {
		check := server.results(t, key, "c-test", bare)
		requireCI(t, check, "no_result", "absent", bare, "")
		requireDetail(t, check, unitJob, raceJob)
		server.requireStoredAsRead(t, key, rulesRepo, bare, "c-test")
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
func TestResultsRulesNameEachChecksRepository(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, "RRR", rulesRepo)
	server.project(t, "RRU", "")
	parent := server.issue(t, "RRR", "The parent names no repository", "",
		rulesCheckBlock("k1", "", "The parent's work holds."))
	child := server.issueUnder(t, "RRR", "The child names a repository of its own", rulesOwnRepo, parent,
		rulesCheckBlock("c1", "", "The child's work holds."))
	grandchild := server.issueUnder(t, "RRR", "The grandchild names none", "", child,
		rulesCheckBlock("g1", "", "The grandchild's work holds."))
	unresolved := server.issue(t, "RRU", "An issue in no repository", "",
		rulesCheckBlock("n1", "", "Work in no repository holds."))
	const head = "7388000000000000000000000000000000000071"
	server.openPullRequest(t, parent, rulesRepo, 71, head)
	recorded := server.dispatch(t, "result", "--issue", child, "--check", "k1", "--verdict", "pass", "--commit", head, "--negative-control", rulesNegativeControl)
	if recorded.code != 0 {
		t.Fatalf("the child's record of a pass of the parent's k1 exited %d:\n%s", recorded.code, recorded.said())
	}
	rows := []struct {
		issue, check, repo, why string
	}{
		{parent, "k1", rulesRepo, "the project's default repository, not " + rulesOwnRepo + " of the child that recorded its pass"},
		{child, "c1", rulesOwnRepo, "the child's own repository, which differs from the project's default"},
		{grandchild, "g1", rulesOwnRepo, "the child's repository, which the grandchild takes from its parent"},
		{unresolved, "n1", "", "no repository, since its issue resolves to none"},
	}
	reads := []struct {
		name string
		read func(t *testing.T, issue, check string) rulesCheck
	}{
		{"dispatch api reads GET /api/v1/issues/{key}/results", func(t *testing.T, issue, check string) rulesCheck {
			run := server.dispatch(t, "api", "--path", "/api/v1/issues/"+issue+"/results")
			if run.code != 0 {
				t.Fatalf("dispatch api exited %d:\n%s", run.code, run.said())
			}
			return rulesChecks(t, run.stdout, "checks", check)
		}},
		{"GET /api/v2/issues/{key}/checks", func(t *testing.T, issue, check string) rulesCheck {
			return rulesChecks(t, string(server.process.call(t, http.MethodGet, "/api/v2/issues/"+issue+"/checks", "", http.StatusOK)), "items", check)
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
				if row.check == "k1" && !slices.ContainsFunc(check.Results, func(result rulesResult) bool { return result.IssueKey == child }) {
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
		if check := rulesChecks(t, run.stdout, "checks", "k1"); check.Repo != nil {
			t.Errorf("check k1 of %s carries repo %s at the cut, want it left out", parent, *check.Repo)
		}
	})
}
