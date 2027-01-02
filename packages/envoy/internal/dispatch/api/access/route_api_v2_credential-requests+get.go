package access

import (
	"net/http"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/dispatchops/credentialrequests"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/credential-requests", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/credential-requests"),
		Description: "The credential requests waiting on the caller, from the secrets broker: those still pending, newest " +
			"first, then the expired ones nobody has dismissed, newest first. " +
			credentialrequests.WhoseRequests + "Needs the person scope. " +
			BrokerPageText + ". " + brokercall.RelayText + ", so a client tells a Dispatch with no broker from one with " +
			"nothing waiting.",
		Handler:  (&Server{Server: s}).listCredentialRequestsV2,
		Resource: "credential-requests", Kind: routing.KindCollection, Key: "{id}",
		Query:    BrokerListV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[cipherwire.PendingEntry]{}, Refusals: brokercall.RefusalAnswers(brokercall.Pending)},
		Refusals: core.ListRefusals(brokercall.Refusals(nil, brokercall.Pending)...),
	}
})
