package api

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func relationshipRouteName(route apiRoute) string {
	return route.Method + " " + route.Pattern
}

func relationshipRouteBelongsToDomain(route apiRoute) bool {
	pattern := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	for _, prefix := range []string{
		"/priorities", "/issues/{key}/steps", "/issues/{key}/step-tasks", "/issues/{key}/runs", "/issues/{key}/plans", "/projects/{key}/plans",
		"/issues/{key}/results", "/issues/{key}/checks", "/issues/{key}/coverage", "/issues/{key}/pull-request", "/ci-verification",
		"/settings/architecture-sources", "/projects/{key}/architecture-source", "/projects/{key}/architecture-syncs",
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
		"/me/inbox/mark-all", "/me/inbox/read", "/me/inbox/read-by-type", "/me/inbox/dismiss", "/me/inbox/dismiss-by-type",
		"/me/inbox/restore", "/me/marks", "/me/marks/{kind}/{id}", "/issues/{key}/claim",
		"/issues/{key}/status-change", "/issues/{key}/status-writes",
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
		if route.Method == http.MethodGet {
			if _, held := readRowDrives[relationshipRouteName(route)]; held {
				continue
			}
			if _, held := getWriteDrives[relationshipRouteName(route)]; held {
				continue
			}
			t.Errorf("mounted domain GET %s has no canonical read drive", relationshipRouteName(route))
			continue
		}
		if setup := compatibilityExtraSetup(route); setup != nil {
			cases = append(cases, relationshipSurfaceCase{route: route, step: tourStep{
				Method: route.Method, Pattern: route.Pattern, Status: route.shape().Status, Setup: setup,
			}})
			continue
		}
		found := false
		for _, step := range steps {
			direct := route.Method == step.Method && route.Pattern == versionPrefix(route.Version)+step.Pattern
			legacy := route.Version == apiV1 && !direct && compatibilityLegacyMatch(route, step)
			if !direct && !legacy {
				continue
			}
			if legacy {
				setup := step.Setup
				step.Setup = func(t *testing.T, tour *routeTour) tourRequest {
					return compatibilityLegacyRequest(t, route, setup(t, tour))
				}
			}
			switch strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2") {
			case "/projects/{key}/architecture-source/sync", "/projects/{key}/architecture-sources/sync", "/projects/{key}/architecture-sources/{owner}/{repo}/sync", "/projects/{key}/architecture-syncs":
				setup := step.Setup
				step.Setup = func(t *testing.T, tour *routeTour) tourRequest {
					sent := setup(t, tour)
					var repos []string
					if owner, repo := sent.Path["owner"], sent.Path["repo"]; owner != "" && repo != "" {
						repos = []string{owner + "/" + repo}
					} else {
						rows, err := tour.database.Pool.Query(t.Context(), `select repo from architecture_sources where project_key = $1`, sent.Path["key"])
						if err != nil {
							t.Fatal(err)
						}
						repos, err = pgx.CollectRows(rows, pgx.RowTo[string])
						if err != nil {
							t.Fatal(err)
						}
					}
					for _, repo := range repos {
						base := "/repos/" + repo
						tour.github.answer(http.MethodGet, base, compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"default_branch": "main"}))
						tour.github.answer(http.MethodGet, base+"/commits/main", func(w http.ResponseWriter, _ *http.Request) {
							w.Header().Set("Content-Type", "application/vnd.github.sha")
							if _, err := w.Write([]byte(shaOne)); err != nil {
								t.Errorf("encode the architecture source's head: %v", err)
							}
						})
						tour.github.answer(http.MethodGet, base+"/git/trees/"+shaOne+":.dispatch",
							compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"sha": shaArch, "truncated": false, "tree": []any{}}))
					}
					return sent
				}
			}
			step.Method, step.Pattern = route.Method, route.Pattern
			cases = append(cases, relationshipSurfaceCase{route: route, step: step})
			found = true
		}
		if !found {
			t.Errorf("mounted domain route %s has no canonical tour or legacy behavior case", relationshipRouteName(route))
		}
	}
	return cases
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
