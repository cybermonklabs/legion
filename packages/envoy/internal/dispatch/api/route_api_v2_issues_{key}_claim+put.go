package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/claim", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Claim the issue for the person who calls, or for their session, never for another person, whom the " +
			"issue's assignee names, a bearer naming its session in actor: records that the caller works on it. The holder's " +
			"own claim answers the issue and writes nothing, the claim keeping " +
			"the time work started. " + issueClaimText + " 409 ISSUE_CLAIMED names a holder that keeps its claim: a " +
			"live session, an unresponsive one last seen 20 minutes ago or less (or never dated), or a person, whose " +
			"claim has no session to end; force true takes it anyway, which needs a credential holding the person scope " +
			"(403 OAUTH_SCOPE_REQUIRED otherwise). 409 ISSUE_CLOSED on a closed issue, 404 ISSUE_NOT_FOUND.",
		Going:    goingapi.Declared{Kept: goingapi.KeptClaim},
		Handler:  s.claimIssueV2,
		Resource: "claim", Kind: kindSingleton,
		Body:  requestBody{Kind: bodyJSON, Type: claimIssueInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: claimAnswer{}, Refusals: v2ClaimRefusals},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: claimCycleRefusals(
			issueClosedRefusal,
			apicode.Refusal{Condition: apicode.ForceWithoutPersonScope, Code: apicode.OAuthScopeRequired},
		),
	}
})
