package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/claim", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Claim the issue for the calling session or person, a bearer naming its session in actor: " +
			"records who is working it. The holder's own claim answers the issue and writes nothing, the claim keeping " +
			"the time work started. " + issueClaimText + " 409 ISSUE_CLAIMED names a holder that keeps its claim: a " +
			"live session, an unresponsive one last seen 20 minutes ago or less (or never dated), or a person, whose " +
			"claim has no session to end; force true takes it anyway, which needs a credential holding the person scope " +
			"(403 OAUTH_SCOPE_REQUIRED otherwise). 409 ISSUE_CLOSED on a closed issue, 404 ISSUE_NOT_FOUND.",
		Going:    goingapi.Declared{Kept: goingapi.KeptClaim, Auto: true, Row: "Claim", Example: "I will work on this one, claim it"},
		Handler:  (&Server{Server: s}).claimIssueV2,
		Resource: "claim", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: ClaimIssueInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.ClaimAnswer{}, Refusals: v2ClaimRefusals},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Refusals: claimCycleRefusals(
			core.IssueClosedRefusal,
			apicode.Refusal{Condition: apicode.ForceWithoutPersonScope, Code: apicode.OAuthScopeRequired},
		),
		RefusalForm: core.RefusalProblem,
	}
})
