//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

// TableRoute is the composed route of name, a method and a pattern, bound to no server.
func TableRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	for _, composed := range app.Build(app.Modules(), core.Deps{}).Routes {
		if composed.Key() == name {
			return composed.Route.Route
		}
	}
	t.Fatalf("the composition holds no route %s", name)
	return core.ApiRouteForTest{}
}
