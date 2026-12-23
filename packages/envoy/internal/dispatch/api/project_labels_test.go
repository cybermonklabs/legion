package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func TestProjectLabelRouteRequiresSignIn(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	Register(mux, t.Context(), Deps{Identity: identity.HeaderIdentity{}, AgentTokens: sharedAgentTokens(t, "agent-token")})
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/projects/CORE/labels", nil))
	wantStatus(t, "project labels without a credential", response, http.StatusUnauthorized)
}

func TestProjectLabelsDoNotReadIssueRowsOrCrossProjectSight(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	handler := fixture.rig.handler
	labelIssue := func(key, label string) {
		t.Helper()
		response := fixture.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"labels": []string{label}})
		wantStatus(t, "label "+key, response, http.StatusOK)
	}
	labelIssue(fixture.seen.issue, "seen-label")
	labelIssue(fixture.hidden.issue, "hidden-label")

	const hiddenPath = "/api/v2/projects/HIDDEN/labels"
	outside := dispatchRequest(t, handler, http.MethodGet, hiddenPath, nil, sightOutsider)
	missing := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/NOPE/labels", nil, sightOutsider)
	if outside.Code != http.StatusNotFound || outside.Code != missing.Code ||
		gateRefusalOf(outside).Code != gateRefusalOf(missing).Code {
		t.Fatalf("private labels: %d %s; nonexistent project: %d %s; want the same project-not-found answer", outside.Code, outside.Body, missing.Code, missing.Body)
	}
	read := func(path, viewer string) string {
		t.Helper()
		return wantStatus(t, path, dispatchRequest(t, handler, http.MethodGet, path, nil, viewer), http.StatusOK).Body.String()
	}
	if got := read(hiddenPath, sightControl); got != "{\"labels\":[\"hidden-label\"]}\n" {
		t.Fatalf("a member's private project labels: %s", got)
	}
	empty := seedProject(t, fixture.rig, "EMPTY", "Empty labels")
	if got := read("/api/v2/projects/"+empty.key+"/labels", sightOutsider); got != "{\"labels\":[]}\n" {
		t.Fatalf("project with no labels: %s", got)
	}
	const seenPath = "/api/v2/projects/SEEN/labels"
	before := read(seenPath, sightOutsider)
	if before != "{\"labels\":[\"seen-label\"]}\n" {
		t.Fatalf("public project labels: %s", before)
	}
	labelIssue(fixture.seenWaiting, "seen-label")
	if after := read(seenPath, sightOutsider); after != before {
		t.Fatalf("labels grew when another issue used an existing label: before %s, after %s", before, after)
	}
}
