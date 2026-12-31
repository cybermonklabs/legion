package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/users", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  s.DeclaredRead("GET /api/v1/users"),
		Description: "Everyone who has signed in, by lowercase email, each login: the assignee picker's options. " +
			"Every authenticated caller reads it: it belongs to no project. limit 1 to 200 (default 50) and offset.",
		Handler:  (&Server{Server: s}).listUsersV2,
		Resource: "users", Kind: core.KindCollectionForAPI,
		Query:       usersV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[dispatchUser]{}},
		Refusals:    core.ListRefusals(),
		RefusalForm: core.RefusalProblem,
	}
})
