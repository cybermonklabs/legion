package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/signins", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Read:  s.DeclaredRead("GET /api/v1/signins"),
		Description: "The caller's own sign-ins on their machines (`agent-secrets login`), from the secrets broker, " +
			"newest first: one per box key they have not revoked, " +
			"naming the machine's account, the key's thumbprint, when the person signed in there and " +
			"when that machine last used it. Nobody lists another person's: Dispatch names the person from its own " +
			"session. Needs the person scope. " + core.BrokerPageText + ". " + core.BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).listSignInsV2,
		Resource: "signins", Kind: core.KindCollectionForAPI, Key: "{id}",
		Going:       goingapi.Declared{LeftOut: "it lists the person's own sign-ins, and the bar reads no sign-in"},
		Query:       core.BrokerListV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[wire.PersonSignInResp]{}, Refusals: core.BrokerRefusalAnswers(brokerSignInsCall)},
		Refusals:    core.ListRefusals(core.BrokerRefusals(nil, brokerSignInsCall)...),
		RefusalForm: core.RefusalProblem,
	}
})
