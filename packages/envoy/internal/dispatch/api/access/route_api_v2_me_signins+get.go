package access

import (
	"net/http"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/signins", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Read:  core.ReadNoHistory,
		Description: "The caller's own sign-ins on their machines (`agent-secrets login`), from the secrets broker, " +
			"newest first: one per box key they have not revoked, " +
			"naming the machine's account, the key's thumbprint, when the person signed in there and " +
			"when that machine last used it. Nobody lists another person's: Dispatch names the person from its own " +
			"session. Needs the person scope. " + BrokerPageText + ". " + BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).listSignInsV2,
		Resource: "signins", Kind: routing.KindCollection, Key: "{id}",
		Going:       goingapi.Declared{LeftOut: "it lists the person's own sign-ins, and the bar reads no sign-in"},
		Query:       BrokerListV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[cipherwire.PersonSignInResp]{}, Refusals: BrokerRefusalAnswers(brokerSignInsCall)},
		Refusals:    core.ListRefusals(BrokerRefusals(nil, brokerSignInsCall)...),
		RefusalForm: routing.RefusalProblem,
	}
})
