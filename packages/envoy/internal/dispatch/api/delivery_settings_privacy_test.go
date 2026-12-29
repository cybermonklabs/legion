package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

func decodeDeliveryPrivacyBody[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var body T
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode delivery answer: %v, body=%s", err, raw)
	}
	return body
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
	var pr41Updated time.Time
	if err := f.database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo = $1 and number = 41`, settings.DeployRepo).Scan(&pr41Updated); err != nil {
		t.Fatal(err)
	}
	if err := delivery.StoreAttributionInputs(t.Context(), f.database.Pool, settings.DeployRepo, 41, pr41Updated, delivery.AttributionInputs{
		TitleOnlyKeys: []string{}, TitleKeys: []string{}, CitedIssues: []string{}, BranchKeys: []string{},
		CommitKeys: []string{}, BodyTrailerKeys: []string{}, CommitTrailerKeys: []string{}, HeadRepo: new(settings.DeployRepo),
	}, nil); err != nil {
		t.Fatal(err)
	}
	started := merged.Add(time.Hour)
	seedPipelineRun(t, f.database.Pool, delivery.DeliveryRun{
		RunID: 941, Kind: delivery.DeliveryRunKindDeploy, StartedAt: started, CreatedAt: &started,
		CompletedAt: new(started.Add(10 * time.Minute)), Conclusion: new(delivery.DeliveryRunConclusionSuccess),
		HeadBranch: new("main"), Event: new("push"),
	}, []pipelineFixtureJob{{name: settings.ProductionJobNames[0], conclusion: "success", start: started, end: started.Add(10 * time.Minute)}})
	type probe struct {
		name, target, kind string
		view               DeliveryLiveView
	}
	probes := []probe{
		{name: "/api/v1/settings/delivery", target: "/api/v1/settings/delivery", kind: "settings"},
		{name: "/api/v2/settings/delivery", target: "/api/v2/settings/delivery", kind: "settings"},
		{name: "live timeline", kind: deliveryLiveTimeline, view: timelineRange(at.Add(-36*time.Hour), at.Add(12*time.Hour), "")},
		{name: "live measures", kind: deliveryLiveMeasures, view: measuresRange(at.Add(-36*time.Hour), at.Add(12*time.Hour), "")},
		{name: "live pipeline", kind: deliveryLivePipeline, view: livePipelineView(&at)},
	}
	mounted := map[string]bool{}
	for _, route := range (&server{deps: f.deps}).routes() {
		if route.Method != http.MethodGet || !slices.Contains(route.OwnerRules, delivery.OwnerReadsDeliverySettings) {
			continue
		}
		if !slices.ContainsFunc(probes, func(p probe) bool { return p.target == route.Pattern }) {
			t.Fatalf("settings reader has no behavior probe: %s %s", route.Method, route.Pattern)
		}
		mounted[route.Pattern] = true
	}
	for _, target := range []string{"/api/v1/settings/delivery", "/api/v2/settings/delivery"} {
		if !mounted[target] {
			t.Errorf("settings reader is not mounted: %s", target)
		}
	}
	for _, p := range probes {
		t.Run(p.name, func(t *testing.T) {
			var unchanged map[string]any
			for _, login := range []string{accessFull, accessOwner, accessFull, accessRestricted, accessOwner, accessRestricted} {
				var raw json.RawMessage
				if p.kind == "settings" {
					response := f.send(t, http.MethodGet, p.target, nil, login)
					if login == accessRestricted {
						if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "RESTRICTED_MEMBER" {
							t.Fatalf("%s as limited member = %d %s, want 403 RESTRICTED_MEMBER", p.target, response.Code, response.Body.String())
						}
						continue
					}
					wantStatus(t, "mounted settings reader as "+login, response, http.StatusOK)
					raw = response.Body.Bytes()
				} else if login == accessRestricted {
					assertRelationshipDeliveryViewRefusal(t, f.handler, p.view, login)
					continue
				} else {
					raw = readRelationshipDeliveryView(t, f.handler, p.view, login)
				}
				answer := decodeDeliveryPrivacyBody[map[string]any](t, raw)
				want := wantRedacted
				if login == accessOwner {
					want = wantError
				} else if strings.Contains(string(raw), hidden) {
					t.Errorf("hidden issue identity entered %s as %s: %s", p.name, login, raw)
				}
				switch p.kind {
				case "settings":
					assertDeliveryPrivacyKeys(t, answer, "deploy_repo", "deploy_workflow_path", "production_job_names", "production_apply_step_name", "pr_checks_workflow_path", "population_authors", "excluded_repos", "staging_e2e_job_name", "staging_apply_job_name", "pr_checks_rollup_job_name", "last_event_at", "last_reconcile_at", "last_error", "updated_by", "updated_at")
					shown := stored
					if login != accessOwner {
						shown.LastEventAt, shown.LastError = nil, new(scopedDeliveryFreshnessError)
					}
					assertDeliveryPrivacySettings(t, decodeDeliveryPrivacyBody[delivery.DeliverySettings](t, raw), shown)
					answer["last_event_at"], answer["last_error"] = "<reader-specific time>", "<reader-specific error>"
				case deliveryLiveTimeline:
					body := decodeDeliveryPrivacyBody[deliveryTimelineWithMeasures](t, raw)
					if len(body.PRs) != 1 || body.PRs[0].ID != "acme/widgets#41" || len(body.Runs) != 1 || body.Runs[0].ID != 941 {
						t.Fatalf("timeline lost seeded public content: %s", raw)
					}
					assertDeliveryPrivacyFreshness(t, answer["freshness"], want, stored)
					embedded, ok := answer["measures"].(map[string]any)
					if !ok {
						t.Fatalf("timeline dropped its embedded measures response: %#v", answer)
					}
					assertDeliveryPrivacyFreshness(t, embedded["freshness"], want, stored)
				case deliveryLiveMeasures:
					assertDeliveryPrivacyFreshness(t, answer["freshness"], want, stored)
				case deliveryLivePipeline:
					body := decodeDeliveryPrivacyBody[deliveryPipelineResponse](t, raw)
					if body.ProductionApply.Job != "widgets-release / widgets-release" || len(body.Days) != 7 {
						t.Fatalf("pipeline lost configured public semantics: %s", raw)
					}
					assertDeliveryPrivacyFreshness(t, answer["freshness"], want, stored)
				}
				if unchanged == nil {
					unchanged = answer
				} else if !reflect.DeepEqual(answer, unchanged) {
					t.Errorf("reader %s changed the response beyond the delivery freshness: got %#v, want %#v", login, answer, unchanged)
				}
			}
			if p.kind == "settings" {
				anonymous := dispatchRequest(t, f.handler, http.MethodGet, p.target, nil, "")
				wantStatus(t, "anonymous settings consumer", anonymous, http.StatusUnauthorized)
			}
		})
	}
	liveServer := httptest.NewServer(f.handler)
	testcleanup.Add(t, liveServer.Close)
	rig := &liveSocketRig{url: "ws" + strings.TrimPrefix(liveServer.URL, "http") + "/ws/live"}
	if status := rig.refusedBuild(t, "dev", nil); status != http.StatusUnauthorized {
		t.Errorf("anonymous live delivery upgrade = %d, want 401", status)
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

func TestDeliverySettingsProtectTheWriterAndTheErrorAloneWithoutMutatingSharedValues(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	visible, hidden := f.project(t, "CONFIGOPEN"), f.project(t, "CONFIGHIDE")
	f.makePrivate(t, "CONFIGHIDE")
	wantStatus(t, "list limited settings reader on the visible project", f.send(t, http.MethodPut,
		"/api/v2/projects/CONFIGOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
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
	want.LastError = new(scopedDeliveryFreshnessError)
	want.UpdatedBy.Origin.Cwd = "/workspace/"
	want.UpdatedBy.Origin.SessionTitle = "work safely"
	want.UpdatedBy.Act.Session = "delegated-"
	want.UpdatedBy.Act.TokenName = "token name"
	expectedHiddenOrigin := &model.ActorOrigin{}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, login := range []string{accessFull, accessOwner, accessFull, accessRestricted, accessOwner, accessRestricted} {
			response := f.send(t, http.MethodGet, prefix+"/settings/delivery", nil, login)
			if login == accessRestricted {
				if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "RESTRICTED_MEMBER" {
					t.Fatalf("%s/settings/delivery as limited member = %d %s, want 403 RESTRICTED_MEMBER", prefix, response.Code, response.Body.String())
				}
				continue
			}
			wantStatus(t, "settings with copied config and actor text", response, http.StatusOK)
			expected := want
			expected.UpdatedBy.Origin = expectedHiddenOrigin
			if login == accessOwner {
				expected = stored
			}
			answered := decodeBody[delivery.DeliverySettings](t, response)
			if login != accessOwner && (answered.UpdatedBy.ID != actor.ID ||
				!reflect.DeepEqual(answered.UpdatedBy.Owner, actor.Owner) ||
				!reflect.DeepEqual(answered.UpdatedBy.Origin, expectedHiddenOrigin)) {
				t.Errorf("the outsider reads writer %+v, want id %q, owner %v and origin %+v",
					answered.UpdatedBy, actor.ID, actor.Owner, expectedHiddenOrigin)
			}
			assertDeliveryPrivacySettings(t, answered, expected)
		}
	}
	served := directServer(f.deps)
	for _, allowed := range []bool{false, true, false} {
		login, expected := accessFull, want
		if allowed {
			login, expected = accessOwner, stored
		}
		viewer, err := served.viewerAt(t.Context(), model.BrowserActor(login))
		if err != nil {
			t.Fatal(err)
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

func TestAnOutsiderSavesTheDeliverySettingsAsTheyRead(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	github := deliverySettingsGitHub()
	f := newAccessFixture(t, architectureAppOptions(t, github))
	hidden := f.project(t, "PUTHIDE")
	f.project(t, "PUTOPEN")
	f.makePrivate(t, "PUTHIDE")
	wantStatus(t, "list limited reader on visible project", f.send(t, http.MethodPut,
		"/api/v2/projects/PUTOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	// The route stores a repository's name in lower case, so only that spelling can come back as it was typed.
	repo, workflow := strings.ToLower("acme/widgets-"+hidden), ".github/workflows/"+hidden+".yml"
	github.installations[repo] = "read"
	github.workflows[workflow] = workflow
	names := map[string]any{
		"deploy_repo":                repo,
		"deploy_workflow_path":       workflow,
		"production_job_names":       []any{"release " + hidden + " gate"},
		"production_apply_step_name": "apply " + hidden + " step",
		"pr_checks_workflow_path":    ".github/workflows/pr-checks.yml",
		"population_authors":         []any{"author-" + hidden, "octocat"},
		"excluded_repos":             []any{"acme/" + hidden, "acme/unrelated"},
		"staging_e2e_job_name":       "e2e " + hidden + " run",
		"staging_apply_job_name":     nil,
		"pr_checks_rollup_job_name":  "checks " + hidden,
	}
	form := func(answer *httptest.ResponseRecorder) map[string]any {
		fields := decodeBody[map[string]any](t, answer)
		for name := range fields {
			if _, typed := names[name]; !typed {
				delete(fields, name)
			}
		}
		return fields
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		route := prefix + "/settings/delivery"
		limited := f.send(t, http.MethodPut, route, names, accessRestricted)
		if limited.Code != http.StatusForbidden || gateRefusalOf(limited).Code != "RESTRICTED_MEMBER" {
			t.Fatalf("PUT %s as limited member = %d %s, want 403 RESTRICTED_MEMBER", route, limited.Code, limited.Body.String())
		}
		wantStatus(t, "PUT "+route+" as authorized owner", f.send(t, http.MethodPut, route, names, accessOwner), http.StatusOK)
		read := f.send(t, http.MethodGet, route, nil, accessFull)
		wantStatus(t, "GET "+route+" as full outsider", read, http.StatusOK)
		saved := f.send(t, http.MethodPut, route, form(read), accessFull)
		wantStatus(t, "PUT "+route+" as full outsider", saved, http.StatusOK)
		if got := form(saved); !reflect.DeepEqual(got, names) {
			t.Errorf("PUT %s answers the outsider %v, want %v", route, got, names)
		}
		if got := form(f.send(t, http.MethodGet, route, nil, accessOwner)); !reflect.DeepEqual(got, names) {
			t.Errorf("after the outsider saved what %s gave them, the settings hold %v, want %v", route, got, names)
		}
	}
	cut := workflow
	outsider := withHeldViewer(t.Context(), model.Viewer{Person: accessFull, Open: true, AnyPrivate: true, Sees: []string{"PUTOPEN"}})
	if err := directServer(f.deps).projectRelationshipText(outsider, f.database.Pool, &cut); err != nil {
		t.Fatal(err)
	}
	if cut == workflow {
		t.Errorf("control: the outsider's cut leaves %q whole, so a cut name would pass this test", workflow)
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
		anonymous := dispatchRequest(t, f.handler, http.MethodGet, prefix+"/settings/delivery", nil, "")
		wantStatus(t, "anonymous unconfigured settings reader", anonymous, http.StatusUnauthorized)
	}
	liveServer := httptest.NewServer(f.handler)
	testcleanup.Add(t, liveServer.Close)
	rig := &liveSocketRig{url: "ws" + strings.TrimPrefix(liveServer.URL, "http") + "/ws/live", database: f.database}
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	for _, login := range []string{accessFull, accessOwner, accessFull, accessRestricted, accessOwner, accessRestricted} {
		if login == accessRestricted {
			if status := rig.refusedBuild(t, "dev", asUser(login)); status != http.StatusForbidden {
				t.Errorf("unconfigured live delivery upgrade of a limited member = %d, want 403", status)
			}
			continue
		}
		client := rig.dialBuild(t, "dev", asUser(login))
		func() {
			defer client.conn.Close()
			for _, view := range []DeliveryLiveView{
				timelineRange(at.Add(-24*time.Hour), at, ""),
				measuresRange(at.Add(-24*time.Hour), at, ""),
				livePipelineView(&at),
			} {
				client.send(t, deliverySubscribe(view.Kind, view))
				client.refusal(t, view.Kind, "DELIVERY_NOT_CONFIGURED")
			}
			for _, test := range []struct {
				name, code string
				view       DeliveryLiveView
			}{
				{name: "timeline from", code: "INVALID_QUERY", view: DeliveryLiveView{Kind: deliveryLiveTimeline, Window: &DeliveryLiveWindow{From: new("wrong"), To: new("2026-10-02T12:00:00Z")}}},
				{name: "measures to", code: "INVALID_QUERY", view: DeliveryLiveView{Kind: deliveryLiveMeasures, Window: &DeliveryLiveWindow{From: new("2026-10-01T12:00:00Z"), To: new("wrong")}}},
				{name: "pipeline at", code: "INVALID_QUERY", view: DeliveryLiveView{Kind: deliveryLivePipeline, At: new("wrong")}},
				{name: "timeline window", code: "INVALID_FRAME", view: DeliveryLiveView{Kind: deliveryLiveTimeline}},
				{name: "measures window", code: "INVALID_FRAME", view: DeliveryLiveView{Kind: deliveryLiveMeasures}},
				{name: "pipeline window", code: "INVALID_FRAME", view: DeliveryLiveView{Kind: deliveryLivePipeline, Window: &DeliveryLiveWindow{Preset: new(7)}}},
				{name: "timeline query", code: "INVALID_QUERY", view: DeliveryLiveView{Kind: deliveryLiveTimeline, Window: &DeliveryLiveWindow{Preset: new(7)}, Query: new("q=%")}},
				{name: "measures query", code: "INVALID_QUERY", view: DeliveryLiveView{Kind: deliveryLiveMeasures, Window: &DeliveryLiveWindow{Preset: new(7)}, Query: new("q=%")}},
			} {
				client.send(t, deliverySubscribe(test.name, test.view))
				client.refusal(t, test.name, test.code)
			}
		}()
	}
	if status := rig.refusedBuild(t, "dev", nil); status != http.StatusUnauthorized {
		t.Errorf("anonymous unconfigured live delivery upgrade = %d, want 401", status)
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
	// The table's owner can read it, so the refusal also shows that the settings read gave the request role back.
	if err := pgx.BeginFunc(ctx, requests.Pool, func(tx pgx.Tx) error {
		requireClosedToRequest(t, ctx, tx, "delivery_settings")
		return nil
	}); err != nil {
		t.Fatalf("read the settings table as a request: %v", err)
	}
	seedExec(t, f.database, "open the settings table", `alter table delivery_settings disable row level security`)
	seedExec(t, f.database, "grant the settings table", `grant select on delivery_settings to dispatch_app`)
	probe, _ := storetest.WithOwnRequestStatements(ctx)
	var rows int
	if err := requests.Pool.QueryRow(probe, `select count(*) from delivery_settings`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("with the settings table open a request reads %d rows (%v), want the one row that the refusal hid", rows, err)
	}
}

func TestDeliveryPipelineProjectsConfiguredJobNamesAfterComputingTheirTimings(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAccessFixture(t, testServerOptions{clock: clocktest.New(at)})
	visible, hidden := f.project(t, "CARDOPEN"), f.project(t, "CARDHIDE")
	f.makePrivate(t, "CARDHIDE")
	wantStatus(t, "list limited pipeline reader on the visible project", f.send(t, http.MethodPut,
		"/api/v2/projects/CARDOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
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
	view := livePipelineView(&at)
	var unchanged map[string]any
	for _, login := range []string{accessFull, accessOwner, accessFull, accessRestricted, accessOwner, accessRestricted} {
		if login == accessRestricted {
			assertRelationshipDeliveryViewRefusal(t, f.handler, view, login)
			continue
		}
		response := readRelationshipDeliveryView(t, f.handler, view, login)
		answer := decodeDeliveryPrivacyBody[map[string]any](t, response)
		assertDeliveryPrivacyKeys(t, answer, "days", "computed_at", "pr_checks", "staging_e2e", "staging_apply", "production_apply", "merge_to_production", "opened_to_merge", "targets", "freshness")
		body := decodeDeliveryPrivacyBody[deliveryPipelineResponse](t, response)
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
					t.Errorf("pipeline as %s: %s[%d].name = %#v, want %q", login, jobs.field, i, value["name"], want)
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
				t.Errorf("pipeline as %s: %s.job = %#v, want %q", login, card.key, value["job"], want)
			}
			total, ok := value["total"].(map[string]any)
			if !ok || total["n"] != float64(1) || total["success"] != float64(1) || total["median_minutes"] != card.minutes {
				t.Errorf("pipeline as %s lost the unredacted job's timing for %s: %#v", login, card.key, value["total"])
			}
			value["job"] = "<reader-specific job name>"
		}
		if login != accessOwner && strings.Contains(string(response), hidden) {
			t.Errorf("pipeline leaked hidden configured identity: %s", response)
		}
		if unchanged == nil {
			unchanged = answer
		} else if !reflect.DeepEqual(answer, unchanged) {
			t.Errorf("pipeline response changed beyond the hidden job identity for %s: got %#v, want %#v", login, answer, unchanged)
		}
	}
	served := directServer(f.deps)
	rawSettings, err := delivery.GetSettings(t.Context(), f.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	population, err := served.readPipelinePopulation(asServer(t.Context()), rawSettings, at)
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
	// Pull request 46 names the repository for CARDHIDE. A member outside CARDHIDE then reads the runs there only while a
	// project they see holds the repository, and pull request 45's run only once its words are read.
	seedExec(t, f.database, "let CARDOPEN hold the repository", `update projects set default_repo = $1 where key = 'CARDOPEN'`, settings.DeployRepo)
	for _, pull := range []struct {
		number      int
		head, issue string
	}{{45, "visible-check-head", visible}, {46, "hidden-check-head", hidden}} {
		if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
			Repo: settings.DeployRepo, Number: pull.number, HeadSHA: pull.head, HeadRef: "work", BaseRef: "main", State: "merged",
			IssueKey: &pull.issue, AttributionSource: "title_body", AttributionComplete: true, Title: pull.issue + ": check work",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := delivery.UpsertPullRequest(t.Context(), f.database.Pool, delivery.DeliveryPullRequest{
		Repo: settings.DeployRepo, Number: 45, Title: visible + ": check work", URL: "https://github.com/acme/widgets/pull/45",
		Author: "octocat", CreatedAt: &started, MergedAt: new(started.Add(time.Hour)), IssueKey: &visible,
		Attribution: &delivery.AttributionInputs{TitleKeys: []string{visible}, HeadRepo: &settings.DeployRepo},
	}); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "attribute the newest check runs", `
		update delivery_runs set pr_number = case run_id when 1000 then 46 else 45 end
		where repo = $1 and run_id in (1000, 1001)`, settings.DeployRepo)
	attributedAt := at.Add(time.Second)
	attributedView := livePipelineView(&attributedAt)
	for _, login := range []string{accessFull, accessRestricted, accessOwner, accessFull, accessRestricted} {
		if login == accessRestricted {
			assertRelationshipDeliveryViewRefusal(t, f.handler, attributedView, login)
			continue
		}
		response := readRelationshipDeliveryView(t, f.handler, attributedView, login)
		answer := decodeDeliveryPrivacyBody[deliveryPipelineResponse](t, response)
		wantCount, wantURL := 49, "https://github.com/acme/widgets/actions/runs/1001"
		if login == accessOwner {
			wantCount, wantURL = 50, "https://github.com/acme/widgets/actions/runs/1000"
		}
		if answer.PRChecks.Run.Total.N != wantCount || answer.PRChecks.Run.Total.Failure != wantCount ||
			len(answer.PRChecks.FailingJobs) != 3 {
			t.Fatalf("pipeline attributed population as %s counts %d runs, want %d failures in three raw job groups: %+v", login, answer.PRChecks.Run.Total.N, wantCount, answer.PRChecks)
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
	unprojected, err := served.readPipelinePopulation(asServer(t.Context()), rawSettings, at)
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(unprojected.checks)
	if err != nil {
		t.Fatal(err)
	}
	for _, allowed := range []bool{false, true, false} {
		ctx, tx, viewer, err := served.beginItemRead(deliveryPrivacyViewerContext(t, allowed, "CARDOPEN", "CARDHIDE"))
		if err != nil {
			t.Fatal(err)
		}
		projected, err := served.projectDeliveryCheckRunsOn(ctx, tx, viewer, settings.DeployRepo, unprojected.checks)
		tx.Rollback(ctx)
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
	seedExec(t, f.database, "retarget the newest check run's pull request through its own title", `
		update pull_request_heads set issue_key = $3, title = $3 || ': check work' where repo = $1 and number = $2`,
		settings.DeployRepo, 46, visible)
	f.settleClaims(t)
	retargetedAt := at.Add(2 * time.Second)
	retargetedView := livePipelineView(&retargetedAt)
	for _, login := range []string{accessFull, accessRestricted, accessOwner, accessFull, accessRestricted} {
		if login == accessRestricted {
			assertRelationshipDeliveryViewRefusal(t, f.handler, retargetedView, login)
			continue
		}
		response := readRelationshipDeliveryView(t, f.handler, retargetedView, login)
		answer := decodeDeliveryPrivacyBody[deliveryPipelineResponse](t, response)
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
	wantStatus(t, "list limited production reader on the visible project", f.send(t, http.MethodPut,
		"/api/v2/projects/JOBOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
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
	timeline := timelineRange(at.Add(-12*time.Hour), at.Add(12*time.Hour), "")
	measures := measuresRange(at.Add(-12*time.Hour), at.Add(12*time.Hour), "")
	var unchangedTimeline, unchangedMeasures map[string]any
	for _, login := range []string{accessFull, accessOwner, accessFull, accessRestricted, accessOwner, accessRestricted} {
		if login == accessRestricted {
			assertRelationshipDeliveryViewRefusal(t, f.handler, timeline, login)
			assertRelationshipDeliveryViewRefusal(t, f.handler, measures, login)
			continue
		}
		response := readRelationshipDeliveryView(t, f.handler, timeline, login)
		body := decodeDeliveryPrivacyBody[deliveryTimelineWithMeasures](t, response)
		if len(body.Runs) != 2 || body.Runs[0].ID != 943 || body.Runs[1].ID != 944 {
			t.Fatalf("timeline lost seeded production runs: %s", response)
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
		if login != accessOwner && strings.Contains(string(response), hidden) {
			t.Errorf("timeline leaked hidden job identity: %s", response)
		}
		answer := decodeDeliveryPrivacyBody[map[string]any](t, response)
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
		measured := readRelationshipDeliveryView(t, f.handler, measures, login)
		assertDeliveryPrivacyProductionMeasures(t, decodeDeliveryPrivacyBody[deliveryMeasuresResponse](t, measured))
		measureAnswer := decodeDeliveryPrivacyBody[map[string]any](t, measured)
		if unchangedMeasures == nil {
			unchangedMeasures = measureAnswer
		} else if !reflect.DeepEqual(measureAnswer, unchangedMeasures) {
			t.Errorf("standalone measures changed for %s: got %#v, want %#v", login, measureAnswer, unchangedMeasures)
		}
	}
	served := directServer(f.deps)
	population, err := served.readDeliveryPopulation(asServer(t.Context()), settings, at.Add(-12*time.Hour), at.Add(12*time.Hour), nil, true)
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

// A pull request whose own title names an issue of a private project is absent for a member outside it. A key that no
// issue has claims nothing: its pull request stays, and the key leaves the title and what a search of it finds.
func TestDeliveryTitleSelectionProjectsOnlyCallerLocalDisplayFields(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	f := newAccessFixture(t, testServerOptions{clock: clocktest.New(at)})
	visible, hidden := f.project(t, "QUERYOPEN"), f.project(t, "QUERYHIDE")
	f.makePrivate(t, "QUERYHIDE")
	wantStatus(t, "list limited title reader on the visible project", f.send(t, http.MethodPut,
		"/api/v2/projects/QUERYOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	title := "Visible " + hidden + " plain marker"
	wantStatus(t, "visible issue copied title", f.send(t, http.MethodPatch, "/api/v1/issues/"+visible,
		map[string]any{"title": title}, accessOwner), http.StatusOK)
	settings := pipelineSettings()
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, settings, model.Actor{Kind: "user", ID: accessOwner}); err != nil {
		t.Fatal(err)
	}
	const unissued = "QUERYHIDE-999"
	unclaimed := "Visible " + unissued + " plain marker"
	merged := at.Add(-time.Hour)
	for _, pull := range []struct {
		number     int
		title, key string
	}{{45, title, hidden}, {46, unclaimed, unissued}} {
		url := fmt.Sprintf("https://github.com/acme/widgets/pull/%d", pull.number)
		if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
			Repo: settings.DeployRepo, Number: pull.number, HeadSHA: fmt.Sprintf("%040d", pull.number), HeadRef: "legion/" + visible,
			BaseRef: "main", State: "merged", IssueKey: &visible, AttributionSource: "branch", AttributionComplete: true,
			Title: pull.title, URL: url, EventAt: &merged,
		}); err != nil {
			t.Fatal(err)
		}
		if err := delivery.UpsertPullRequest(t.Context(), f.database.Pool, delivery.DeliveryPullRequest{
			Repo: settings.DeployRepo, Number: pull.number, Title: pull.title, URL: url,
			Author: "octocat", CreatedAt: new(merged.Add(-time.Hour)), MergedAt: &merged, IssueKey: &visible,
			Attribution: &delivery.AttributionInputs{TitleKeys: []string{pull.key}, BranchKeys: []string{visible}, HeadRepo: &settings.DeployRepo},
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, search := range []struct {
		query         string
		member, owner map[string]string
	}{
		{query: hidden, owner: map[string]string{"acme/widgets#45": title}},
		{query: unissued, owner: map[string]string{"acme/widgets#46": unclaimed}},
		{
			query: "plain", member: map[string]string{"acme/widgets#46": "Visible plain marker"},
			owner: map[string]string{"acme/widgets#45": title, "acme/widgets#46": unclaimed},
		},
		{query: visible},
	} {
		timeline := timelineRange(at.Add(-12*time.Hour), at.Add(12*time.Hour), "q="+search.query)
		measures := measuresRange(at.Add(-12*time.Hour), at.Add(12*time.Hour), "q="+search.query)
		for _, login := range []string{accessFull, accessOwner, accessFull, accessRestricted, accessOwner, accessRestricted} {
			if login == accessRestricted {
				assertRelationshipDeliveryViewRefusal(t, f.handler, timeline, login)
				assertRelationshipDeliveryViewRefusal(t, f.handler, measures, login)
				continue
			}
			want := search.member
			if login == accessOwner {
				want = search.owner
			}
			response := readRelationshipDeliveryView(t, f.handler, timeline, login)
			body := decodeDeliveryPrivacyBody[deliveryTimelineWithMeasures](t, response)
			titles := map[string]string{}
			for _, pr := range body.PRs {
				titles[pr.ID] = pr.Title
				if pr.IssueTitle == nil || *pr.IssueTitle != title || body.IssueTitles[visible] != title {
					t.Errorf("timeline q=%s as %s gives %s the issue title %q beside %v, want the typed %q", search.query, login, pr.ID, deref(pr.IssueTitle), body.IssueTitles, title)
				}
			}
			if !maps.Equal(titles, want) || body.FacetCounts["repo"][settings.DeployRepo] != len(want) {
				t.Errorf("timeline q=%s as %s shows the titles %v with the facets %v, want %v", search.query, login, titles, body.FacetCounts, want)
			}
			measured := readRelationshipDeliveryView(t, f.handler, measures, login)
			spread := decodeDeliveryPrivacyBody[deliveryMeasuresResponse](t, measured).Measures.LeadTime.OpenedToMerge
			if len(want) == 0 && spread.MedianMinutes != nil || len(want) > 0 && (spread.MedianMinutes == nil || *spread.MedianMinutes != 60) {
				t.Errorf("measures q=%s as %s = %+v, want those of %d pull requests", search.query, login, spread, len(want))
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
			projected.titles["session"] != want || issue.title != title || allowed && (issue.priorityFrom == nil || *issue.priorityFrom != hidden) ||
			!allowed && issue.priorityFrom != nil {
			t.Errorf("selection display projection allowed=%t = %+v, want %q beside the issue's typed %q", allowed, projected, want, title)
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
