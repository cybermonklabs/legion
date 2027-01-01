package main

import (
	"strings"
	"testing"
)

// A declared route with TestHook set is mounted only when the server's test hooks are on, and
// then at two paths: the one it writes and the one the package's testHookV2Pattern gives. Each
// row says the route is a test hook.
func TestHTTPTestHookRouteHasBothPathsAndSaysItIsAHook(t *testing.T) {
	w := fixtureModule(t, dispatchAPI, "", `
import ("net/http"; "strings")
type server struct{}
type routeDecl struct { Method, Pattern string; Handler func(*server, http.ResponseWriter, *http.Request); TestHook bool }
type RouteRef struct{}
func declareRoute(route routeDecl) RouteRef { return RouteRef{} }
func testHookV2Pattern(pattern string) string {
	rest := strings.TrimPrefix(pattern, "/api/v1")
	rest = strings.Replace(rest, "/_test", "", 1)
	return "/api/v2/_test" + rest
}
func (s *server) cut(http.ResponseWriter, *http.Request) {}
func (s *server) read(http.ResponseWriter, *http.Request) {}
var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/_test/block-cut", Handler: (*server).cut, TestHook: true})
var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}", Handler: (*server).read})
`)
	hows := map[string]string{}
	for _, r := range w.http(w.routes()) {
		for _, v := range r.Via {
			hows[v.Name] = v.How
		}
	}
	for _, name := range []string{"POST /api/v1/artifacts/{x}/_test/block-cut", "POST /api/v2/_test/artifacts/{x}/block-cut"} {
		if !strings.Contains(hows[name], "a test hook (TestHook: true)") {
			t.Errorf("%s is a test hook route: %q (rows: %v)", name, hows[name], hows)
		}
	}
	if how, ok := hows["GET /api/v1/artifacts/{x}"]; !ok || strings.Contains(how, "test hook") {
		t.Errorf("a route without TestHook is no test hook: %q", how)
	}
}
