package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/credential-requests/waiting-count", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  s.DeclaredRead("GET /api/v1/credential-requests"),
		Description: "The number of credential requests waiting on the caller that they can still decide, from the secrets " +
			"broker: the rows of GET /api/v2/credential-requests that are pending, the expired ones left out, " +
			"and when the oldest of them was requested. No request is answered. The Inbox number adds it to GET /api/v2/me/asks/waiting-count. Needs the person scope. " +
			core.BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).countCredentialRequestsV2,
		Resource: "waiting-count", Kind: core.KindReportForAPI,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: credentialRequestsWaitingCountV2{}, Refusals: core.BrokerRefusalAnswers(brokerPendingCountCall)},
		Refusals:    core.BrokerRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal}, brokerPendingCountCall),
		RefusalForm: core.RefusalProblem,
	}
})
