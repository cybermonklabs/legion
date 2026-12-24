package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/claim",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Claim the issue for the calling session or person. This records the claim holder. " + issueClaimText + " 409 ISSUE_CLAIMED names a holder that keeps its claim: a live session, an unresponsive one last seen 20 minutes ago or less (or never dated), or a person, whose claim has no session to end; a caller whose credential holds the person scope may pass {force: true} to take it anyway, and one that does not is 403 OAUTH_SCOPE_REQUIRED.",
	Handler:     (*server).claimIssue,
	Successor:   successorIs(http.MethodPut, "/issues/{key}/claim"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: claimAnswer{}, Request: claimIssueInput{},
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: issueClaimedError{}}},
	},
})
