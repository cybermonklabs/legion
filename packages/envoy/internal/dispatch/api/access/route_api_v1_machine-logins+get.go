package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/machine-logins",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightOwn,
	Description: "List the machine logins the caller may revoke that can still reach a secret: the secrets broker's launcher credentials for every service's login, whoever approved it, for the caller's own machines, and for the caller's own pods, unexpired or expired with a session still running, each naming who approved it. A person's pod login is the token login of a pod that acts for a person: a pod whose Kubernetes account the broker's BROKER_POD_OPERATORS maps to that person, or a pod of a role namespace of the broker's BROKER_PERSON_ROSTER_GROUPS whose agent-session/owner label named that person at its login. Only that person's list holds it, and its person field names that person. The field is null on every other login. A caller Dispatch calls a restricted member is listed their own machines' and pods' logins alone, and so is any caller while the broker cannot ask Dispatch what kind of member the caller is.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listMachineLogins(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/machine-logins"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: wire.LauncherCredentialsResponse{},
	},
})
