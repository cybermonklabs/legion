//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/routedrives"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/identity"
)

func TestProjectLabelRouteRequiresSignIn(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	api.Register(mux, t.Context(), core.Deps{Identity: identity.HeaderIdentity{}, AgentTokens: apitest.SharedAgentTokens(t, "agent-token")})
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/projects/CORE/labels", nil))
	apitest.WantStatus(t, "project labels without a credential", response, http.StatusUnauthorized)
}

func TestProjectLabelsDoNotReadIssueRowsOrCrossProjectSight(t *testing.T) {
	t.Parallel()
	fixture := routedrives.NewSightFixture(t)
	handler := fixture.Rig.Handler
	labelIssue := func(key, label string) {
		t.Helper()
		response := fixture.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"labels": []string{label}})
		apitest.WantStatus(t, "label "+key, response, http.StatusOK)
	}
	labelIssue(fixture.Seen.Issue, "seen-label")
	labelIssue(fixture.Hidden.Issue, "hidden-label")

	const hiddenPath = "/api/v2/projects/HIDDEN/labels"
	outside := apitest.DispatchRequest(t, handler, http.MethodGet, hiddenPath, nil, apitest.SightOutsider)
	missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/NOPE/labels", nil, apitest.SightOutsider)
	if outside.Code != http.StatusNotFound || outside.Code != missing.Code ||
		apitest.GateRefusalOf(outside).Code != apitest.GateRefusalOf(missing).Code {
		t.Fatalf("private labels: %d %s; nonexistent project: %d %s; want the same project-not-found answer", outside.Code, outside.Body, missing.Code, missing.Body)
	}
	read := func(path, viewer string) string {
		t.Helper()
		return apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, viewer), http.StatusOK).Body.String()
	}
	if got := read(hiddenPath, apitest.SightControl); got != "{\"labels\":[\"hidden-label\"]}\n" {
		t.Fatalf("a member's private project labels: %s", got)
	}
	empty := testserver.SeedProject(t, fixture.Rig, "EMPTY", "Empty labels")
	if got := read("/api/v2/projects/"+empty.Key+"/labels", apitest.SightOutsider); got != "{\"labels\":[]}\n" {
		t.Fatalf("project with no labels: %s", got)
	}
	const seenPath = "/api/v2/projects/SEEN/labels"
	before := read(seenPath, apitest.SightOutsider)
	if before != "{\"labels\":[\"seen-label\"]}\n" {
		t.Fatalf("public project labels: %s", before)
	}
	labelIssue(fixture.SeenWaiting, "seen-label")
	if after := read(seenPath, apitest.SightOutsider); after != before {
		t.Fatalf("labels grew when another issue used an existing label: before %s, after %s", before, after)
	}
}

func TestProjectLabelsKeepTheIssueListSpellingOrder(t *testing.T) {
	t.Parallel()
	fixture := routedrives.NewSightFixture(t)
	for _, row := range []struct {
		key, status string
		labels      []string
	}{
		{fixture.Seen.Issue, "todo", []string{"frontend", "\u00e9"}},
		{fixture.SeenWaiting, "done", []string{"Frontend", "e\u0301"}},
	} {
		response := fixture.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+row.key,
			map[string]any{"labels": row.labels, "status": row.status})
		apitest.WantStatus(t, "set spelling on "+row.key, response, http.StatusOK)
	}
	handler := fixture.Rig.Handler
	old := apitest.WantStatus(t, "issue list control", apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/issues?project=SEEN", nil, apitest.SightOutsider), http.StatusOK)
	issues := apitest.DecodeBody[[]struct{ Labels []string }](t, old)
	if len(issues) != 2 || len(issues[0].Labels) != 2 ||
		issues[0].Labels[0] != "frontend" || issues[0].Labels[1] != "\u00e9" {
		t.Fatalf("issue list does not give lowercase and composed accents first: %v", issues)
	}
	response := apitest.WantStatus(t, "project labels", apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v2/projects/SEEN/labels", nil, apitest.SightOutsider), http.StatusOK)
	if got := response.Body.String(); got != "{\"labels\":[\"frontend\",\"\u00e9\",\"Frontend\",\"e\u0301\"]}\n" {
		t.Fatalf("project labels changed the first occurrence order: %s", got)
	}
}
