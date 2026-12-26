package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/claim",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Release the issue's claim: its holder, a caller whose credential holds the person scope, or anyone when the holding session is gone, or unresponsive and last seen more than 20 minutes ago. " + issueClaimText + " 409 ISSUE_CLAIMED names the holder this caller may not release (there is no force on this route).",
	Handler:     (*server).releaseIssueClaim,
	Successor:   successorIs(http.MethodDelete, "/issues/{key}/claim"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: claimAnswer{}, Request: actorInput{},
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: issueClaimedError{}}},
	},
})
