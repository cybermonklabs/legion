package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/claim", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:      routing.SightPath,
		OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree},
		Description: "Release the issue's claim: its holder, a caller whose credential holds the person scope, or " +
			"anyone when the holding session is gone, or unresponsive and last seen more than 20 minutes ago; a bearer " +
			"names its session in actor. An issue nobody " +
			"holds answers the issue and writes nothing. " + issueClaimText + " 409 ISSUE_CLAIMED names the holder this " +
			"caller may not release; 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).releaseIssueClaimV2,
		Resource: "claim", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.ClaimAnswer{}, Refusals: v2ClaimRefusals},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: claimCycleRefusals(),
	}
})
