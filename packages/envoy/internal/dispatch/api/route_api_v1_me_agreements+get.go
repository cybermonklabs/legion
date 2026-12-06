package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/agreements",
	Auth:        authAny,
	Description: "The caller's own agree marks, newest mark first: each row names the marked answer by its ask and answer_event_id, with the answer's at, when the caller marked it, whether it is still the ask's current answer, and change, the first answer the ask took after it (its answer_event_id, at and the actor that gave it), absent while it took none. ask narrows the list to one comma list of at most 200 ask ids; pages with limit (1-200, default 50) and offset; {rows, total, limit, offset}.",
	Handler:     (*server).listMyAgreements,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: model.MyAgreementsResponse{}, Params: myAgreementsQuery{}},
})
