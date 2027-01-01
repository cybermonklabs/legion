package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/users",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightOpenOnly,
	Description: "Everyone who has signed in, by lowercase email: the assignee picker's options. Every authenticated caller reads it: it belongs to no project." +
		" The response is {users: [{login}]}, sorted by lowercase email. It supplies the assignee picker's " +
		"options.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listUsers(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/users"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: listUsersResponse{}},
})
