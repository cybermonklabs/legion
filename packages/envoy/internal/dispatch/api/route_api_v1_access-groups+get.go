package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/access-groups",
	Auth:        authAny,
	Description: "List access groups in name order. Set limit to 1 through 100 (default 100). Use the previous page's next value as after. Limited members get 403 FULL_MEMBER_REQUIRED.",
	Handler:     (*server).listAccessGroups,
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.AccessGroupPage{}, Params: accessGroupsQuery{}},
})
