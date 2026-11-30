package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/backlink-claim-hold",
	Auth:        authAny,
	Description: "Test hook: {issue} marks the issue and holds this process's next count of its backlinks once that count has stored its parts, deleted its marks and notified, before its commit, holding the issue's claim and count rows; 204 once the count stands there, 409 PAUSE_ARMED while a hold is armed already. DELETE of the same path lets it go.",
	Handler:     (*server).holdBacklinkCount,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Request: backlinkClaimHoldInput{}},
})
