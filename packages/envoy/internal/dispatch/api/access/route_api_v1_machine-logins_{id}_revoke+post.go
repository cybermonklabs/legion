package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/machine-logins/{id}/revoke",
	Caller:      routing.Caller{Kind: routing.CallerPersonApprove},
	Sight:       routing.SightOwn,
	Description: "Revoke a machine login, expired or not, ending every session it enrolled, a service's pods and a person's pod included. Anyone signed in revokes a service's login. Only the person who approved a person's machine login revokes that one. Only the person that a person's pod login names revokes that one: its person, whom the broker's BROKER_POD_OPERATORS maps the pod's Kubernetes account to, or, for a pod of a role namespace of the broker's BROKER_PERSON_ROSTER_GROUPS, whom the pod's agent-session/owner label named at its login. The revoke does not keep the pod out: it logs in again with its token under a new login, a mapped pod while the broker's BROKER_SERVICE_LOGINS names its account, and that login is the person's while BROKER_POD_OPERATORS still maps the account to that person; a role namespace's pod while the cluster accepts its token and the namespace's roster group lists the person its owner label names, and that login is that person's. A caller Dispatch calls a restricted member revokes their own logins alone: a service's login is 404 to them, as an id no login has, and so it is to any caller while the broker cannot ask Dispatch what kind of member the caller is, who still revokes their own.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).revokeMachineLogin(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodDelete, "/machine-logins/{id}"),
	WriteClass:  routing.ScopeDeployment,
	ID:          &routing.IDRoute{Reason: "a machine login id"},
	ApproveOnly: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: wire.StateResponse{},
	},
})
