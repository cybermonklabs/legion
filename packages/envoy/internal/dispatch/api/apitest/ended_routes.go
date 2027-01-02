//go:build testhooks

package apitest

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

var endedRoutes = sync.OnceValue(func() map[string]bool {
	ended := map[string]bool{}
	for _, route := range app.Build(app.Modules(), core.Deps{}).Routes {
		if route.Route.Route.HasEnded() {
			ended[route.Key()] = true
		}
	}
	return ended
})

// HasEnded reports that the route of name, such as "GET /api/v1/inbox", has ended, so that no document
// and no list of the API names it. A route that no server serves has not ended.
func HasEnded(name string) bool { return endedRoutes()[name] }
