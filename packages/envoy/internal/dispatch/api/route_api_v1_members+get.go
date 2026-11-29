package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/members",
	Auth:        authAny,
	Description: "List members in email order as an administrator. Set limit to 1 through 100 (default 100). Use the previous page's next value as after.",
	Handler:     (*server).listMembers,
	OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.MemberPage{}, Params: cursorPageQuery{}},
})
