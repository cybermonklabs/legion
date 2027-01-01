package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:       http.MethodGet,
	Pattern:      "/api/v1/whoami",
	Caller:       routing.Caller{Kind: routing.CallerSignedIn},
	Sight:        routing.SightOwn,
	DeploysScope: true,
	Description: "Who the server takes the caller for. A browser session returns kind user and its lowercase login. " +
		"An agent returns kind agent and owner, the lowercase email its personal or broker-issued token acts for, " +
		"or null if none. service is null unless a broker-issued token names a service instead of a person: " +
		"the machine's fleet, a read entry's service, an exchange entry's Kubernetes account or a job's identity. " +
		"session is the session a broker-issued token proves, or null. project is the project the token names, or null. " +
		"project_scope is the broker-issued token's scope: named, public, person or none; it is absent for other credentials. " +
		"project_lost is true for a token that lost its project; it is absent for other credentials. " +
		"cut is the read-only credential's past read time in RFC 3339 UTC, or null. sign_in_required is true when " +
		"Dispatch refuses a machine's broker token's writes until a person signs in on it. " +
		"origins lists the canonical, served and former origins, and is absent when none are configured. If the CLI " +
		"cannot read origins or the response omits it, the CLI recognizes links only at its configured " +
		"address. A browser session returns [\"person\", \"approve\", \"p0\", \"issue-create\"]. A personal token " +
		"returns its stored scopes. A confirmed box sign-in returns [\"person\", \"approve\"], in that order. An " +
		"ordinary broker token acting for a person without approve returns [\"person\"]. A Dispatch sign-in token " +
		"returns the scopes its person approved, in sorted order. The possible arrays are [\"p0\", \"person\"], " +
		"[\"person\"], [\"p0\"], and []. A Legion daemon's own broker token returns [\"legion-status\"]. The broker " +
		"token of the pod the broker's BROKER_EXCHANGE_ISSUE_CREATE_PODS names for its account, such as a project's " +
		"controller pod, returns [\"issue-create\"] when the trade proves its registered key and does not ask for read. " +
		"With DISPATCH_ISSUE_CREATE_SCOPE on, that scope lets it create issues only in the one project it names. " +
		"A deploy token returns [\"deploys\"]. The shared token returns []. Every other broker-issued " +
		"token that this route accepts returns [], except that a read-only token adds read. " +
		"A projected service-account token gets 401 UNAUTHORIZED. An approve-only token gets 403 APPROVE_ONLY_TOKEN. The `dispatch` client reads " +
		"the list of server origins from this route. Of a read-only token that carries a cut, a route that " +
		"answers as_of answers it as of its cut, GET /api/v2/me also names the cut, the caller-introspection " +
		"routes answer it with no cut, the reads of several records leave each member's route to answer it, " +
		"and every other read refuses it with 403 AS_OF_TOKEN_NOT_SERVED.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).Whoami(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/me"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfCaller},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: whoamiUser{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: whoamiAgent{}}},
	},
})
