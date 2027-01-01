package access

import (
	"net/http"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	pendingCall := brokerPendingCall.Without(apicode.PageTokenInvalid)
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/credential-requests", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/credential-requests"),
		Description: "The credential requests waiting on the caller, from the secrets broker: those still pending, newest " +
			"first, then the expired ones nobody has dismissed, newest first. " + credentialRequestsListedText +
			"Needs the person scope. " +
			BrokerPageText + ". " + BrokerRelayText + ", so a client tells a Dispatch with no broker from one with " +
			"nothing waiting.",
		Handler:  (&Server{Server: s}).listCredentialRequestsV2,
		Resource: "credential-requests", Kind: routing.KindCollection, Key: "{id}",
		Query:       BrokerListV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[cipherwire.PendingEntry]{}, Refusals: BrokerRefusalAnswers(pendingCall)},
		Refusals:    core.ListRefusals(BrokerRefusals(nil, pendingCall)...),
		RefusalForm: routing.RefusalProblem,
	}
})
