package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const unconfiguredReconcileLine = `msg="dispatch delivery: delivery is not configured`

func TestAStartedServerNamesEachDefaultRepositoryTheAppDoesNotCover(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cieventstest.ServeForTest(t, database.Pool)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo) values
			('HELD', 'HELD', 'alice', 'acme/widgets'),
			('GONE', 'GONE', 'alice', 'acme/gone'),
			('COLD', 'COLD', 'alice', 'frozen/tools')`); err != nil {
		t.Fatalf("seed the projects and their default repositories: %v", err)
	}
	github := serveInstalledApp(t,
		appInstallation{id: 77, account: "Acme", repositories: []string{"Acme/Widgets"}},
		appInstallation{id: 78, account: "Frozen", suspended: true, repositories: []string{"Frozen/tools"}})
	_, natsURL := testnats.Start(t)
	env := settingsFileValues(readSettingsFile(t, productionGitHubLoopsFile))
	for name, value := range suppliedValues(t) {
		env[name] = value
	}
	env["DISPATCH_GITHUB_API_BASE"] = github.URL()
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = (24 * time.Hour).String()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env,
		Without: []string{"DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY"}})
	logOutputOnFailureEvent(t, "envoy-dispatch", process)
	process.waitHealthy(t)

	answer := process.waitForGitHubReads(t, func(answer healthzAnswer) string {
		if entry := answer.reads[string(githubreads.DeliveryReconcile)]; entry.At == nil {
			return "the delivery reconcile has recorded no pass"
		}
		return ""
	})
	if passes := process.logLines(unconfiguredReconcileLine); len(passes) != 1 {
		t.Fatalf("the server ran %d delivery reconcile passes, want the first alone: %v", len(passes), passes)
	}
	entry := answer.reads[string(githubreads.DeliveryReconcile)]
	if entry.State != "failed" || entry.Cause == nil {
		t.Fatalf("/healthz's %s after the first pass is %q, want failed with a cause: %s", githubreads.DeliveryReconcile, entry.State, answer.body)
	}
	for _, named := range []string{"acme/gone", "the App installation on Frozen is suspended", "frozen/tools"} {
		if !strings.Contains(*entry.Cause, named) {
			t.Errorf("/healthz's %s cause does not name %q: %s", githubreads.DeliveryReconcile, named, *entry.Cause)
		}
	}
	if strings.Contains(strings.ToLower(*entry.Cause), "acme/widgets") {
		t.Errorf("/healthz's %s cause names acme/widgets, which the App covers: %s", githubreads.DeliveryReconcile, *entry.Cause)
	}

	for _, row := range []struct {
		message string
		fields  []string
	}{
		{"dispatch: delivery reconcile skipped a repository it holds no token for", []string{"repositories_without_app=acme/gone ", "count=1"}},
		{"dispatch: delivery reconcile skipped a repository whose App installation is suspended", []string{"account=Frozen ", "defaults_unchecked=frozen/tools"}},
	} {
		lines := process.logLines("level=WARN", "msg="+strconv.Quote(row.message))
		if len(lines) != 1 || !holdsAll(lines[0], row.fields...) {
			t.Errorf("the first pass logged %q as %v, want one line holding %q", row.message, lines, row.fields)
		}
	}
	for _, line := range process.logLines("level=WARN") {
		if strings.Contains(strings.ToLower(line), "acme/widgets") {
			t.Errorf("the server warned of acme/widgets, which the App covers: %s", line)
		}
	}

	samples := gitHubSamples(t, string(process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)))
	if calls := counted(samples, "envoy_dispatch_github_requests_total", map[string]string{"caller": "app_coverage"}); calls == 0 {
		t.Error("envoy_dispatch_github_requests_total counts no call of the first pass's check of the App under caller app_coverage")
	}
	for _, sample := range samples {
		if sample.labels["caller"] == "ci_results_repair" {
			t.Errorf("/metrics names the caller ci_results_repair: %s %v", sample.name, sample.labels)
			break
		}
	}
}

type appInstallation struct {
	id           int64
	account      string
	suspended    bool
	repositories []string
}

func serveInstalledApp(t *testing.T, installations ...appInstallation) *githubtest.Counter {
	t.Helper()
	permissions := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
	encode := func(w http.ResponseWriter, value any) {
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Errorf("encode the fake GitHub's answer: %v", err)
		}
	}
	entry := func(installation appInstallation) map[string]any {
		listed := map[string]any{"id": installation.id, "app_id": 5341305, "app_slug": "app-coverage",
			"account": map[string]any{"login": installation.account}, "permissions": permissions}
		if installation.suspended {
			listed["suspended_at"] = "2026-11-30T00:00:00Z"
		}
		return listed
	}
	token := func(installation appInstallation) string { return fmt.Sprintf("ghs_installation_%d", installation.id) }
	firstPage := func(r *http.Request) bool { page := r.URL.Query().Get("page"); return page == "" || page == "1" }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		listed := []any{}
		if firstPage(r) {
			for _, installation := range installations {
				listed = append(listed, entry(installation))
			}
		}
		encode(w, listed)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		for _, installation := range installations {
			for _, repository := range installation.repositories {
				if strings.EqualFold(repository, r.PathValue("owner")+"/"+r.PathValue("repo")) {
					encode(w, entry(installation))
					return
				}
			}
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		for _, installation := range installations {
			if strconv.FormatInt(installation.id, 10) != r.PathValue("id") {
				continue
			}
			if installation.suspended {
				http.Error(w, `{"message":"This installation has been suspended"}`, http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusCreated)
			encode(w, map[string]any{"token": token(installation), "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": permissions})
			return
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		repositories := []any{}
		for _, installation := range installations {
			if firstPage(r) && r.Header.Get("Authorization") == "Bearer "+token(installation) {
				for _, repository := range installation.repositories {
					repositories = append(repositories, map[string]any{"full_name": repository})
				}
			}
		}
		encode(w, map[string]any{"total_count": len(repositories), "repositories": repositories})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	return githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

func awaitReconcilePass(t *testing.T, process *dispatchProcess) {
	t.Helper()
	testwait.Until(t, "the delivery reconcile's first pass", func() (string, bool) {
		return "no line " + unconfiguredReconcileLine, len(process.logLines(unconfiguredReconcileLine)) != 0
	})
}
