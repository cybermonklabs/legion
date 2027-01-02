package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RouteDeleteV1IssuesKeyClaim = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/claim",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	OwnerRules:  []store.OwnerRule{store.OwnerWalksIssueTree},
	Description: "Release the issue's claim: its holder, a caller whose credential holds the person scope, or anyone when the holding session is gone, or unresponsive and last seen more than 20 minutes ago. The status does not move. The answer is the issue with legion_managed_status beside it: true when the issue carries the legion label in any case, or sits under one of its own project that does, which means the Legion daemon owns the status and undoes a status another writer sets. 409 ISSUE_CLAIMED names the holder this caller may not release (there is no force on this route); 409 CLAIM_CONTENDED means the holder changed twice while the request ran, so nothing was applied and nobody's liveness was checked.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).releaseIssueClaim(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodDelete, "/issues/{key}/claim"),
	WriteClass: routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.ClaimAnswer{}, Request: core.ActorInput{},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.IssueClaimedError{}}},
	},
})
