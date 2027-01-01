package requestkit

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type RouteIndexV2Query struct {
	core.PageQuery `dispatch:"private"`
	PageToken      *string `query:"page_token"`
}

// RouteIndexV2Order is the order of the index: no two routes have one path and one method.
var RouteIndexV2Order = keyset.Order{Name: "path", Fixed: true, Columns: []keyset.Column{{Type: keyset.Text}, {Type: keyset.Text}}}

func placeOfRoute(entry core.RouteIndexV2Entry) keyset.Place {
	return keyset.Place{keyset.TextValue(entry.Path), keyset.TextValue(entry.Method)}
}

type RouteIndexV2 struct {
	Docs                              string `json:"docs"`
	core.Page[core.RouteIndexV2Entry] `dispatch:"private"`
	Next                              *string `json:"next" description:"The address of the next page, to be sent as it stands, or null on the last page and with limit=0."`
}

func RouteIndexV2Entries(routes []core.ApiRoute) []core.RouteIndexV2Entry {
	entries := make([]core.RouteIndexV2Entry, len(routes))
	for index, route := range routes {
		entries[index] = core.RouteIndexV2Entry{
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
	slices.SortFunc(entries, func(left, right core.RouteIndexV2Entry) int {
		return cmp.Or(strings.Compare(left.Path, right.Path), strings.Compare(left.Method, right.Method))
	})
	return entries
}

const RouteIndexV2Docs = "skill://using-dispatch"

// WholeRouteIndexV2 is the index of every entry on one page.
func WholeRouteIndexV2(entries []core.RouteIndexV2Entry) RouteIndexV2 {
	return RouteIndexV2{Docs: RouteIndexV2Docs, Page: core.PageOf(entries, core.PageQuery{})}
}

func (s *Server) GetRouteIndexV2(w http.ResponseWriter, r *http.Request) {
	page, next := core.SortedPage(r, core.V2Query[RouteIndexV2Query](r).PageQuery, slices.Clone(s.RouteIndexV2), placeOfRoute)
	routing.WriteJSON(w, http.StatusOK, RouteIndexV2{Docs: RouteIndexV2Docs, Page: page, Next: next})
}
