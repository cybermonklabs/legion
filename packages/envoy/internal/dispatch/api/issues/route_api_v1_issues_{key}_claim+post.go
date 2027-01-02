package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RoutePostV1IssuesKeyClaim = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/claim",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	OwnerRules:  []store.OwnerRule{store.OwnerWalksIssueTree},
	Description: "Claim the issue for the calling session (or human): records who is working it. The status does not move. The answer is the issue with legion_managed_status beside it: true when the issue carries the legion label in any case, or sits under one of its own project that does, which means the Legion daemon owns the status and undoes a status another writer sets. 409 ISSUE_CLAIMED names a holder that keeps its claim: a live session, an unresponsive one last seen 20 minutes ago or less (or never dated), or a human, whose claim has no session to end; a caller whose credential holds the person scope may pass {force: true} to take it anyway, and one that does not is 403 OAUTH_SCOPE_REQUIRED. 409 CLAIM_CONTENDED means the holder changed twice while the request ran, so nothing was applied and nobody's liveness was checked: read the issue and retry.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).claimIssue(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodPut, "/issues/{key}/claim"),
	WriteClass: routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.ClaimAnswer{}, Request: ClaimIssueInput{},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.IssueClaimedError{}}},
	},
})
