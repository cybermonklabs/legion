package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func operationalFalsePolicies(t *testing.T, database *store.Store, tables ...string) {
	t.Helper()
	for _, table := range tables {
		name := pgx.Identifier{table}.Sanitize()
		seedExec(t, database, "hold operational rows from request SQL", `
			alter table `+name+` enable row level security;
			create policy operational_owner_control on `+name+` as restrictive to dispatch_app
			using (false) with check (false)`)
	}
}

func operationalInvokerSeesNothing(t *testing.T, requests *store.Store, table string) {
	t.Helper()
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	var role string
	var rows int
	if err := requests.Pool.QueryRow(ctx, `select current_user::text, count(*) from `+pgx.Identifier{table}.Sanitize()).Scan(&role, &rows); err != nil || role != store.RequestRole || rows != 0 {
		t.Fatalf("invoker read of %s = %q, %d, %v; want dispatch_app and no rows", table, role, rows, err)
	}
}

func operationalWithoutRule(served *server, rule store.OwnerRule) http.Handler {
	mux := http.NewServeMux()
	for _, route := range served.routes() {
		if !slices.Contains(route.OwnerRules, rule) {
			continue
		}
		route.OwnerRules = slices.DeleteFunc(slices.Clone(route.OwnerRules), func(declared store.OwnerRule) bool { return declared == rule })
		mux.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
	}
	return mux
}

func TestOrdinaryNewIssueOwnerBoundary(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		newIssueLabel: "environment", newIssueSession: "env-session", testHooks: true,
	})
	operationalFalsePolicies(t, database, "new_issue_settings")
	var commits atomic.Int32
	checked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := store.WithBeforeCommit(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
			var role string
			var visible int
			if err := tx.QueryRow(ctx, `select current_user::text, (select count(*) from new_issue_settings)`).Scan(&role, &visible); err != nil {
				return err
			}
			if role != store.RequestRole || visible != 0 {
				return fmt.Errorf("new-issue commit runs as %q and sees %d settings", role, visible)
			}
			commits.Add(1)
			return nil
		})
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/settings/new-issue"
		fallback := newIssueSettings{Label: "environment", Session: "env-session"}
		if got := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")); got != fallback {
			t.Fatalf("%s absent defaults = %+v, want %+v", version, got, fallback)
		}
		key := "operational-defaults-" + version
		body := map[string]any{"label": "stored-" + version, "session": "stored-session"}
		before := commits.Load()
		written := keyedRequest(t, checked, http.MethodPut, path, body, "alice", key)
		wantStatus(t, "replace stored defaults", written, http.StatusOK)
		if commits.Load() <= before {
			t.Fatal("the settings transaction did not retain its commit hooks")
		}
		if version == "v2" && !committedAt(t, database, key) {
			t.Fatal("the settings transaction did not mark its request key")
		}
		want := newIssueSettings{Label: "stored-" + version, Session: "stored-session"}
		if got := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")); got != want {
			t.Fatalf("%s stored defaults = %+v, want %+v rather than environment fallback", version, got, want)
		}
		operationalInvokerSeesNothing(t, served.deps.Store, "new_issue_settings")
		var actor model.Actor
		var actorJSON []byte
		if err := database.Pool.QueryRow(t.Context(), `select updated_by from new_issue_settings where singleton`).Scan(&actorJSON); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(actorJSON, &actor); err != nil {
			t.Fatal(err)
		}
		if actor.Kind != "user" || actor.ID != "alice" {
			t.Fatalf("settings actor = %+v, want user alice", actor)
		}
		wantStatus(t, "refuse an invalid session", dispatchRequest(t, checked, http.MethodPut, path,
			map[string]any{"label": "refused", "session": "two words"}, "alice"), http.StatusBadRequest)
		if got := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")); got != want {
			t.Fatalf("invalid settings changed stored defaults: %+v", got)
		}
		if version == "v2" {
			loseAnswer(t, database, key)
		}
		wantStatus(t, "clear both settings without restoring the environment", dispatchRequest(t, checked, http.MethodPut, path,
			map[string]any{"label": "", "session": ""}, "alice"), http.StatusOK)
		if version == "v2" {
			wantStatus(t, "do not repeat a committed write", keyedRequest(t, checked, http.MethodPut, path, body, "alice", key), http.StatusConflict)
		}
		if got := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")); got != (newIssueSettings{}) {
			t.Fatalf("cleared settings fell back or a replay overwrote them: %+v", got)
		}
		deleteKey := "operational-defaults-delete-" + version
		before = commits.Load()
		wantStatus(t, "delete stored defaults", keyedRequest(t, checked, http.MethodDelete, path, nil, "alice", deleteKey), http.StatusNoContent)
		if commits.Load() <= before {
			t.Fatal("the deletion did not retain its commit hooks")
		}
		if version == "v2" && !committedAt(t, database, deleteKey) {
			t.Fatal("the deletion did not mark its request key")
		}
		wantStatus(t, "delete an absent singleton", dispatchRequest(t, checked, http.MethodDelete, path, nil, "alice"), http.StatusNoContent)
		if got := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")); got != fallback {
			t.Fatalf("deleted defaults = %+v, want %+v", got, fallback)
		}
	}
	seedExec(t, database, "seed defaults beneath the process override", `insert into new_issue_settings (singleton, label, session, updated_by)
		values (true, 'stored', 'stored-session', '{"kind":"user","id":"alice"}')`)
	wantStatus(t, "set the process override", dispatchRequest(t, handler, http.MethodPost, "/api/v1/settings/new-issue/_test",
		map[string]any{"label": "override", "session": "override-session"}, "alice"), http.StatusOK)
	for _, version := range []string{"v1", "v2"} {
		if got := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/settings/new-issue", nil, "alice")); got != (newIssueSettings{Label: "override", Session: "override-session"}) {
			t.Fatalf("%s override lost priority: %+v", version, got)
		}
	}
}

func TestOrdinaryDeliverySettingsOwnerBoundary(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, architectureAppOptions(t, deliverySettingsGitHub()))
	operationalFalsePolicies(t, database, "delivery_settings", "delivery_reconcile_progress")
	seedExec(t, database, "refuse one otherwise valid settings replacement", `alter table delivery_settings add constraint operational_settings_control
		check (production_job_names <> array['refused']::text[])`)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/settings/delivery"
		body := map[string]any{
			"deploy_repo": "acme/widgets", "deploy_workflow_path": "deploy.yml",
			"production_job_names": []string{"release", "publish"}, "production_apply_step_name": " Apply ",
			"pr_checks_workflow_path": ".github/workflows/PR-CHECKS.yml", "population_authors": []string{"octocat"},
			"excluded_repos": []string{"acme/excluded"}, "staging_e2e_job_name": " staging-e2e ",
			"staging_apply_job_name": "staging-apply", "pr_checks_rollup_job_name": "checks",
		}
		wantStatus(t, "write settings", dispatchRequest(t, handler, http.MethodPut, path, body, "alice"), http.StatusOK)
		seedExec(t, database, "seed reconcile state", `
			insert into delivery_reconcile_progress (step, scope, through) values ('operational-control', 'acme/widgets', now());
			update delivery_settings set last_event_at = now(), last_reconcile_at = now(), last_error = 'previous error' where singleton`)
		operationalInvokerSeesNothing(t, served.deps.Store, "delivery_settings")
		operationalInvokerSeesNothing(t, served.deps.Store, "delivery_reconcile_progress")
		before := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		wantStatus(t, "read stored settings", before, http.StatusOK)
		body["production_job_names"] = []string{"refused"}
		wantStatus(t, "roll back a refused settings write and progress reset", dispatchRequest(t, handler, http.MethodPut, path, body, "alice"), http.StatusInternalServerError)
		if after := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); after.Body.String() != before.Body.String() {
			t.Fatalf("a refused replacement changed settings: before %s, after %s", before.Body, after.Body)
		}
		var progress int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_reconcile_progress where step = 'operational-control'`).Scan(&progress); err != nil || progress != 1 {
			t.Fatalf("failed replacement left %d progress rows: %v, want one", progress, err)
		}
		body["production_job_names"] = []string{"release", "publish"}
		body["deploy_workflow_path"] = "missing.yml"
		wantStatus(t, "validate workflows before changing settings", dispatchRequest(t, handler, http.MethodPut, path, body, "alice"), http.StatusBadRequest)
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_reconcile_progress where step = 'operational-control'`).Scan(&progress); err != nil || progress != 1 {
			t.Fatalf("workflow refusal left %d progress rows: %v, want one", progress, err)
		}
		body["deploy_workflow_path"] = "deploy.yml"
		response := dispatchRequest(t, handler, http.MethodPut, path, body, "alice")
		wantStatus(t, "replace settings and reset progress together", response, http.StatusOK)
		got := decodeBody[delivery.DeliverySettings](t, response)
		if got.DeployRepo != "acme/widgets" || got.DeployWorkflowPath != ".github/workflows/deploy.yml" ||
			got.PRChecksWorkflowPath != ".github/workflows/pr-checks.yml" || !slices.Equal(got.ProductionJobNames, []string{"release", "publish"}) ||
			got.ProductionApplyStepName == nil || *got.ProductionApplyStepName != "Apply" ||
			!slices.Equal(got.PopulationAuthors, []string{"octocat"}) || !slices.Equal(got.ExcludedRepos, []string{"acme/excluded"}) ||
			got.StagingE2EJobName == nil || *got.StagingE2EJobName != "staging-e2e" ||
			got.StagingApplyJobName == nil || *got.StagingApplyJobName != "staging-apply" ||
			got.PRChecksRollupJobName == nil || *got.PRChecksRollupJobName != "checks" ||
			got.LastEventAt != nil || got.LastReconcileAt != nil || got.LastError != nil ||
			got.UpdatedBy.Kind != "user" || got.UpdatedBy.ID != "alice" || got.UpdatedAt.IsZero() {
			t.Fatalf("stored settings fields and reset state = %+v", got)
		}
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_reconcile_progress`).Scan(&progress); err != nil || progress != 0 {
			t.Fatalf("successful replacement left %d progress rows: %v, want none", progress, err)
		}
		read := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		wantStatus(t, "read the replacement", read, http.StatusOK)
		if actual := decodeBody[delivery.DeliverySettings](t, read); !reflect.DeepEqual(actual, got) {
			t.Fatalf("settings read differs from committed replacement: %+v / %+v", actual, got)
		}
	}
}

func TestOrdinaryCIHistoryOwnerBoundary(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{processLiveWindow: time.Hour})
	operationalFalsePolicies(t, database, "ci_reconcile_passes", "server_processes")
	live := seedServerProcess(t, database, 0)
	old := openCIPass(t, database, live, 26*time.Hour)
	ended := endedCIPass(t, database, live, 6*time.Hour, "complete")
	overtaken := openCIPass(t, database, live, 4*time.Minute)
	killed := openCIPass(t, database, seedServerProcess(t, database, 2*time.Hour), 3*time.Minute)
	goneProcess := seedServerProcess(t, database, 0)
	gone := openCIPass(t, database, goneProcess, 2*time.Minute)
	seedExec(t, database, "remove a departed process", `delete from server_processes where instance = $1`, goneProcess)
	running := openCIPass(t, database, live, time.Minute)
	for _, path := range []string{"/api/v1/ci-reconcile/passes", "/api/v2/ci-reconcile-passes"} {
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		wantStatus(t, "read a live process without the reconcile lease", response, http.StatusOK)
		var passes []ciPassView
		if strings.HasPrefix(path, "/api/v1/") {
			passes = decodeBody[[]ciPassView](t, response)
		} else {
			passes = decodeBody[page[ciPassView]](t, response).Items
		}
		if len(passes) != 5 || passes[0].ID != running || passes[0].State != "ended_without_completing" {
			t.Fatalf("a live process without the lease reads as running: %+v", passes)
		}
	}
	holdCIReconcileLease(t, database)
	operationalInvokerSeesNothing(t, served.deps.Store, "ci_reconcile_passes")
	operationalInvokerSeesNothing(t, served.deps.Store, "server_processes")
	for _, path := range []string{"/api/v1/ci-reconcile/passes", "/api/v2/ci-reconcile-passes"} {
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		wantStatus(t, "read operational CI history", response, http.StatusOK)
		var passes []ciPassView
		if strings.HasPrefix(path, "/api/v1/") {
			passes = decodeBody[[]ciPassView](t, response)
		} else {
			read := decodeBody[page[ciPassView]](t, response)
			if read.Total != 5 {
				t.Fatalf("CI history total = %d, want 5", read.Total)
			}
			passes = read.Items
		}
		if len(passes) != 5 {
			t.Fatalf("%s returned %+v, want five recent passes", path, passes)
		}
		for i, want := range []struct {
			id    int64
			state string
		}{{running, "running"}, {gone, "ended_without_completing"}, {killed, "ended_without_completing"}, {overtaken, "ended_without_completing"}, {ended, "complete"}} {
			if passes[i].ID != want.id || passes[i].State != want.state || (passes[i].Counts != nil) != (want.id == ended) {
				t.Fatalf("%s pass %d = %+v, want %d in state %s", path, i, passes[i], want.id, want.state)
			}
		}
		if counts := passes[4].Counts; counts.RESTRequests != 3 || counts.Records != 5 || counts.Heads != 20 || counts.HeadsKnown != 45 {
			t.Fatalf("ended pass counts = %+v", counts)
		}
	}
	var start time.Time
	if err := database.Pool.QueryRow(t.Context(), `select started_at from ci_reconcile_passes where id = $1`, old).Scan(&start); err != nil {
		t.Fatal(err)
	}
	from, to := url.QueryEscape(start.Format(time.RFC3339Nano)), url.QueryEscape(start.Add(time.Second).Format(time.RFC3339Nano))
	window := decodeBody[page[ciPassView]](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/ci-reconcile-passes?from="+from+"&to="+to, nil, "alice"))
	if window.Total != 1 || len(window.Items) != 1 || window.Items[0].ID != old || window.Items[0].State != "ended_without_completing" {
		t.Fatalf("bounded history forgot the newest pass outside its window: %+v", window)
	}
	exclusive := decodeBody[page[ciPassView]](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/ci-reconcile-passes?to="+from, nil, "alice"))
	if exclusive.Total != 0 || len(exclusive.Items) != 0 {
		t.Fatalf("the exclusive upper bound included its pass: %+v", exclusive)
	}
	wantStatus(t, "refuse reversed CI bounds", dispatchRequest(t, handler, http.MethodGet, "/api/v2/ci-reconcile-passes?from="+to+"&to="+from, nil, "alice"), http.StatusBadRequest)
	seedPeople(t, database, "operational-restricted")
	seedExec(t, database, "restrict the history reader", `update people set member_kind = 'restricted' where email = 'operational-restricted'`)
	for _, path := range []string{"/api/v1/ci-reconcile/passes", "/api/v2/ci-reconcile-passes"} {
		wantStatus(t, "retain the CI history sight gate", dispatchRequest(t, handler, http.MethodGet, path, nil, "operational-restricted"), http.StatusForbidden)
	}
}

func TestOrdinaryOperationalOwnerRulesRequired(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, architectureAppOptions(t, deliverySettingsGitHub()))
	operationalFalsePolicies(t, database, "new_issue_settings", "delivery_settings", "delivery_reconcile_progress", "ci_reconcile_passes", "server_processes")
	newIssue := map[string]any{"label": "kept", "session": "kept-session"}
	settings := map[string]any{
		"deploy_repo": "acme/widgets", "deploy_workflow_path": "deploy.yml", "production_job_names": []string{"release"},
		"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
	}
	wantStatus(t, "seed configured defaults", dispatchRequest(t, handler, http.MethodPut, "/api/v2/settings/new-issue", newIssue, "alice"), http.StatusOK)
	wantStatus(t, "seed delivery settings", dispatchRequest(t, handler, http.MethodPut, "/api/v2/settings/delivery", settings, "alice"), http.StatusOK)
	seedExec(t, database, "seed progress that refused replacements must retain", `insert into delivery_reconcile_progress (step, scope, through) values ('kept', 'acme/widgets', now())`)
	endedCIPass(t, database, seedServerProcess(t, database, 0), time.Minute, "complete")
	for _, version := range []string{"v1", "v2"} {
		prefix := "/api/" + version
		ciPath := prefix + "/ci-reconcile/passes"
		if version == "v2" {
			ciPath = prefix + "/ci-reconcile-passes"
		}
		for _, operation := range []struct {
			rule         store.OwnerRule
			method, path string
			body         any
		}{
			{store.OwnerReadsNewIssueSettings, http.MethodGet, prefix + "/settings/new-issue", nil},
			{store.OwnerWritesNewIssueSettings, http.MethodPut, prefix + "/settings/new-issue", map[string]any{"label": "refused", "session": ""}},
			{store.OwnerWritesNewIssueSettings, http.MethodDelete, prefix + "/settings/new-issue", nil},
			{store.OwnerReadsDeliverySettings, http.MethodGet, prefix + "/settings/delivery", nil},
			{store.OwnerReplacesDeliverySettings, http.MethodPut, prefix + "/settings/delivery", settings},
			{store.OwnerReadsCIReconcilePasses, http.MethodGet, ciPath, nil},
		} {
			response := dispatchRequest(t, operationalWithoutRule(served, operation.rule), operation.method, operation.path, operation.body, "alice")
			wantStatus(t, "refuse an operation without its exact owner rule", response, http.StatusInternalServerError)
		}
	}
	read := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/settings/new-issue", nil, "alice"))
	if read != (newIssueSettings{Label: "kept", Session: "kept-session"}) {
		t.Fatalf("undeclared mutations changed defaults: %+v", read)
	}
	var progress int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_reconcile_progress where step = 'kept'`).Scan(&progress); err != nil || progress != 1 {
		t.Fatalf("undeclared replacement left %d progress rows: %v", progress, err)
	}
}

func TestOrdinaryOperationalSettingsKeepScopedRefusals(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, architectureAppOptions(t, deliverySettingsGitHub()))
	operationalFalsePolicies(t, rig.database, "new_issue_settings", "delivery_settings", "delivery_reconcile_progress")
	for _, version := range []string{"v1", "v2"} {
		prefix := "/api/" + version + "/settings/"
		for _, operation := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPut, prefix + "new-issue", map[string]any{"label": "refused", "session": ""}},
			{http.MethodDelete, prefix + "new-issue", nil},
			{http.MethodPut, prefix + "delivery", map[string]any{
				"deploy_repo": "acme/widgets", "deploy_workflow_path": "deploy.yml", "production_job_names": []string{"release"},
				"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
			}},
		} {
			response := rig.send(t, scopedToken, operation.method, operation.path, operation.body)
			if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden || code != "OAUTH_SCOPE_REQUIRED" {
				t.Fatalf("project credential settings write = %d %s, want the existing settings scope refusal", response.Code, response.Body)
			}
		}
	}
	var settings int
	if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from new_issue_settings) + (select count(*) from delivery_settings)`).Scan(&settings); err != nil || settings != 0 {
		t.Fatalf("scoped refusals stored %d settings rows: %v", settings, err)
	}
}

func TestOrdinaryDeliverySettingsConsumerBoundaries(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, architectureAppOptions(t, deliverySettingsGitHub()))
	operationalFalsePolicies(t, database, "delivery_settings", "delivery_runs")
	settings := map[string]any{
		"deploy_repo": "acme/widgets", "deploy_workflow_path": "deploy.yml", "production_job_names": []string{"release"},
		"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
	}
	wantStatus(t, "configure delivery consumers", dispatchRequest(t, handler, http.MethodPut, "/api/v2/settings/delivery", settings, "alice"), http.StatusOK)
	seedExec(t, database, "seed a run that remains hidden", `insert into delivery_runs
		(repo, run_id, kind, head_sha, head_commit_at, started_at, conclusion, url, head_branch, event)
		values ('acme/widgets', 41, 'deploy', 'head', now(), now(), 'success', 'https://example.test/run/41', 'main', 'push')`)
	operationalInvokerSeesNothing(t, served.deps.Store, "delivery_runs")
	without := operationalWithoutRule(served, store.OwnerReadsDeliverySettings)
	for _, version := range []string{"v1", "v2"} {
		prefix := "/api/" + version
		for _, path := range []string{"/delivery/timeline", "/delivery/measures", "/delivery/pipeline"} {
			target := prefix + path
			wantStatus(t, "read delivery with hidden configuration", dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK)
			wantStatus(t, "refuse the consumer without its singleton rule", dispatchRequest(t, without, http.MethodGet, target, nil, "alice"), http.StatusInternalServerError)
		}
		runPath := prefix + "/delivery/runs/41"
		if version == "v2" {
			runPath = prefix + "/deploy-runs/41"
		}
		response := dispatchRequest(t, handler, http.MethodGet, runPath, nil, "alice")
		if code, _ := refusalOf(t, response); response.Code != http.StatusNotFound || code == "DELIVERY_NOT_CONFIGURED" {
			t.Fatalf("the singleton read hid settings or elevated a run: %d %s", response.Code, response.Body)
		}
		wantStatus(t, "refuse the run consumer without its singleton rule", dispatchRequest(t, without, http.MethodGet, runPath, nil, "alice"), http.StatusInternalServerError)
	}
}
