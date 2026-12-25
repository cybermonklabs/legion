//go:build e2e

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const appCoverageLiveRepo = "a/live"
const appCoverageLiveAccount = "a"
const appCoverageLiveRepoID = 770001
const appCoverageMissingRepo = "gone/widgets"
const appCoverageSuspendedRepo = "frozen/tools"
const appCoverageSuspendedAccount = "Frozen"

const appCoverageLiveInstallation int64 = 901
const appCoverageSuspendedInstallation int64 = 902

const appCoverageMissingWarn = `msg="dispatch delivery: the App is installed on no repository a project defaults to"`
const appCoverageSuspendedWarn = `msg="dispatch delivery: the App installation on a repository a project defaults to is suspended"`
const appCoverageCheckLines = "dispatch delivery: the App "

const appCoverageResultsRepairCaller = "ci_results_repair"

// TestTheServerAtBootNamesEachDefaultRepositoryNoLiveInstallationCovers starts the server as the
// boot run of INFRA-7179's c-one-writer (5) starts it -- the testhooks build, production's GitHub
// loop settings and bootReadsTestSettings' five test settings -- against a GitHub fake that counts
// every request, with three projects: one whose default repository no installation of the App
// covers, one whose default repository belongs to an account whose installation is suspended, and
// one a live installation covers. It reads the two WARN lines of the App coverage check
// (delivery.AppCheckInterval, the delivery reconcile's own step since INFRA-3663 deleted the
// CI-results repair that used to carry it) and /healthz's github.delivery_reconcile after the
// first delivery reconcile pass and before its second, and the server's GitHub call counter under
// the check's own caller kind, delivery.AppCoverageCaller.
//
// The three projects are seeded before the server starts: the check latches its hour even when it
// reads no project default (reconcile_app_coverage.go's empty-defaults branch), and
// DISPATCH_TEST_RECONCILE_AT_START runs the first pass at startup, so a project seeded after the
// start would not be checked for an hour.
func TestTheServerAtBootNamesEachDefaultRepositoryNoLiveInstallationCovers(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: this test runs envoy-dispatch on a database of its own there", storetest.DatabaseURLEnv)
	}
	t.Parallel()
	database := storetest.Open(t)
	for _, project := range []struct{ key, repo string }{
		{"GONE", appCoverageMissingRepo},
		{"FRZN", appCoverageSuspendedRepo},
		{"LIVE", appCoverageLiveRepo},
	} {
		if _, err := database.Pool.Exec(testwait.Context(t),
			`insert into projects (key, name, default_assignee, default_repo) values ($1, $1, 'alice', $2)`, project.key, project.repo); err != nil {
			t.Fatalf("seed the project %s, which defaults to %s: %v", project.key, project.repo, err)
		}
	}
	github := newAppCoverageGitHub(t)
	natsURL := bootReadsHub(t)
	env := bootReadsSettings(t, github.counter.URL(), bootReadsWorker(t), []string{productionGitHubLoopsFile})
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{NATSURL: natsURL, SkipProvision: true, Env: env,
		Binary:  cmdtest.Build(t, "envoy-dispatch", serverTag),
		Without: []string{"DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY", "DISPATCH_TEST_POOL_BUDGET"}})
	if process.budget > 0 {
		t.Fatalf("this Postgres cannot serve production's pool sizes (the harness's budget is %d); run it on a full-size server", process.budget)
	}
	logOutputOnFailure(t, "envoy-dispatch, the App coverage boot", process)
	process.waitHealthy(t)

	passes := func() int { return strings.Count(process.Output.String(), bootReadsDeliveryPassLine) }
	var answer healthzAnswer
	var cause string
	var before, after int
	bootReadsAwait(t, "the delivery reconcile's first pass and the cause of /healthz's github.delivery_reconcile", func() (string, bool) {
		before = passes()
		if before == 0 {
			return "the delivery reconcile has logged no pass yet", false
		}
		read := process.readHealthz(t, testwait.Context(t))
		taken := passes()
		entry := read.reads[string(githubreads.DeliveryReconcile)]
		if entry.State != "failed" || entry.Cause == nil {
			return fmt.Sprintf("%d passes, github.delivery_reconcile is %q", taken, entry.State), false
		}
		answer, cause, after = read, *entry.Cause, taken
		return fmt.Sprintf("%d passes, github.delivery_reconcile failed with %q", taken, cause), true
	})
	t.Logf("/healthz's github.delivery_reconcile, read with %d delivery reconcile passes logged before the read and %d after it: %s",
		before, after, answer.GitHub)
	if before != 1 || after != 1 {
		t.Errorf("the /healthz reading was taken with %d delivery reconcile passes logged before it and %d after it, want the first pass alone: "+
			"the entry holds the newest attempt, so this reading cannot be told to be the first pass's", before, after)
	}

	missing := appCoverageWarnings(t, process, appCoverageMissingWarn)
	suspended := appCoverageWarnings(t, process, appCoverageSuspendedWarn)
	for _, line := range append(append([]string{}, missing...), suspended...) {
		t.Logf("the App coverage check's WARN line: %s", line)
	}

	t.Run("one WARN names the default repository no installation of the App covers", func(t *testing.T) {
		if len(missing) != 1 {
			t.Fatalf("the server wrote %d WARN lines %s, want exactly one:\n%s", len(missing), appCoverageMissingWarn, strings.Join(missing, "\n"))
		}
		named, found := horizontest.Field(missing[0], "repositories_without_app")
		count, _ := horizontest.Field(missing[0], "count")
		if !found || named != appCoverageMissingRepo || count != "1" {
			t.Errorf("the WARN names repositories_without_app %q (present %t) and count %q, want %q alone and 1", named, found, count, appCoverageMissingRepo)
		}
	})

	t.Run("one WARN names the suspended installation's account and the default repository it left unchecked", func(t *testing.T) {
		if len(suspended) != 1 {
			t.Fatalf("the server wrote %d WARN lines %s, want exactly one:\n%s", len(suspended), appCoverageSuspendedWarn, strings.Join(suspended, "\n"))
		}
		account, found := horizontest.Field(suspended[0], "account")
		unchecked, _ := horizontest.Field(suspended[0], "defaults_unchecked")
		if !found || account != appCoverageSuspendedAccount || unchecked != appCoverageSuspendedRepo {
			t.Errorf("the WARN names account %q (present %t) and defaults_unchecked %q, want %q and %q",
				account, found, unchecked, appCoverageSuspendedAccount, appCoverageSuspendedRepo)
		}
	})

	t.Run("no WARN of the App coverage check names the covered repository", func(t *testing.T) {
		var named []string
		lines := strings.Split(strings.TrimSpace(process.Output.Lines(appCoverageCheckLines)), "\n")
		checked := 0
		for _, line := range lines {
			if line == "" {
				continue
			}
			checked++
			if strings.Contains(line, appCoverageLiveRepo) {
				named = append(named, line)
			}
		}
		t.Logf("the App coverage check wrote %d lines; %d name %s", checked, len(named), appCoverageLiveRepo)
		if checked == 0 {
			t.Fatalf("the server wrote no line of the App coverage check (%q), so this read of its WARN lines says nothing", appCoverageCheckLines)
		}
		if len(named) > 0 {
			t.Errorf("%d lines of the App coverage check name %s, which a live installation covers:\n%s",
				len(named), appCoverageLiveRepo, strings.Join(named, "\n"))
		}
	})

	t.Run("the cause of /healthz's github.delivery_reconcile names both repositories", func(t *testing.T) {
		for _, repository := range []string{appCoverageMissingRepo, appCoverageSuspendedRepo} {
			if !strings.Contains(cause, repository) {
				t.Errorf("the cause of github.delivery_reconcile names no %s: %s", repository, cause)
			}
		}
		if strings.Contains(cause, appCoverageLiveRepo) {
			t.Errorf("the cause of github.delivery_reconcile names %s, which a live installation covers: %s", appCoverageLiveRepo, cause)
		}
	})

	t.Run("the check's GitHub calls count under app_coverage and none under ci_results_repair", func(t *testing.T) {
		samples := gitHubSamples(t, bootReadsMetrics(t, process))
		coverage := counted(samples, "envoy_dispatch_github_requests_total", map[string]string{"caller": delivery.AppCoverageCaller})
		repair := counted(samples, "envoy_dispatch_github_requests_total", map[string]string{"caller": appCoverageResultsRepairCaller})
		t.Logf("envoy_dispatch_github_requests_total{caller=%q} = %v; {caller=%q} = %v", delivery.AppCoverageCaller, coverage, appCoverageResultsRepairCaller, repair)
		t.Logf("the fake's requests by kind and caller: %s", github.counter.Summary())
		if coverage == 0 {
			t.Fatalf("the server counts no call under %s, so its count of %s calls says nothing", delivery.AppCoverageCaller, appCoverageResultsRepairCaller)
		}
		if repair != 0 {
			t.Errorf("the server counts %v calls under %s, which INFRA-3663 deleted", repair, appCoverageResultsRepairCaller)
		}
	})

	t.Run("a later pass writes no further WARN: the check runs at most once each "+delivery.AppCheckInterval.String(), func(t *testing.T) {
		bootReadsAwait(t, "a second delivery reconcile pass", func() (string, bool) {
			return fmt.Sprintf("%d passes", passes()), passes() > 1
		})
		later, stillSuspended := appCoverageWarnings(t, process, appCoverageMissingWarn), appCoverageWarnings(t, process, appCoverageSuspendedWarn)
		t.Logf("after %d delivery reconcile passes: %d WARN lines of a default no installation covers, %d of a suspended installation",
			passes(), len(later), len(stillSuspended))
		if len(later) != 1 || len(stillSuspended) != 1 {
			t.Errorf("after a second pass the server has written %d and %d WARN lines, want one each: the check runs at most once each %s",
				len(later), len(stillSuspended), delivery.AppCheckInterval)
		}
	})
}

func appCoverageWarnings(t *testing.T, process *dispatchProcess, message string) []string {
	t.Helper()
	var warnings []string
	for _, line := range strings.Split(process.Output.Lines(message), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		if !strings.Contains(line, "level=WARN") {
			t.Errorf("the line %s is no WARN: %s", message, line)
		}
		warnings = append(warnings, line)
	}
	return warnings
}

type appCoverageGitHub struct {
	t       *testing.T
	counter *githubtest.Counter
}

func newAppCoverageGitHub(t *testing.T) *appCoverageGitHub {
	g := &appCoverageGitHub{t: t}
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *appCoverageGitHub) serve(w http.ResponseWriter, r *http.Request) {
	bootReadsRateHeaders(w.Header(), 5000)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/app":
		bootReadsWrite(w, http.StatusOK, map[string]any{"id": bootReadsAppID, "slug": "dispatch", "name": "Dispatch"})
	case r.Method == http.MethodGet && path == "/app/installations":
		bootReadsWrite(w, http.StatusOK, []any{
			appCoverageInstallation(appCoverageLiveInstallation, appCoverageLiveAccount, false),
			appCoverageInstallation(appCoverageSuspendedInstallation, appCoverageSuspendedAccount, true),
		})
	case r.Method == http.MethodGet && path == fmt.Sprintf("/app/installations/%d", appCoverageLiveInstallation):
		bootReadsWrite(w, http.StatusOK, appCoverageInstallation(appCoverageLiveInstallation, appCoverageLiveAccount, false))
	case r.Method == http.MethodGet && path == fmt.Sprintf("/app/installations/%d", appCoverageSuspendedInstallation):
		bootReadsWrite(w, http.StatusOK, appCoverageInstallation(appCoverageSuspendedInstallation, appCoverageSuspendedAccount, true))
	case r.Method == http.MethodGet && path == "/app/hook/deliveries":
		bootReadsWrite(w, http.StatusOK, []any{})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		g.mint(w, r)
	case r.Method == http.MethodGet && path == "/installation/repositories":
		g.repositories(w, r)
	case r.Method == http.MethodGet && path == "/rate_limit":
		bootReadsWrite(w, http.StatusOK, bootReadsRateLimit(5000))
	default:
		bootReadsNotFound(w)
	}
}

func (g *appCoverageGitHub) mint(w http.ResponseWriter, r *http.Request) {
	installation := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app/installations/"), "/access_tokens")
	var grant struct {
		Permissions map[string]string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&grant); err != nil && !errors.Is(err, io.EOF) {
		g.t.Errorf("decode the token mint of installation %s: %v", installation, err)
	}
	bootReadsWrite(w, http.StatusCreated, map[string]any{
		"token": appCoverageToken(installation), "expires_at": bootReadsGitHubTime(time.Now().Add(time.Hour)), "permissions": grant.Permissions,
	})
}

func (g *appCoverageGitHub) repositories(w http.ResponseWriter, r *http.Request) {
	served := []any{}
	if strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") == appCoverageToken(fmt.Sprint(appCoverageLiveInstallation)) {
		owner, name, _ := strings.Cut(appCoverageLiveRepo, "/")
		served = append(served, map[string]any{"id": appCoverageLiveRepoID, "name": name, "full_name": appCoverageLiveRepo,
			"owner": map[string]any{"login": owner}, "default_branch": "main", "private": false})
	}
	bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": len(served), "repositories": served})
}

func appCoverageToken(installation string) string {
	return "ghs_app_coverage_" + installation
}

func appCoverageInstallation(id int64, account string, suspended bool) map[string]any {
	installation := bootReadsInstallationObject(id, account)
	if suspended {
		installation["suspended_at"] = bootReadsGitHubTime(time.Now().Add(-time.Hour))
	}
	return installation
}
