package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/credential-grants", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/credential-grants"),
		Description: "The live credential grants of the caller's Live grants page, from the secrets broker, newest " +
			"first: those whose recorded approver is the caller, including those the model judge approved in the " +
			"caller's stead; those whose approver is a group that lists the caller; each per-key grant with a granted, " +
			"unrevoked key whose approver is the caller or one of the caller's groups; and those of the sessions that " +
			"act for the caller now. A grant the model judge approved for a shared secret records anyone as its " +
			"approver, and an automatic grant records none, so each is listed only to the person whose session " +
			"holds it now, as is a per-key grant through a shared key, whose approver is anyone. An automatic grant " +
			"of a pod that acts for no person (a service's pod, or a person's pod the broker no longer maps) is on no list. " +
			"A grant whose recorded approver is the caller, or whose " +
			"session acts for the caller, is listed whatever project it touches; a person's pod the broker no longer " +
			"maps to the caller acts for no one, so the caller lists only the pod's grants whose recorded approver, " +
			"or a granted key's approver, is the caller or one of the caller's groups, naming no operator. Any " +
			"other grant of a private project the caller may not see is left out, and one the broker cannot ask " +
			"Dispatch about is left out while it cannot: a grant of a secret tagged with a project whatever the " +
			"broker kept, and any other unless the broker kept an answer from within the hour that showed the caller " +
			"each project the grant's session names or whose issue its reason names. Dispatch names the caller from its own session, so nobody " +
			"lists another person's. A caller Dispatch calls a restricted member is listed the grants of the " +
			"sessions that act for them alone; while the broker cannot ask Dispatch what kind of member the caller " +
			"is, the list holds no other grant either, unless the broker kept the caller as a full member within the " +
			"hour. The list is not the set of grants the caller may revoke: the revoke route decides that by its " +
			"own rule. Needs the person scope. " + brokerPageText + ". " +
			brokerRelayText + ".",
		Handler:  s.listCredentialGrantsV2,
		Resource: "credential-grants", Kind: kindCollection, Key: "{id}",
		Query:       brokerListV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: page[wire.ApproverGrantResp]{}, Refusals: brokerRefusalAnswers(brokerGrantsCall)},
		OAuthScopes: v2PersonScope,
		Refusals:    listRefusals(brokerRefusals(nil, brokerGrantsCall)...),
	}
})
