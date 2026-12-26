package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func deliveryPrivacyViewerContext(t *testing.T, allowed bool, project, hidden string) context.Context {
	t.Helper()
	viewer := model.Viewer{Person: accessFull, Open: true, AnyPrivate: true, Sees: []string{project}}
	if allowed {
		viewer.Person = accessOwner
		viewer.Sees = []string{hidden, project}
		slices.Sort(viewer.Sees)
	}
	return withHeldViewer(t.Context(), viewer)
}

func TestDeliverySettingsAndFreshnessProjectReconcileErrorsForEveryHTTPReader(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	var failureBody string
	upstream := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/installation" {
			t.Errorf("unexpected reconcile GitHub request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, failureBody)
	}})
	f := newAccessFixture(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: upstream,
		clock:         clocktest.New(at),
	})
	visible, hidden := f.project(t, "SETOPEN"), f.project(t, "SETHIDE")
	wantStatus(t, "list limited reader on the visible control", f.send(t, http.MethodPut,
		"/api/v2/projects/SETOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	f.makePrivate(t, "SETHIDE")
	for _, login := range []string{accessFull, accessRestricted} {
		wantStatus(t, "hidden source stays inaccessible", f.send(t, http.MethodGet, "/api/v2/issues/"+hidden, nil, login), http.StatusNotFound)
	}
	settings := pipelineSettings()
	settings.ExcludedRepos = []string{"acme/unrelated"}
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, settings, model.Actor{Kind: "user", ID: accessOwner}); err != nil {
		t.Fatal(err)
	}
	lastReconcile := at.Add(-time.Hour)
	if err := delivery.RecordReconcileSuccess(t.Context(), f.database.Pool, lastReconcile); err != nil {
		t.Fatal(err)
	}
	if err := delivery.RecordEventAt(t.Context(), f.database.Pool); err != nil {
		t.Fatal(err)
	}
	failureBody = fmt.Sprintf(`{"message":"failed for %s and %s; NOISSUE-73 ordinary marker"}`, hidden, visible)
	wantError := "GET " + upstream + "/repos/acme/widgets/installation: status 422: " + failureBody
	wantRedacted := "GET " + upstream + "/repos/acme/widgets/installation: status 422: " +
		fmt.Sprintf(`{"message":"failed for and %s; NOISSUE-73 ordinary marker"}`, visible)
	callers, err := f.database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("settings privacy reconcile")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	recorded := false
	delivery.NewReconcile(f.database.Pool, f.deps.GitHub, f.deps.Events, f.deps.Attributor).
		RecordGitHubReads(func(_ context.Context, read githubreads.Read, succeeded bool, cause string) error {
			recorded = true
			if read != githubreads.DeliveryReconcile || succeeded || !strings.Contains(cause, hidden) {
				t.Errorf("reconcile attempt = %s succeeded=%t cause=%q, want the real hidden-source failure", read, succeeded, cause)
			}
			cancel()
			return nil
		}).FirstPassAtStart().Run(ctx, leases)
	if !recorded {
		t.Fatal("the real reconcile pass did not record its failed GitHub read")
	}
	stored, err := delivery.GetSettings(t.Context(), f.database.Pool)
	if err != nil || stored.LastError == nil || *stored.LastError != wantError || stored.LastReconcileAt == nil || !stored.LastReconcileAt.Equal(lastReconcile) {
		t.Fatalf("persisted reconcile failure = %+v (%v), want %q without advancing last_reconcile_at", stored, err, wantError)
	}
	merged := at.Add(-4 * time.Hour)
	if err := delivery.UpsertPullRequest(t.Context(), f.database.Pool, delivery.DeliveryPullRequest{
		Repo: settings.DeployRepo, Number: 41, Title: "Visible delivery control", URL: "https://github.com/acme/widgets/pull/41",
		Author: "octocat", CreatedAt: new(merged.Add(-time.Hour)), MergedAt: &merged,
		FirstCommitAt: new(merged.Add(-time.Hour)), IssueKey: &visible, Additions: new(3), Deletions: new(1),
	}); err != nil {
		t.Fatal(err)
	}
	started := merged.Add(time.Hour)
	seedPipelineRun(t, f.database.Pool, delivery.DeliveryRun{
		RunID: 941, Kind: delivery.DeliveryRunKindDeploy, StartedAt: started, CreatedAt: &started,
		CompletedAt: new(started.Add(10 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionSuccess),
		HeadBranch: new("main"), Event: new("push"),
	}, []pipelineFixtureJob{{name: settings.ProductionJobNames[0], conclusion: "success", start: started, end: started.Add(10 * time.Minute)}})
	type probe struct{ target, kind string }
	probes := map[string]probe{}
	window := "?from=2026-10-01T00:00:00Z&to=2026-10-03T00:00:00Z"
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		probes[prefix+"/settings/delivery"] = probe{prefix + "/settings/delivery", "settings"}
		probes[prefix+"/delivery/timeline"] = probe{prefix + "/delivery/timeline" + window, "timeline"}
		probes[prefix+"/delivery/measures"] = probe{prefix + "/delivery/measures" + window, "measures"}
		probes[prefix+"/delivery/pipeline"] = probe{prefix + "/delivery/pipeline?at=2026-10-02T12:00:00Z", "pipeline"}
	}
	probes["/api/v1/delivery/runs/{id}"] = probe{"/api/v1/delivery/runs/941", "run"}
	probes["/api/v2/deploy-runs/{id}"] = probe{"/api/v2/deploy-runs/941", "run"}
	mounted := map[string]bool{}
	for _, route := range (&server{deps: f.deps}).routes() {
		if route.Method != http.MethodGet || !slices.Contains(route.OwnerRules, delivery.OwnerReadsDeliverySettings) {
			continue
		}
		if _, exists := probes[route.Pattern]; !exists {
			t.Fatalf("settings/freshness reader has no behavior probe: %s %s", route.Method, route.Pattern)
		}
		mounted[route.Pattern] = true
	}
	if len(mounted) != len(probes) {
		t.Fatalf("mounted settings readers = %v, want all %d behavior probes", mounted, len(probes))
	}
	for pattern, p := range probes {
		t.Run(pattern, func(t *testing.T) {
			var unchanged map[string]any
			for _, login := range []string{accessFull, accessOwner, accessFull} {
				response := f.send(t, http.MethodGet, p.target, nil, login)
				wantStatus(t, "mounted settings reader as "+login, response, http.StatusOK)
				answer := decodeBody[map[string]any](t, response)
				want := wantRedacted
				if login == accessOwner {
					want = wantError
				} else if strings.Contains(response.Body.String(), hidden) {
					t.Errorf("hidden issue identity entered %s as %s: %s", pattern, login, response.Body)
				}
				switch p.kind {
				case "settings":
					assertDeliveryPrivacyKeys(t, answer, "deploy_repo", "deploy_workflow_path", "production_job_names", "production_apply_step_name", "pr_checks_workflow_path", "population_authors", "excluded_repos", "staging_e2e_job_name", "staging_apply_job_name", "pr_checks_rollup_job_name", "last_event_at", "last_reconcile_at", "last_error", "updated_by", "updated_at")
					assertDeliveryPrivacyError(t, answer, want)
					got := decodeBody[delivery.DeliverySettings](t, response)
					got.LastError = stored.LastError
					assertDeliveryPrivacySettings(t, got, stored)
				case "timeline":
					body := decodeBody[deliveryTimelineWithMeasures](t, response)
					if len(body.PRs) != 1 || body.PRs[0].ID != "acme/widgets#41" || len(body.Runs) != 1 || body.Runs[0].ID != 941 {
						t.Fatalf("timeline lost seeded public content: %s", response.Body)
					}
					assertDeliveryPrivacyFreshness(t, answer["freshness"], want, stored)
					embedded, ok := answer["measures"].(map[string]any)
					if !ok {
						t.Fatalf("timeline dropped its embedded measures response: %#v", answer)
					}
					assertDeliveryPrivacyFreshness(t, embedded["freshness"], want, stored)
				case "measures":
					assertDeliveryPrivacyFreshness(t, answer["freshness"], want, stored)
				case "pipeline":
					body := decodeBody[deliveryPipelineResponse](t, response)
					if body.ProductionApply.Job != "widgets-release / widgets-release" || len(body.Days) != 7 {
						t.Fatalf("pipeline lost configured public semantics: %s", response.Body)
					}
					assertDeliveryPrivacyFreshness(t, answer["freshness"], want, stored)
				case "run":
					assertDeliveryPrivacyKeys(t, answer, "id", "url", "jobs")
					body := decodeBody[delivery.DeliveryRunDetailView](t, response)
					if body.ID != 941 || len(body.Jobs) != 1 || body.Jobs[0].Name != "widgets-release / widgets-release" {
						t.Fatalf("run detail lost seeded public content: %s", response.Body)
					}
				}
				if unchanged == nil {
					unchanged = answer
				} else if !reflect.DeepEqual(answer, unchanged) {
					t.Errorf("reader %s changed the response beyond hidden last_error text: got %#v, want %#v", login, answer, unchanged)
				}
			}
			if p.kind == "settings" {
				for _, login := range []string{accessRestricted, accessOwner, accessRestricted} {
					response := f.send(t, http.MethodGet, p.target, nil, login)
					wantStatus(t, "limited reader keeps operational settings access", response, http.StatusOK)
					want := wantRedacted
					if login == accessOwner {
						want = wantError
					}
					answer := decodeBody[map[string]any](t, response)
					assertDeliveryPrivacyError(t, answer, want)
					if !reflect.DeepEqual(answer, unchanged) {
						t.Errorf("settings changed for %s beyond hidden error text: %#v", login, answer)
					}
				}
			}
			if p.kind == "timeline" || p.kind == "measures" || p.kind == "pipeline" {
				for _, login := range []string{accessRestricted, accessOwner, accessRestricted} {
					response := f.send(t, http.MethodGet, p.target, nil, login)
					wantStatus(t, "limited freshness consumer "+p.kind, response, http.StatusOK)
					want := wantRedacted
					if login == accessOwner {
						want = wantError
					} else if strings.Contains(response.Body.String(), hidden) {
						t.Errorf("hidden issue identity entered %s as %s: %s", pattern, login, response.Body)
					}
					answer := decodeBody[map[string]any](t, response)
					assertDeliveryPrivacyFreshness(t, answer["freshness"], want, stored)
					if p.kind == "timeline" {
						embedded, ok := answer["measures"].(map[string]any)
						if !ok {
							t.Fatalf("timeline dropped embedded measures for %s: %#v", login, answer)
						}
						assertDeliveryPrivacyFreshness(t, embedded["freshness"], want, stored)
					}
				}
			}
			anonymous := dispatchRequest(t, f.handler, http.MethodGet, p.target, nil, "")
			wantStatus(t, "anonymous settings consumer", anonymous, http.StatusUnauthorized)
		})
	}
	after, err := delivery.GetSettings(t.Context(), f.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	assertDeliveryPrivacySettings(t, after, stored)
}

func assertDeliveryPrivacyError(t *testing.T, value map[string]any, want string) {
	t.Helper()
	if got, present := value["last_error"]; !present || got != want {
		t.Fatalf("last_error = %#v (present=%t), want %q", got, present, want)
	}
	value["last_error"] = "<reader-specific error>"
}

func assertDeliveryPrivacyFreshness(t *testing.T, value any, want string, settings delivery.DeliverySettings) {
	t.Helper()
	freshness, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("freshness = %#v, want the complete freshness object", value)
	}
	assertDeliveryPrivacyKeys(t, freshness, "last_event_at", "last_reconcile_at", "last_error", "unfetchable_count")
	if freshness["last_event_at"] != settings.LastEventAt.Format(time.RFC3339Nano) ||
		freshness["last_reconcile_at"] != settings.LastReconcileAt.Format(time.RFC3339Nano) || freshness["unfetchable_count"] != float64(0) {
		t.Errorf("freshness changed beyond last_error: %#v", freshness)
	}
	assertDeliveryPrivacyError(t, freshness, want)
}

func assertDeliveryPrivacyKeys(t *testing.T, value map[string]any, keys ...string) {
	t.Helper()
	if len(value) != len(keys) {
		t.Fatalf("response shape has %d members, want %d: %#v", len(value), len(keys), value)
	}
	for _, key := range keys {
		if _, present := value[key]; !present {
			t.Errorf("response dropped member %q: %#v", key, value)
		}
	}
}

func assertDeliveryPrivacySettings(t *testing.T, got, want delivery.DeliverySettings) {
	t.Helper()
	actual, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(actual) != string(expected) {
		t.Errorf("settings = %s, want %s", actual, expected)
	}
}

func TestDeliverySettingsProjectOnlyHiddenReferencesWithoutMutatingSharedValues(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	visible, hidden := f.project(t, "CONFIGOPEN"), f.project(t, "CONFIGHIDE")
	f.makePrivate(t, "CONFIGHIDE")
	settings := pipelineSettings()
	settings.DeployRepo = "acme/" + hidden
	settings.DeployWorkflowPath = ".github/workflows/" + hidden + ".yml"
	settings.PRChecksWorkflowPath = ".github/workflows/" + hidden + "-checks.yml"
	settings.ProductionJobNames = []string{"release " + hidden + " gate", "  public  whitespace  "}
	settings.ProductionApplyStepName = new("apply " + hidden + " step")
	settings.PopulationAuthors = []string{"author-" + hidden, "octocat"}
	settings.ExcludedRepos = []string{"acme/" + hidden, "acme/unrelated"}
	settings.StagingE2EJobName = new("e2e " + hidden + " run")
	settings.StagingApplyJobName = new("  unchanged  staging  ")
	settings.PRChecksRollupJobName = new("checks " + visible)
	actor := model.Actor{
		Kind: "session", ID: "settings-writer", Owner: new(accessOwner),
		Origin: &model.ActorOrigin{Host: "  unchanged  host  ", Cwd: "/workspace/" + hidden, SessionTitle: "work " + hidden + " safely"},
		Act:    &model.ActorAct{Session: "delegated-" + hidden, TokenName: "token " + hidden + " name", Scopes: []string{model.ScopeSettings}},
	}
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, settings, actor); err != nil {
		t.Fatal(err)
	}
	if err := delivery.RecordReconcileError(t.Context(), f.database.Pool, "failed "+hidden+" beside "+visible+"; NOISSUE-73"); err != nil {
		t.Fatal(err)
	}
	stored, err := delivery.GetSettings(t.Context(), f.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	var want delivery.DeliverySettings
	if err := json.Unmarshal(encoded, &want); err != nil {
		t.Fatal(err)
	}
	want.DeployRepo = "acme/"
	want.DeployWorkflowPath = ".github/workflows/.yml"
	want.PRChecksWorkflowPath = ".github/workflows/-checks.yml"
	want.ProductionJobNames = []string{"release gate", "  public  whitespace  "}
	want.ProductionApplyStepName = new("apply step")
	want.PopulationAuthors = []string{"author-", "octocat"}
	want.ExcludedRepos = []string{"acme/", "acme/unrelated"}
	want.StagingE2EJobName = new("e2e run")
	want.LastError = new("failed beside " + visible + "; NOISSUE-73")
	want.UpdatedBy.Origin.Cwd = "/workspace/"
	want.UpdatedBy.Origin.SessionTitle = "work safely"
	want.UpdatedBy.Act.Session = "delegated-"
	want.UpdatedBy.Act.TokenName = "token name"
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, login := range []string{accessFull, accessOwner, accessFull} {
			response := f.send(t, http.MethodGet, prefix+"/settings/delivery", nil, login)
			wantStatus(t, "settings with copied config and actor text", response, http.StatusOK)
			expected := want
			if login == accessOwner {
				expected = stored
			}
			assertDeliveryPrivacySettings(t, decodeBody[delivery.DeliverySettings](t, response), expected)
		}
	}
	served := directServer(f.deps)
	for _, allowed := range []bool{false, true, false} {
		viewer := model.Viewer{Person: accessFull, Open: true, AnyPrivate: true, Sees: []string{"CONFIGOPEN"}}
		expected := want
		if allowed {
			viewer.Person, viewer.Sees = accessOwner, []string{"CONFIGHIDE", "CONFIGOPEN"}
			expected = stored
		}
		got, err := served.projectDeliverySettings(withHeldViewer(t.Context(), viewer), stored)
		if err != nil {
			t.Fatal(err)
		}
		assertDeliveryPrivacySettings(t, got, expected)
		if after, err := json.Marshal(stored); err != nil || string(after) != string(encoded) {
			t.Fatalf("projection mutated a shared pointer, slice or actor: %s (%v), want %s", after, err, encoded)
		}
	}
}

func TestDeliverySettingsPrivacyKeepsMissingAndInvalidHTTPAnswers(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		response := f.send(t, http.MethodGet, prefix+"/settings/delivery", nil, accessFull)
		wantStatus(t, "unconfigured settings remain null", response, http.StatusOK)
		if strings.TrimSpace(response.Body.String()) != "null" {
			t.Errorf("unconfigured settings = %s, want null", response.Body)
		}
		for _, suffix := range []string{"/delivery/timeline", "/delivery/measures", "/delivery/pipeline"} {
			missing := f.send(t, http.MethodGet, prefix+suffix, nil, accessFull)
			wantStatus(t, "unconfigured delivery consumer", missing, http.StatusNotFound)
			if got := gateRefusalOf(missing).Code; got != "DELIVERY_NOT_CONFIGURED" {
				t.Errorf("unconfigured %s refusal = %s, want DELIVERY_NOT_CONFIGURED", suffix, got)
			}
		}
		run := "/delivery/runs/941"
		if prefix == "/api/v2" {
			run = "/deploy-runs/941"
		}
		wantStatus(t, "unconfigured run detail", f.send(t, http.MethodGet, prefix+run, nil, accessFull), http.StatusNotFound)
		for _, target := range []string{prefix + "/delivery/timeline?from=wrong", prefix + "/delivery/measures?to=wrong", prefix + "/delivery/pipeline?at=wrong", prefix + strings.TrimSuffix(run, "941") + "wrong"} {
			wantStatus(t, "invalid delivery reader input", f.send(t, http.MethodGet, target, nil, accessFull), http.StatusBadRequest)
		}
	}
	requests := storetest.Request(t, f.database)
	ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{Person: accessFull, Open: true}),
		"undeclared settings privacy reader", nil)
	if _, err := delivery.GetSettings(ctx, requests.Pool); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared settings read = %v, want ErrOwnerRuleNotDeclared", err)
	}
	ctx = store.WithOwnerRules(ctx, "settings privacy role control", []store.OwnerRule{delivery.OwnerReadsDeliverySettings})
	if _, err := delivery.GetSettings(ctx, requests.Pool); !errors.Is(err, delivery.ErrNoSettings) {
		t.Fatalf("declared missing settings read = %v, want ErrNoSettings", err)
	}
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, pipelineSettings(), model.Actor{Kind: "user", ID: accessOwner}); err != nil {
		t.Fatal(err)
	}
	if _, err := delivery.GetSettings(ctx, requests.Pool); err != nil {
		t.Fatalf("declared configured settings read: %v", err)
	}
	var role string
	var rows int
	if err := requests.Pool.QueryRow(ctx, `select current_user::text, (select count(*) from delivery_settings)`).Scan(&role, &rows); err != nil || role != store.RequestRole || rows != 0 {
		t.Fatalf("settings read left role=%q raw rows=%d (%v), want dispatch_app and zero rows", role, rows, err)
	}
}

func TestDeliveryPipelineProjectsConfiguredJobNamesAfterComputingTheirTimings(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAccessFixture(t, testServerOptions{clock: clocktest.New(at)})
	visible, hidden := f.project(t, "CARDOPEN"), f.project(t, "CARDHIDE")
	f.makePrivate(t, "CARDHIDE")
	settings := pipelineSettings()
	settings.ProductionJobNames = []string{"release " + hidden + " " + visible + " gate"}
	settings.StagingE2EJobName = new("e2e " + hidden + " run")
	settings.StagingApplyJobName = new("  unchanged  staging  ")
	settings.PRChecksRollupJobName = new("rollup " + hidden + " result")
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, settings, model.Actor{Kind: "user", ID: accessOwner}); err != nil {
		t.Fatal(err)
	}
	if err := delivery.RecordReconcileError(t.Context(), f.database.Pool, "  unchanged  diagnostic  "); err != nil {
		t.Fatal(err)
	}
	started := at.Add(-2 * time.Hour)
	seedPipelineRun(t, f.database.Pool, delivery.DeliveryRun{
		RunID: 942, Kind: delivery.DeliveryRunKindDeploy, StartedAt: started, CreatedAt: &started,
		CompletedAt: new(started.Add(30 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionSuccess),
		HeadBranch: new("main"), Event: new("push"),
	}, []pipelineFixtureJob{
		{name: settings.ProductionJobNames[0], conclusion: "success", start: started, end: started.Add(10 * time.Minute)},
		{name: *settings.StagingE2EJobName, conclusion: "success", start: started, end: started.Add(20 * time.Minute)},
		{name: *settings.StagingApplyJobName, conclusion: "success", start: started, end: started.Add(30 * time.Minute)},
	})
	for i := range 50 {
		checksAt := started.Add(-time.Duration(i) * time.Minute)
		seedPipelineRun(t, f.database.Pool, delivery.DeliveryRun{
			RunID: 1000 + int64(i), Kind: delivery.DeliveryRunKindPRChecks, StartedAt: checksAt, CreatedAt: &checksAt,
			CompletedAt: new(checksAt.Add(15 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionFailure),
			Event: new("pull_request"),
		}, []pipelineFixtureJob{
			{name: *settings.PRChecksRollupJobName, conclusion: "failure", start: checksAt, end: checksAt.Add(15 * time.Minute)},
			{name: "build " + hidden + " unit", conclusion: "failure", start: checksAt, end: checksAt.Add(10 * time.Minute)},
			{name: "build unit", conclusion: "failure", start: checksAt, end: checksAt.Add(5 * time.Minute)},
			{name: "  unchanged  lint  ", conclusion: "failure", start: checksAt, end: checksAt.Add(time.Minute)},
		})
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		var unchanged map[string]any
		for _, login := range []string{accessFull, accessOwner, accessFull} {
			response := f.send(t, http.MethodGet, prefix+"/delivery/pipeline?at=2026-10-02T12:00:00Z", nil, login)
			wantStatus(t, "pipeline configured job identities as "+login, response, http.StatusOK)
			answer := decodeBody[map[string]any](t, response)
			assertDeliveryPrivacyKeys(t, answer, "days", "computed_at", "pr_checks", "staging_e2e", "staging_apply", "production_apply", "merge_to_production", "opened_to_merge", "targets", "freshness")
			body := decodeBody[deliveryPipelineResponse](t, response)
			if body.PRChecks.Run.Total.N != 50 || body.PRChecks.Run.Total.Failure != 50 ||
				len(body.PRChecks.FailingJobs) != 3 || len(body.PRChecks.SlowestJobs) != 4 {
				t.Fatalf("raw rollup exclusion or job grouping changed: %+v", body.PRChecks)
			}
			for _, job := range body.PRChecks.FailingJobs {
				if job.Failures != 50 || job.Results != 50 || strings.HasPrefix(job.Name, "rollup ") {
					t.Errorf("rollup entered failing jobs or projected labels merged distinct groups: %+v", job)
				}
			}
			checks, ok := answer["pr_checks"].(map[string]any)
			if !ok {
				t.Fatalf("pipeline dropped PR-check answers: %#v", answer)
			}
			for _, jobs := range []struct {
				field string
				want  []string
			}{
				{"slowest_jobs", []string{*settings.PRChecksRollupJobName, "build " + hidden + " unit", "build unit", "  unchanged  lint  "}},
				{"failing_jobs", []string{"  unchanged  lint  ", "build " + hidden + " unit", "build unit"}},
			} {
				rows, ok := checks[jobs.field].([]any)
				if !ok || len(rows) != len(jobs.want) {
					t.Fatalf("%s lost raw job groups: %#v", jobs.field, checks[jobs.field])
				}
				for i, row := range rows {
					value, ok := row.(map[string]any)
					if !ok {
						t.Fatalf("%s row = %#v, want a complete job object", jobs.field, row)
					}
					want := jobs.want[i]
					if login != accessOwner {
						switch want {
						case *settings.PRChecksRollupJobName:
							want = "rollup result"
						case "build " + hidden + " unit":
							want = "build unit"
						}
					}
					if value["name"] != want {
						t.Errorf("%s as %s: %s[%d].name = %#v, want %q", prefix, login, jobs.field, i, value["name"], want)
					}
					value["name"] = "<reader-specific job name>"
				}
			}
			freshness, ok := answer["freshness"].(map[string]any)
			if !ok || freshness["last_error"] != "  unchanged  diagnostic  " {
				t.Fatalf("unrelated diagnostic changed: %#v", answer["freshness"])
			}
			for _, card := range []struct {
				key, shown, complete string
				minutes              float64
			}{
				{"production_apply", "release " + visible + " gate", settings.ProductionJobNames[0], 10},
				{"staging_e2e", "e2e run", *settings.StagingE2EJobName, 20},
				{"staging_apply", "  unchanged  staging  ", *settings.StagingApplyJobName, 30},
			} {
				value, ok := answer[card.key].(map[string]any)
				if !ok {
					t.Fatalf("pipeline dropped configured card %s: %#v", card.key, answer)
				}
				assertDeliveryPrivacyKeys(t, value, "job", "days", "total")
				want := card.shown
				if login == accessOwner {
					want = card.complete
				}
				if value["job"] != want {
					t.Errorf("%s as %s: %s.job = %#v, want %q", prefix, login, card.key, value["job"], want)
				}
				total, ok := value["total"].(map[string]any)
				if !ok || total["n"] != float64(1) || total["success"] != float64(1) || total["median_minutes"] != card.minutes {
					t.Errorf("%s as %s lost the unredacted job's timing for %s: %#v", prefix, login, card.key, value["total"])
				}
				value["job"] = "<reader-specific job name>"
			}
			if login != accessOwner && strings.Contains(response.Body.String(), hidden) {
				t.Errorf("pipeline leaked hidden configured identity: %s", response.Body)
			}
			if unchanged == nil {
				unchanged = answer
			} else if !reflect.DeepEqual(answer, unchanged) {
				t.Errorf("pipeline response changed beyond the hidden job identity for %s: got %#v, want %#v", login, answer, unchanged)
			}
		}
	}
	served := directServer(f.deps)
	rawSettings, err := delivery.GetSettings(t.Context(), f.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	population, err := served.readPipelinePopulation(t.Context(), rawSettings, at)
	if err != nil {
		t.Fatal(err)
	}
	raw := deliveryPipelineCompute(rawSettings, population, at, at)
	rawBytes, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	populationBytes, err := json.Marshal(population.checks.Jobs)
	if err != nil {
		t.Fatal(err)
	}
	for _, allowed := range []bool{false, true, false} {
		projected, err := served.projectDeliveryPipeline(deliveryPrivacyViewerContext(t, allowed, "CARDOPEN", "CARDHIDE"), raw)
		if err != nil {
			t.Fatal(err)
		}
		want := "release " + visible + " gate"
		if allowed {
			want = settings.ProductionJobNames[0]
		}
		if projected.ProductionApply.Job != want || len(projected.PRChecks.FailingJobs) != 3 ||
			projected.PRChecks.FailingJobs[1].Results != 50 {
			t.Errorf("reused pipeline answer allowed=%t changed matching/groups: %+v", allowed, projected)
		}
		after, err := json.Marshal(raw)
		if err != nil || string(after) != string(rawBytes) {
			t.Fatalf("pipeline projection mutated its shared answer: %s (%v), want %s", after, err, rawBytes)
		}
		after, err = json.Marshal(population.checks.Jobs)
		if err != nil || string(after) != string(populationBytes) {
			t.Fatalf("pipeline projection mutated raw job groups: %s (%v), want %s", after, err, populationBytes)
		}
	}
	after, err := delivery.GetSettings(t.Context(), f.database.Pool)
	if err != nil || !slices.Equal(after.ProductionJobNames, settings.ProductionJobNames) ||
		after.StagingE2EJobName == nil || *after.StagingE2EJobName != *settings.StagingE2EJobName ||
		after.StagingApplyJobName == nil || *after.StagingApplyJobName != *settings.StagingApplyJobName {
		t.Fatalf("pipeline projection changed stored card configuration: %+v (%v)", after, err)
	}
	seedRelationshipHead(t, f.database, settings.DeployRepo, 45, "visible-check-head", visible)
	seedRelationshipHead(t, f.database, settings.DeployRepo, 46, "hidden-check-head", hidden)
	seedExec(t, f.database, "attribute the newest check runs", `
		update delivery_runs set pr_number = case run_id when 1000 then 46 else 45 end
		where repo = $1 and run_id in (1000, 1001)`, settings.DeployRepo)
	wantStatus(t, "list limited pipeline reader on the visible project", f.send(t, http.MethodPut,
		"/api/v2/projects/CARDOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, login := range []string{accessFull, accessRestricted, accessOwner, accessFull} {
			response := f.send(t, http.MethodGet, prefix+"/delivery/pipeline?at=2026-10-02T12:00:00Z", nil, login)
			wantStatus(t, "pipeline attributed check runs as "+login, response, http.StatusOK)
			answer := decodeBody[deliveryPipelineResponse](t, response)
			wantCount, wantURL := 49, "https://github.com/acme/widgets/actions/runs/1001"
			if login == accessOwner {
				wantCount, wantURL = 50, "https://github.com/acme/widgets/actions/runs/1000"
			}
			if answer.PRChecks.Run.Total.N != wantCount || answer.PRChecks.Run.Total.Failure != wantCount ||
				len(answer.PRChecks.FailingJobs) != 3 {
				t.Fatalf("pipeline attributed population as %s = %+v, want %d failures in three raw job groups", login, answer.PRChecks, wantCount)
			}
			for _, job := range answer.PRChecks.FailingJobs {
				if job.Results != wantCount || job.Failures != wantCount || job.LastRunURL != wantURL {
					t.Errorf("pipeline attributed failing job as %s = %+v, want %d results/failures at %s", login, job, wantCount, wantURL)
				}
			}
			if answer.ProductionApply.Total.N != 1 {
				t.Errorf("filtering an attributed PR-check run changed repository-only deploy timing: %+v", answer.ProductionApply)
			}
		}
	}
	unprojected, err := served.readPipelinePopulation(t.Context(), rawSettings, at)
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(unprojected.checks)
	if err != nil {
		t.Fatal(err)
	}
	for _, allowed := range []bool{false, true, false} {
		projected, err := served.projectDeliveryCheckRuns(deliveryPrivacyViewerContext(t, allowed, "CARDOPEN", "CARDHIDE"),
			settings.DeployRepo, unprojected.checks)
		if err != nil {
			t.Fatal(err)
		}
		wantCount := 49
		if allowed {
			wantCount = 50
		}
		if len(projected.Runs) != wantCount || len(projected.Jobs) != wantCount {
			t.Errorf("caller-local attributed check population allowed=%t has %d runs and %d job groups, want %d",
				allowed, len(projected.Runs), len(projected.Jobs), wantCount)
		}
		after, err := json.Marshal(unprojected.checks)
		if err != nil || string(after) != string(before) {
			t.Fatalf("attributed run filtering mutated shared rows: %s (%v), want %s", after, err, before)
		}
	}
	seedExec(t, f.database, "retarget the newest check run's pull request", `
		update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`,
		settings.DeployRepo, 46, visible)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		response := f.send(t, http.MethodGet, prefix+"/delivery/pipeline?at=2026-10-02T12:00:00Z", nil, accessFull)
		wantStatus(t, "pipeline follows current pull request attribution", response, http.StatusOK)
		answer := decodeBody[deliveryPipelineResponse](t, response)
		if answer.PRChecks.Run.Total.N != 50 {
			t.Fatalf("retargeted visible check run remained hidden: %+v", answer.PRChecks)
		}
		for _, job := range answer.PRChecks.FailingJobs {
			if job.Results != 50 || job.LastRunURL != "https://github.com/acme/widgets/actions/runs/1000" {
				t.Errorf("retargeted visible failing job = %+v, want all 50 results and the newest run's URL", job)
			}
		}
	}
}

func TestDeliveryTimelineAndMeasuresMatchProductionBeforeProjectingJobNames(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAccessFixture(t, testServerOptions{clock: clocktest.New(at)})
	visible, hidden := f.project(t, "JOBOPEN"), f.project(t, "JOBHIDE")
	f.makePrivate(t, "JOBHIDE")
	settings := pipelineSettings()
	settings.ProductionJobNames = []string{"production " + hidden + " " + visible + " apply"}
	settings.ProductionApplyStepName = new("apply " + hidden + " step")
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, settings, model.Actor{Kind: "user", ID: accessOwner}); err != nil {
		t.Fatal(err)
	}
	started := at.Add(-2 * time.Hour)
	succeededAt, failedAt := started.Add(10*time.Minute), started.Add(time.Hour)
	seedPipelineRun(t, f.database.Pool, delivery.DeliveryRun{
		RunID: 943, Kind: delivery.DeliveryRunKindDeploy, StartedAt: started, CreatedAt: &started,
		CompletedAt: &succeededAt, Conclusion: new(delivery.DeliveryRunConclusionSuccess),
		HeadBranch: new("main"), Event: new("push"),
	}, nil)
	if err := delivery.UpsertRunJobs(t.Context(), f.database.Pool, settings.DeployRepo, 943, nil, []delivery.DeliveryRunJob{
		{Repo: settings.DeployRepo, RunID: 943, Name: settings.ProductionJobNames[0], StartedAt: &started,
			CompletedAt: &succeededAt, Conclusion: new(delivery.DeliveryJobConclusionSuccess),
			ApplyStep: new(*settings.ProductionApplyStepName), ApplyStepConclusion: new(delivery.DeliveryJobConclusionSuccess)},
	}, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatal(err)
	}
	failedStarted := started.Add(30 * time.Minute)
	failedName := "unit " + hidden + " check"
	seedPipelineRun(t, f.database.Pool, delivery.DeliveryRun{
		RunID: 944, Kind: delivery.DeliveryRunKindDeploy, StartedAt: failedStarted, CreatedAt: &failedStarted,
		CompletedAt: &failedAt, Conclusion: new(delivery.DeliveryRunConclusionFailure),
		HeadBranch: new("main"), Event: new("push"),
	}, []pipelineFixtureJob{
		{name: settings.ProductionJobNames[0], conclusion: "failure", start: failedStarted, end: failedAt},
		{name: failedName, conclusion: "failure", start: failedStarted, end: failedStarted.Add(5 * time.Minute)},
		{name: "  unchanged  failure  ", conclusion: "failure", start: failedStarted.Add(time.Minute), end: failedStarted.Add(10 * time.Minute)},
	})
	window := "?from=2026-10-02T00:00:00Z&to=2026-10-03T00:00:00Z"
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		var unchangedTimeline, unchangedMeasures map[string]any
		for _, login := range []string{accessFull, accessOwner, accessFull} {
			response := f.send(t, http.MethodGet, prefix+"/delivery/timeline"+window, nil, login)
			wantStatus(t, "timeline production matching as "+login, response, http.StatusOK)
			body := decodeBody[deliveryTimelineWithMeasures](t, response)
			if len(body.Runs) != 2 || body.Runs[0].ID != 943 || body.Runs[1].ID != 944 {
				t.Fatalf("timeline lost seeded production runs: %s", response.Body)
			}
			for i, want := range []delivery.DeliveryJobConclusion{delivery.DeliveryJobConclusionSuccess, delivery.DeliveryJobConclusionFailure} {
				production := body.Runs[i].Production
				if production == nil || production.Conclusion == nil || *production.Conclusion != want {
					t.Fatalf("timeline matched projected instead of raw production name as %s: %+v", login, body.Runs[i])
				}
			}
			assertDeliveryPrivacyProductionMeasures(t, body.Measures)
			failed := body.Runs[1]
			wantNames := []string{settings.ProductionJobNames[0], failedName, "  unchanged  failure  "}
			wantRoot := failedName
			if login != accessOwner {
				wantNames[0], wantNames[1] = "production "+visible+" apply", "unit check"
				wantRoot = "unit check"
			}
			names := make([]string, len(failed.FailedJobs))
			for i, job := range failed.FailedJobs {
				names[i] = job.Name
			}
			if !slices.Equal(names, wantNames) || failed.RootFailingJob == nil || failed.RootFailingJob.Name != wantRoot {
				t.Errorf("raw failed/root job selection changed for %s: failed=%+v root=%+v, want names=%v root=%q", login, failed.FailedJobs, failed.RootFailingJob, wantNames, wantRoot)
			}
			if login != accessOwner && strings.Contains(response.Body.String(), hidden) {
				t.Errorf("timeline leaked hidden job identity: %s", response.Body)
			}
			answer := decodeBody[map[string]any](t, response)
			runs, ok := answer["runs"].([]any)
			if !ok {
				t.Fatalf("timeline dropped runs: %#v", answer)
			}
			run := runs[1].(map[string]any)
			for _, row := range run["failed_jobs"].([]any) {
				row.(map[string]any)["name"] = "<reader-specific job name>"
			}
			run["root_failing_job"].(map[string]any)["name"] = "<reader-specific job name>"
			if unchangedTimeline == nil {
				unchangedTimeline = answer
			} else if !reflect.DeepEqual(answer, unchangedTimeline) {
				t.Errorf("timeline shape, timing or metrics changed beyond projected job names as %s: got %#v, want %#v", login, answer, unchangedTimeline)
			}
			measured := f.send(t, http.MethodGet, prefix+"/delivery/measures"+window, nil, login)
			wantStatus(t, "standalone measures production matching as "+login, measured, http.StatusOK)
			assertDeliveryPrivacyProductionMeasures(t, decodeBody[deliveryMeasuresResponse](t, measured))
			measureAnswer := decodeBody[map[string]any](t, measured)
			if unchangedMeasures == nil {
				unchangedMeasures = measureAnswer
			} else if !reflect.DeepEqual(measureAnswer, unchangedMeasures) {
				t.Errorf("standalone measures changed for %s: got %#v, want %#v", login, measureAnswer, unchangedMeasures)
			}
		}
	}
	served := directServer(f.deps)
	population, err := served.readDeliveryPopulation(t.Context(), settings, at.Add(-12*time.Hour), at.Add(12*time.Hour), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	raw := deliveryTimelineCompute(settings, population, at.Add(-12*time.Hour), at.Add(12*time.Hour), at)
	rawBytes, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	jobBytes, err := json.Marshal(population.jobsByRun)
	if err != nil {
		t.Fatal(err)
	}
	for _, allowed := range []bool{false, true, false} {
		projected, err := served.projectDeliveryTimeline(deliveryPrivacyViewerContext(t, allowed, "JOBOPEN", "JOBHIDE"), raw)
		if err != nil {
			t.Fatal(err)
		}
		assertDeliveryPrivacyProductionMeasures(t, projected.Measures)
		want := "unit check"
		if allowed {
			want = failedName
		}
		if len(projected.Runs) != 2 || projected.Runs[1].RootFailingJob == nil || projected.Runs[1].RootFailingJob.Name != want {
			t.Errorf("reused timeline answer allowed=%t changed root selection: %+v", allowed, projected.Runs)
		}
		after, err := json.Marshal(raw)
		if err != nil || string(after) != string(rawBytes) {
			t.Fatalf("timeline projection mutated its shared answer: %s (%v), want %s", after, err, rawBytes)
		}
		after, err = json.Marshal(population.jobsByRun)
		if err != nil || string(after) != string(jobBytes) {
			t.Fatalf("timeline projection mutated raw production jobs: %s (%v), want %s", after, err, jobBytes)
		}
	}
}

func TestDeliveryTitleSelectionProjectsOnlyCallerLocalDisplayFields(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAccessFixture(t, testServerOptions{clock: clocktest.New(at)})
	visible, hidden := f.project(t, "QUERYOPEN"), f.project(t, "QUERYHIDE")
	f.makePrivate(t, "QUERYHIDE")
	title := "Visible " + hidden + " plain marker"
	wantStatus(t, "visible issue copied title", f.send(t, http.MethodPatch, "/api/v1/issues/"+visible,
		map[string]any{"title": title}, accessOwner), http.StatusOK)
	settings := pipelineSettings()
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, settings, model.Actor{Kind: "user", ID: accessOwner}); err != nil {
		t.Fatal(err)
	}
	merged := at.Add(-time.Hour)
	if err := delivery.UpsertPullRequest(t.Context(), f.database.Pool, delivery.DeliveryPullRequest{
		Repo: settings.DeployRepo, Number: 45, Title: title, URL: "https://github.com/acme/widgets/pull/45",
		Author: "octocat", CreatedAt: new(merged.Add(-time.Hour)), MergedAt: &merged, IssueKey: &visible,
	}); err != nil {
		t.Fatal(err)
	}
	window := "?from=2026-10-02T00:00:00Z&to=2026-10-03T00:00:00Z"
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, query := range []string{hidden, "plain", visible} {
			for _, login := range []string{accessFull, accessOwner, accessFull} {
				timeline := f.send(t, http.MethodGet, prefix+"/delivery/timeline"+window+"&q="+query, nil, login)
				wantStatus(t, "privacy-safe timeline title selection", timeline, http.StatusOK)
				body := decodeBody[deliveryTimelineWithMeasures](t, timeline)
				count := 1
				if query == hidden && login != accessOwner || query == visible {
					count = 0
				}
				if len(body.PRs) != count || body.FacetCounts["repo"][settings.DeployRepo] != count {
					t.Errorf("%s q=%s as %s selected hidden raw title: prs=%+v facets=%v, want %d", prefix, query, login, body.PRs, body.FacetCounts, count)
				}
				if count == 1 {
					want := "Visible plain marker"
					if login == accessOwner {
						want = title
					}
					if body.PRs[0].Title != want || body.PRs[0].IssueTitle == nil || *body.PRs[0].IssueTitle != want || body.IssueTitles[visible] != want {
						t.Errorf("selected display title = %+v map=%v, want %q", body.PRs[0], body.IssueTitles, want)
					}
				}
				measured := f.send(t, http.MethodGet, prefix+"/delivery/measures"+window+"&q="+query, nil, login)
				wantStatus(t, "privacy-safe standalone measures title selection", measured, http.StatusOK)
				spread := decodeBody[deliveryMeasuresResponse](t, measured).Measures.LeadTime.OpenedToMerge
				if count == 0 && spread.MedianMinutes != nil || count == 1 && (spread.MedianMinutes == nil || *spread.MedianMinutes != 60) {
					t.Errorf("%s measures q=%s as %s matched hidden raw title: %+v, want count %d", prefix, query, login, spread, count)
				}
			}
		}
	}
	served := directServer(f.deps)
	raw := deliveryPopulation{
		prs:        []delivery.DeliveryPullRequest{{Title: title, Sessions: []string{"session"}}},
		waiting:    []delivery.DeliveryPullRequest{{Title: title}},
		groups:     []delivery.SessionGroup{{Name: title, Sessions: []string{"session"}}},
		titles:     map[string]string{"session": title},
		issues:     map[string]deliveryIssue{visible: {title: title, priorityFrom: new(hidden), components: []string{"component"}}},
		jobsByRun:  map[int64][]delivery.DeliveryRunJob{1: {{Name: "production " + hidden}}},
		windowJobs: map[int64][]delivery.DeliveryRunJob{1: {{Name: "production " + hidden}}},
	}
	for _, allowed := range []bool{false, true, false} {
		projected, err := served.projectDeliverySelection(deliveryPrivacyViewerContext(t, allowed, "QUERYOPEN", "QUERYHIDE"), raw)
		if err != nil {
			t.Fatal(err)
		}
		want := "Visible plain marker"
		if allowed {
			want = title
		}
		issue := projected.issues[visible]
		if projected.prs[0].Title != want || projected.waiting[0].Title != want || projected.groups[0].Name != want ||
			projected.titles["session"] != want || issue.title != want || allowed && (issue.priorityFrom == nil || *issue.priorityFrom != hidden) ||
			!allowed && issue.priorityFrom != nil {
			t.Errorf("selection display projection allowed=%t = %+v, want %q", allowed, projected, want)
		}
		if raw.prs[0].Title != title || raw.waiting[0].Title != title || raw.groups[0].Name != title ||
			raw.titles["session"] != title || raw.issues[visible].title != title || *raw.issues[visible].priorityFrom != hidden ||
			raw.jobsByRun[1][0].Name != "production "+hidden || raw.windowJobs[1][0].Name != "production "+hidden {
			t.Fatal("display selection projection mutated the source population")
		} else if !allowed {
			projected.prs[0].Sessions[0] = "changed"
			projected.groups[0].Sessions[0] = "changed"
			projected.issues[visible].components[0] = "changed"
			if raw.prs[0].Sessions[0] != "session" || raw.groups[0].Sessions[0] != "session" || raw.issues[visible].components[0] != "component" {
				t.Fatal("caller-local display clone kept a nested mutable slice of the source population")
			}
		}
	}
}

func assertDeliveryPrivacyProductionMeasures(t *testing.T, answer deliveryMeasuresResponse) {
	t.Helper()
	success := answer.Measures.DeployRunSuccess
	if answer.Measures.DeployFrequency.SuccessfulDeploys != 1 || success.Concluded != 2 ||
		success.ReachedProduction != 1 || success.Rate == nil || *success.Rate != 0.5 {
		t.Errorf("production success/counts = %+v, frequency=%+v, want one recognized success among two concluded runs",
			success, answer.Measures.DeployFrequency)
	}
}
