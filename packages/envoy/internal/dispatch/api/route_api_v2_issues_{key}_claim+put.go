package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/claim", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerSessionProject},
		Description: "Claim the issue for the calling session or person, a bearer naming its session in actor: " +
			"records who is working it. The holder's own claim answers the issue and writes nothing, the claim keeping " +
			"the time work started. " + issueClaimText + " 409 ISSUE_CLAIMED names a holder that keeps its claim: a " +
			"live session, an unresponsive one last seen 20 minutes ago or less (or never dated), or a person, whose " +
			"claim has no session to end; force true takes it anyway, which needs a credential holding the person scope " +
			"(403 OAUTH_SCOPE_REQUIRED otherwise). 409 ISSUE_CLOSED on a closed issue, 404 ISSUE_NOT_FOUND. " +
			sessionSightDescription("A claim in the name of a session", "the issue's"),
		Handler:  s.claimIssueV2,
		Resource: "claim", Kind: kindSingleton,
		Body:  requestBody{Kind: bodyJSON, Type: claimIssueInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: claimAnswer{}, Refusals: v2ClaimRefusals},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: claimCycleRefusals(
			issueClosedRefusal,
			apicode.Refusal{Condition: apicode.ForceWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			sessionOutsideProjectRefusal,
		),
	}
})
