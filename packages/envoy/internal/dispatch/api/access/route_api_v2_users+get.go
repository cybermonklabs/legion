package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/users", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightUntilPrivate,
		Read:  s.DeclaredRead("GET /api/v1/users"),
		Description: "Everyone who has signed in, by lowercase email, each login: the assignee picker's options. " +
			"Every authenticated caller reads it: it belongs to no project. limit 1 to 200 (default 50) and offset.",
		Handler:  (&Server{Server: s}).listUsersV2,
		Resource: "users", Kind: routing.KindCollection,
		Query:       usersV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[dispatchUser]{}},
		Refusals:    core.ListRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})
