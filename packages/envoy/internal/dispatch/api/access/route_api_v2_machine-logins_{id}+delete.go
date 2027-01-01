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
		Method: http.MethodDelete, Pattern: "/machine-logins/{id}", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Description: "Revoke a machine login, expired or not, ending the sessions it enrolled, a service's pods " +
			"and a person's pod included: anyone signed in revokes a service's login, only the person who approved " +
			"a person's machine login revokes that one, and only the person a person's pod login names revokes " +
			"that one, as the secrets broker decides: its person, whom the broker's BROKER_POD_OPERATORS maps the " +
			"pod's Kubernetes account to, or, for a pod of a role namespace of the broker's " +
			"BROKER_PERSON_ROSTER_GROUPS, whom the pod's agent-session/owner label named at its login. The revoke " +
			"does not keep that pod out: it logs in again with its token under a new login, a mapped pod while the " +
			"broker's BROKER_SERVICE_LOGINS names its account, and that login is the person's while " +
			"BROKER_POD_OPERATORS still maps the account to that person; a role namespace's pod while the cluster " +
			"accepts its token and the namespace's roster group lists the person its owner label names, and that " +
			"login is that person's. A caller " +
			"Dispatch calls a restricted member revokes their own logins alone: a service's login is answered them " +
			"as an id no login has, and so it is to any caller while the broker cannot ask Dispatch what kind of " +
			"member the caller is, unless the broker kept the caller as a full member, and the caller " +
			"still revokes their own. 204. Needs the person and approve scopes; a " +
			"credential scoped to one project is refused. 404 MACHINE_LOGIN_NOT_FOUND for a uuid the broker holds " +
			"no machine login of (an id that is not a uuid is the broker's 400 CREDENTIAL_ID_INPUT), and " +
			BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).revokeMachineLoginV2,
		Resource: "machine-logins", Kind: routing.KindItem, Key: "{id}",
		Shape:       core.RouteShape{Status: http.StatusNoContent, Refusals: BrokerRefusalAnswers(brokerRevokeMachineLoginCall)},
		ApproveOnly: true,
		Scope:       routing.ScopeDeployment,
		IDs:         &routing.IDRoute{Reason: "a machine login id"},
		Refusals:    BrokerRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal}, brokerRevokeMachineLoginCall),
		RefusalForm: routing.RefusalProblem,
		Going:       goingapi.Declared{Own: goingapi.OwnAccess, LeftOut: "it revokes a machine login"},
	}
})
