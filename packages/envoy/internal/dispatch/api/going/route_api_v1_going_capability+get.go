package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/going/capability",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightDeployment,
	Description: "Whether the command bar's card can be answered here, {model_configured}: only when both the answer model and the decision model are set. The card's answer, {answer: {configured, model}}, says the same and names the model the command bar's model group asks, so an operator compares deployments. can_change says whether this server plans the changes a going run asks for. can_answer says whether it answers the questions a going run asks, from the routes the person may read: both models are set and its answer code is mounted. No endpoint or credential can appear in it. Any caller Dispatch admits reads it, a pod's own agent token included.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getGoingCapability(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/settings/text-model"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: goingCapability{}},
})
