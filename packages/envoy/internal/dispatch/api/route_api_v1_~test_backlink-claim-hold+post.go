package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/backlink-claim-hold",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: {issue} marks the issue and holds this process's next count of its backlinks before its commit, once that count has deleted its marks and either stored its changed parts and notified, or, its parts unchanged, locked its part rows and sent no notice, holding the issue's claim and count rows; 204 once the count stands there, 409 PAUSE_ARMED while a hold is armed already. DELETE of the same path lets it go.",
	Handler:     (*server).holdBacklinkCount,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Request: backlinkClaimHoldInput{}},
})
