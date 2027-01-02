//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
)

func everyEventStreamIsAsked(t *testing.T, routes []core.ApiRouteForTest) {
	t.Helper()
	onlyACase := testserver.OnlyACaseOf(t, &api.ServerForTest{Server: &core.Server{}}, http.MethodGet, "/asks/{id}/rewrites/stream")
	if streams := eventStreamsOf(requestkit.MountRowForTest(onlyACase)); !slices.Equal(streams, []string{"/_test/asks/{id}/rewrites/stream"}) {
		t.Errorf("an event stream that only a case serves is found as %q", streams)
	}
	asked := slices.Sorted(maps.Values(apitest.EventStreamsAsked))
	if served := eventStreamsOf(routes); !slices.Equal(served, asked) {
		t.Errorf("the routes declare the event streams %q, and TestAnEventStreamEndsOnceItsCallersSignInDoes has rows for %q", served, asked)
	}
}

func eventStreamsOf(routes []core.ApiRouteForTest) []string {
	declared := map[string]bool{}
	for _, route := range core.RoutesAndEntries(routes) {
		if route.Kind == core.KindStreamForTest || slices.Contains(core.ApiRouteShapeForTest(route).OpaqueContentTypes, "text/event-stream") {
			declared[strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")] = true
		}
	}
	return slices.Sorted(maps.Keys(declared))
}
