package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/machine-logins", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightOwn,
		Read:  s.declaredRead("GET /api/v1/machine-logins"),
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
			"scope. " + brokerPageText + ". " + brokerRelayText + ".",
		Handler:  s.listMachineLoginsV2,
		Resource: "machine-logins", Kind: kindCollection, Key: "{id}",
		Query:       brokerListV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: page[wire.LauncherCredentialResp]{}, Refusals: brokerRefusalAnswers(brokerMachineLoginsCall)},
		Refusals:    listRefusals(brokerRefusals(nil, brokerMachineLoginsCall)...),
		RefusalForm: RefusalProblem,
	}
})
