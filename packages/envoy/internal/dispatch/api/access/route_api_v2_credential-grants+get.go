package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/credential-grants", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Read:  s.DeclaredRead("GET /api/v1/credential-grants"),
		Description: "The live credential grants of the caller's Live grants page, from the secrets broker, newest " +
			"first: those whose recorded approver is the caller, including those the model judge approved in the " +
			"caller's stead; those whose approver is a group that lists the caller; and those of the sessions that " +
			"act for the caller now. A grant the model judge approved for a shared secret records anyone as its " +
			"approver, and an automatic grant records none, so each is listed only to the person whose session " +
			"holds it now: an automatic grant of a pod that acts for no person (a service's pod, or a person's pod " +
			"the broker no longer maps) is on no list. " +
			"A grant whose recorded approver is the caller, or whose " +
			"session acts for the caller, is listed whatever project it touches; a person's pod the broker no longer " +
			"maps to the caller acts for no one, so the caller lists only the pod's grants whose recorded approver " +
			"is the caller or one of the caller's groups, naming no operator. Any " +
			"other grant of a private project the caller may not see is left out, and one the broker cannot ask " +
			"Dispatch about is left out while it cannot: a grant of a secret tagged with a project whatever the " +
			"broker kept, and any other unless the broker kept an answer from within the hour that showed the caller " +
			"each project the grant's session names or whose issue its reason names. Dispatch names the caller from its own session, so nobody " +
			"lists another person's. A caller Dispatch calls a restricted member is listed the grants of the " +
			"sessions that act for them alone; while the broker cannot ask Dispatch what kind of member the caller " +
			"is, the list holds no other grant either, unless the broker kept the caller as a full member within the " +
			"hour. The list is not the set of grants the caller may revoke: the revoke route decides that by its " +
			"own rule. Needs the person scope. " + core.BrokerPageText + ". " +
			core.BrokerRelayText + ".",
		Handler:  (&Server{Server: s}).listCredentialGrantsV2,
		Resource: "credential-grants", Kind: core.KindCollectionForAPI, Key: "{id}",
		Going:       goingapi.Declared{LeftOut: "it lists credential grants, and the bar reads no credential"},
		Query:       core.BrokerListV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[wire.ApproverGrantResp]{}, Refusals: core.BrokerRefusalAnswers(brokerGrantsCall)},
		Refusals:    core.ListRefusals(core.BrokerRefusals(nil, brokerGrantsCall)...),
		RefusalForm: core.RefusalProblem,
	}
})
