//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

// TableRoute is the route of name in package api's own table alone, bound to no server;
// apptest.TableRoute reads the routes of every module.
func TableRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the table holds no route %s", name)
	return core.ApiRouteForTest{}
}
