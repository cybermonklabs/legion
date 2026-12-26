package api

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func relationshipRouteName(route apiRoute) string {
	return route.Method + " " + route.Pattern
}

func relationshipRouteBelongsToDomain(route apiRoute) bool {
	pattern := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	for _, prefix := range []string{
		"/priorities", "/issues/{key}/steps", "/issues/{key}/step-tasks", "/issues/{key}/plans", "/projects/{key}/plans",
		"/issues/{key}/results", "/issues/{key}/coverage", "/issues/{key}/pull-request", "/ci-verification",
		"/settings/architecture-sources", "/projects/{key}/architecture-source",
		"/workflow-changes", "/issues/{key}/constraints", "/issues/{key}/lenses", "/lenses", "/issues/{key}/nodes/",
		"/issues/{key}/risks", "/issues/{key}/proposed", "/references", "/reference-reads", "/reference-targets",
		"/block-links", "/issues/{key}/references", "/artifacts/{id}/references", "/people/{login}/nodes", "/nodes",
		"/delivery", "/projects/{key}/delivery", "/projects/{key}/pipeline", "/settings/delivery", "/deploys",
		"/deploy-runs", "/merge-window", "/merge-bot", "/github/app-installation", "/repositories/", "/session-groups",
		"/covered-repositories", "/access/projects/{key}/repositories",
	} {
		if strings.HasPrefix(pattern, prefix) {
			return true
		}
	}
	return slices.Contains([]string{
		"/events/pages", "/inbox", "/me/inbox", "/asks", "/asks/open", "/issues/{key}", "/issues",
		"/issues/{key}/asks", "/issues/{key}/events", "/issues/{key}/map", "/projects/{key}/issues",
		"/projects/{key}/architecture", "/me/replies", "/me/threads", "/projects/{key}/legion/board",
		"/me/inbox/mark-all", "/me/inbox/dismiss", "/me/inbox/restore", "/issues/{key}/claim", "/issues/{key}/status",
	}, pattern)
}

func relationshipDomainRoutes(t *testing.T, served *server) []apiRoute {
	t.Helper()
	var routes []apiRoute
	seen := map[string]bool{}
	for _, route := range served.routes() {
		if !relationshipRouteBelongsToDomain(route) {
			continue
		}
		name := relationshipRouteName(route)
		if seen[name] {
			t.Fatalf("mounted domain route %s is registered twice", name)
		}
		seen[name] = true
		routes = append(routes, route)
	}
	if len(routes) == 0 {
		t.Fatal("the mounted table contains no relationship route")
	}
	slices.SortFunc(routes, func(a, b apiRoute) int {
		return strings.Compare(relationshipRouteName(a), relationshipRouteName(b))
	})
	return routes
}

type relationshipSurfaceCase struct {
	route apiRoute
	step  tourStep
}

func relationshipSurfaceCases(t *testing.T, served *server) []relationshipSurfaceCase {
	t.Helper()
	steps := tourSteps()
	var cases []relationshipSurfaceCase
	for _, route := range relationshipDomainRoutes(t, served) {
		found := false
		for _, step := range steps {
			if route.Version != apiV2 || route.Method != step.Method || route.Pattern != "/api/v2"+step.Pattern {
				continue
			}
			cases = append(cases, relationshipSurfaceCase{route: route, step: step})
			found = true
		}
		if found {
			continue
		}
		if route.Version == apiV1 && route.Method == http.MethodGet {
			if _, held := readRowDrives[relationshipRouteName(route)]; held {
				continue
			}
			if _, held := getWriteDrives[relationshipRouteName(route)]; held {
				continue
			}
		}
		for _, step := range relationshipLegacySteps() {
			if step.Method == route.Method && step.Pattern == route.Pattern {
				cases = append(cases, relationshipSurfaceCase{route: route, step: step})
				found = true
			}
		}
		if !found {
			t.Errorf("mounted domain route %s has no canonical tour or legacy behavior case", relationshipRouteName(route))
		}
	}
	return cases
}

func relationshipLegacySteps() []tourStep {
	onIssue := func(body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, Body: body, As: tourPerson("alice")}
		}
	}
	onNode := func(body any, proposed bool) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses",
				map[string]any{"on": "dispatch://" + issue.Key + "/spec", "kind": "pre-mortem"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("seed the legacy lens: %d %s", created.Code, created.Body.String())
			}
			lens := decodeBody[lensInvoked](t, created)
			request := tourRequest{Path: map[string]string{"key": issue.Key, "id": strings.TrimPrefix(lens.Address, "dispatch://")}, Body: body, As: tourPerson("alice")}
			if proposed {
				state := "/api/v1/issues/" + issue.Key + "/nodes/" + url.PathEscape(request.Path["id"]) + "/state"
				if response := dispatchRequest(t, tour.handler, http.MethodPost, state, map[string]any{"state": "proposed"}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("propose the legacy lens: %d %s", response.Code, response.Body.String())
				}
			}
			return request
		}
	}
	steps := []tourStep{
		{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/constraints", Status: http.StatusCreated,
			Setup: onIssue(map[string]any{"standard": "Surface standard", "reference": "Surface reference"})},
		{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/findings", Status: http.StatusCreated,
			Setup: onNode(map[string]any{"text": "Surface finding"}, false)},
		{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/state", Status: http.StatusOK,
			Setup: onNode(map[string]any{"state": "proposed"}, false)},
		{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/settle", Status: http.StatusOK,
			Setup: onNode(map[string]any{}, true)},
		{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/pointers", Status: http.StatusOK,
			Setup: onNode(map[string]any{"kind": "has_kind", "action": "append", "to": "pre-mortem"}, false)},
		{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/risks", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := onNode(nil, false)(t, tour)
				request.Body = map[string]any{"lens": "dispatch://" + request.Path["id"], "heading": "Surface risk", "early_warning": "A sign", "prevention": "A guard"}
				delete(request.Path, "id")
				return request
			}},
		{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/lenses", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := onIssue(nil)(t, tour)
				request.Body = map[string]any{"on": "dispatch://" + request.Path["key"] + "/spec", "kind": "botec"}
				return request
			}},
	}
	for _, entry := range []struct {
		method, legacy, current string
	}{
		{http.MethodPost, "/api/v1/priorities", "/priorities"},
		{http.MethodPatch, "/api/v1/priorities/{id}", "/priorities/{id}"},
		{http.MethodDelete, "/api/v1/priorities/{id}", "/priorities/{id}"},
		{http.MethodPost, "/api/v1/deploys", "/deploys"},
		{http.MethodPut, "/api/v1/settings/delivery", "/settings/delivery"},
		{http.MethodPost, "/api/v1/delivery/session-groups", "/session-groups"},
		{http.MethodPatch, "/api/v1/delivery/session-groups/{id}", "/session-groups/{id}"},
		{http.MethodDelete, "/api/v1/delivery/session-groups/{id}", "/session-groups/{id}"},
		{http.MethodPut, "/api/v1/issues/{key}/steps/{id}", "/issues/{key}/steps/{id}"},
		{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/rating", "/issues/{key}/steps/{id}/rating"},
		{http.MethodPut, "/api/v1/issues/{key}/steps/{id}/experiment", "/issues/{key}/steps/{id}/experiment"},
		{http.MethodPut, "/api/v1/issues/{key}/plans/{id}", "/issues/{key}/plans/{id}"},
	} {
		for _, step := range tourSteps() {
			if step.Method != entry.method || step.Pattern != entry.current {
				continue
			}
			step.Pattern = entry.legacy
			steps = append(steps, step)
		}
	}
	return steps
}

func relationshipCloneRequest(request tourRequest) tourRequest {
	request.Path = maps.Clone(request.Path)
	request.Header = request.Header.Clone()
	query := url.Values{}
	for key, values := range request.Query {
		query[key] = slices.Clone(values)
	}
	request.Query = query
	return request
}
