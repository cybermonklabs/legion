package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/machine-logins", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Read:  s.DeclaredRead("GET /api/v1/machine-logins"),
		Description: "The machine logins the caller may revoke that can still reach a secret, from the secrets " +
			"broker, newest first: every service's login, whoever approved it, the caller's own machines' and the " +
			"caller's own pods', unexpired, or expired with a session still running. A person's pod login is " +
			"the token login of a pod that acts for a person: a pod whose Kubernetes account the broker's " +
			"BROKER_POD_OPERATORS maps to that person, or a pod of a role namespace of the broker's " +
			"BROKER_PERSON_ROSTER_GROUPS whose agent-session/owner label named that person at its login. Only that " +
			"person's list holds it, and its person names that person; person is null on every other login. A " +
			"caller Dispatch calls a restricted member is listed their own machines' and pods' logins alone, and so " +
			"is any caller while the broker cannot ask Dispatch what kind of member the caller is, unless the broker " +
			"kept the caller as a full member within the hour. Needs the person " +
			"scope. " + core.BrokerPageText + ". " + core.BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).listMachineLoginsV2,
		Resource: "machine-logins", Kind: core.KindCollectionForAPI, Key: "{id}",
		Going:       goingapi.Declared{LeftOut: "it lists machine logins, and the bar reads no credential"},
		Query:       core.BrokerListV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[wire.LauncherCredentialResp]{}, Refusals: core.BrokerRefusalAnswers(brokerMachineLoginsCall)},
		Refusals:    core.ListRefusals(core.BrokerRefusals(nil, brokerMachineLoginsCall)...),
		RefusalForm: core.RefusalProblem,
	}
})
