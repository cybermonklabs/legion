package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// evalRoutes is every eval route, by its method and its pattern without a version prefix: the
// seven of the eval registry's reads and writes (route_api_v2_evals+get.go and the
// route_api_v2_projects_{key}_evals*.go row files) and the items read, each a row file of the
// INFRA-979 tree that one declaration serves at /api/v1 and at /api/v2.
var evalRoutes = []string{
	"GET /evals",
	"GET /projects/{key}/evals",
	"POST /projects/{key}/evals",
	"GET /projects/{key}/evals/{slug}",
	"GET /projects/{key}/evals/{slug}/items",
	"POST /projects/{key}/evals/{slug}/readings",
	"PUT /projects/{key}/evals/{slug}/readings/{id}",
	"DELETE /projects/{key}/evals/{slug}/readings/{id}",
}

// TestEveryEvalRouteIsOneRowOfTheINFRA979TreeAtBothVersions: each eval route is one routeRow
// marked OfINFRA979, which the server's table mounts once at /api/v1<pattern> and once at
// /api/v2<pattern>, each the mount of that row and of no route file; and no row or mounted route
// whose pattern holds /evals is outside the list, so an eval route added any other way fails here
// until it is a row of the tree and the list names it.
func TestEveryEvalRouteIsOneRowOfTheINFRA979TreeAtBothVersions(t *testing.T) {
	t.Parallel()
	served := &server{}
	rows := map[string][]routeRow{}
	for _, row := range served.routeRows() {
		name := row.Method + " " + row.Pattern
		rows[name] = append(rows[name], row)
		if strings.Contains(row.Pattern, "/evals") && !slices.Contains(evalRoutes, name) {
			t.Errorf("the row %s holds /evals and evalRoutes does not name it", name)
		}
	}
	mounts := map[string][]apiRoute{}
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		mounts[name] = append(mounts[name], route)
		unversioned := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, versionPrefix(apiV1)), versionPrefix(apiV2))
		if strings.Contains(route.Pattern, "/evals") && !slices.Contains(evalRoutes, route.Method+" "+unversioned) {
			t.Errorf("the table mounts %s, which holds /evals and evalRoutes does not name", name)
		}
	}
	for _, name := range evalRoutes {
		declared := rows[name]
		if len(declared) != 1 {
			t.Errorf("%s: %d rows declare it, want one row file", name, len(declared))
			continue
		}
		if !declared[0].OfINFRA979 {
			t.Errorf("%s: its row is not marked OfINFRA979, want a row of the INFRA-979 tree", name)
		}
		method, pattern, _ := strings.Cut(name, " ")
		for _, version := range []apiVersion{apiV1, apiV2} {
			path := method + " " + versionPrefix(version) + pattern
			mounted := mounts[path]
			if len(mounted) == 1 && mounted[0].Version == version && mounted[0].columns && mounted[0].OfINFRA979 {
				continue
			}
			shapes := make([]string, len(mounted))
			for index, route := range mounted {
				shapes[index] = fmt.Sprintf("{version %d, a row's mount %t, OfINFRA979 %t}", route.Version, route.columns, route.OfINFRA979)
			}
			t.Errorf("%s: the table mounts %v, want one mount of its OfINFRA979 row at version %d", path, shapes, version)
		}
	}
	if !t.Failed() {
		t.Logf("%d eval routes, each one OfINFRA979 row mounted at /api/v1 and /api/v2", len(evalRoutes))
	}
}
