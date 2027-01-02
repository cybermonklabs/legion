package requestkit

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type RouteIndexV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type RouteIndexV2 struct {
	Docs                              string `json:"docs"`
	core.Page[core.RouteIndexV2Entry] `dispatch:"private"`
}

func RouteIndexV2Entries(routes []core.ApiRoute) []core.RouteIndexV2Entry {
	entries := make([]core.RouteIndexV2Entry, len(routes))
	for index, route := range routes {
		entries[index] = core.RouteIndexV2Entry{
			Method:       route.Method,
			Path:         route.Pattern,
			Auth:         CallerRuleAuth(route.Caller),
			Scopes:       append([]string{}, CallerRuleScopes(route.Caller)...),
			Description:  route.Description,
			Resource:     route.Resource,
			Kind:         string(route.Kind),
			Key:          route.Key,
			Query:        core.RouteIndexQueryOf(route),
			TimeFields:   append([]string{}, route.TimeFields...),
			Position:     core.RouteIndexPositionOf(route),
			List:         core.RouteIndexListOf(route),
			CrossProject: route.CrossProject,
		}
	}
	slices.SortFunc(entries, func(left, right core.RouteIndexV2Entry) int {
		return cmp.Or(strings.Compare(left.Path, right.Path), strings.Compare(left.Method, right.Method))
	})
	return entries
}

const RouteIndexV2Docs = "skill://using-dispatch"

func RouteIndexV2Body(entries []core.RouteIndexV2Entry, query core.PageQuery) RouteIndexV2 {
	return RouteIndexV2{Docs: RouteIndexV2Docs, Page: core.PageOf(entries, query)}
}

func (s *Server) GetRouteIndexV2(w http.ResponseWriter, r *http.Request) {
	routing.WriteJSON(w, http.StatusOK, RouteIndexV2Body(s.RouteIndexV2, core.V2Query[RouteIndexV2Query](r).PageQuery))
}
