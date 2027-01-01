package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/credential-requests",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightOpenOnly,
	Description: "List credential requests the caller may decide (?approver=me only), and the expired ones nobody has dismissed: those naming the caller, a shared secret's and a service's machine login, which anyone signed in decides. Each row's state is pending (a decision may still settle it) or expired (its deadline, expires_at, passed before anybody decided it, and an expired row stays until somebody dismisses it); the pending rows come first and then the expired, each newest first, and a row with no state, from a secrets broker older than states, is pending. Each secret request carries approve_url, the secrets broker's page where it is decided; null without a configured secrets broker. A caller Dispatch calls a restricted member is no approver of a secret or of a service's machine login, so their list holds their own machine logins alone; while the broker cannot ask Dispatch what kind of member the caller is, it holds none of those other rows either.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listCredentialPending(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/credential-requests"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: cipherwire.PendingResponse{}, Params: credentialApproverQuery{},
		Nullable: true,
		TaggedAtV1: "A page polls this list while it is visible, and most polls find it as it was: a poll that " +
			"names the tag of the list it holds is answered 304 with no body.",
	},
})
