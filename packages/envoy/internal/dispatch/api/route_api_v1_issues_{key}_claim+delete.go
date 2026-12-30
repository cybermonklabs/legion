package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routeDeleteV1IssuesKeyClaim = core.DeclareRoute(core.RouteDecl{
	OwnerRules:  []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerReadsIssueEligibility, store.OwnerRecordsIssueWrites, store.OwnerWalksIssueTree},
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/claim",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Release the issue's claim: its holder, a caller whose credential holds the person scope, or anyone when the holding session is gone, or unresponsive and last seen more than 20 minutes ago. The status does not move. The answer is the issue with legion_managed_status beside it: true when the issue carries the legion label in any case, or sits under one of its own project that does, which means the Legion daemon owns the status and undoes a status another writer sets. 409 ISSUE_CLAIMED names the holder this caller may not release (there is no force on this route); 409 CLAIM_CONTENDED means the holder changed twice while the request ran, so nothing was applied and nobody's liveness was checked.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).releaseIssueClaim(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodDelete, "/issues/{key}/claim"),
	WriteClass: core.ScopeProjectForAPI,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.ClaimAnswer{}, Request: core.ActorInput{},
		Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: core.IssueClaimedError{}}},
	},
})
