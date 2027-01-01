package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/me/signins/{id}", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Description: "End one of the caller's own sign-ins: that machine trades no token for them again and the " +
			"access tokens already minted under it end, while their sign-ins on other machines keep working. " +
			"Answers 200 tokens_ended, how many of the caller's live access tokens ended with it, 0 for a sign-in " +
			"revoked already. Needs the person and approve scopes; a credential scoped to one project is refused. " +
			"400 SIGNIN_ID_INPUT for an id that is no UUID, 404 SIGNIN_NOT_FOUND for a UUID that is no sign-in of the " +
			"caller's, anyone else's among them, and " +
			BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).revokeSignInV2,
		Resource: "signins", Kind: routing.KindItem, Key: "{id}",
		Shape:       core.RouteShape{Status: http.StatusOK, Response: signInRevokedV2{}, Refusals: BrokerRefusalAnswers(brokerRevokeSignInCall)},
		ApproveOnly: true,
		Scope:       routing.ScopeDeployment,
		IDs:         &routing.IDRoute{Reason: "a sign-in id at the secrets broker"},
		Refusals:    BrokerRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal}, brokerRevokeSignInCall),
		RefusalForm: routing.RefusalProblem,
		Going:       goingapi.Declared{Own: goingapi.OwnAccess, LeftOut: "it ends a sign-in"},
	}
})
