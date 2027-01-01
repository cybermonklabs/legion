package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/credential-grants",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightOwn,
	Description: "List the live credential grants of the caller's Live grants page (?approver=me only): those whose recorded approver is the caller, including those the model judge approved in the caller's stead; those whose approver is a group that lists the caller; and those of the sessions that act for the caller now. A grant the model judge approved for a shared secret records anyone as its approver, and an automatic grant records none, so each is listed only to the person whose session holds it now: an automatic grant of a pod that acts for no person (a service's pod, or a person's pod the broker no longer maps) is on no list. A grant whose recorded approver is the caller, or whose session acts for the caller, is listed whatever project it touches; a person's pod the broker no longer maps to the caller acts for no one, so the caller lists only the pod's grants whose recorded approver is the caller or one of the caller's groups, naming no operator. Any other grant of a private project the caller may not see is left out, and so is any other grant for which the broker cannot determine that the caller may see it. A caller Dispatch calls a restricted member is listed the grants of the sessions that act for them alone; while the broker cannot determine what kind of member the caller is, the list holds no other grant either. The list is not the set of grants the caller may revoke: the revoke route decides that by its own rule.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listCredentialGrants(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/credential-grants"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: cipherwire.ApproverGrantsResponse{}, Params: credentialApproverQuery{},
	},
})
