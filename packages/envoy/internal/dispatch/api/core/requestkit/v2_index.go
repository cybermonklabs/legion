package requestkit

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func RouteIndexV2Entries(routes []core.ApiRoute) []routing.RouteIndexV2Entry {
	entries := make([]routing.RouteIndexV2Entry, len(routes))
	for index, route := range routes {
		entries[index] = routing.RouteIndexV2Entry{
			Method:       route.Method,
			Path:         route.Pattern,
			Auth:         route.AuthForAPI(),
			Scopes:       route.ScopesForAPI(),
			Description:  route.Description,
			Resource:     route.Resource,
			Kind:         string(route.Kind),
			Key:          route.Key,
			TimeFields:   append([]string{}, route.TimeFields...),
			Position:     core.RouteIndexPositionOf(route),
			List:         core.RouteIndexListOf(route),
			CrossProject: route.CrossProject,
		}
	}
	slices.SortFunc(entries, func(left, right routing.RouteIndexV2Entry) int {
		return cmp.Or(strings.Compare(left.Path, right.Path), strings.Compare(left.Method, right.Method))
	})
	return entries
}
