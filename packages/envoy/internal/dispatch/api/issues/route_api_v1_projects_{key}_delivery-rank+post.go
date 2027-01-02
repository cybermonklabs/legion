package issues

import (
	"net/http"

	rankops "github.com/sjawhar/envoy/dispatchops/deliveryrank"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/projects/{key}/delivery-rank",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: rankops.Description,
	Handler: func(s *core.Server, w http.ResponseWriter, r *http.Request) {
		(&Server{Server: s}).postDeliveryRankV1(w, r)
	},
	GoingExempt:    GoingWriteReadAsPost,
	Successor:      core.SuccessorIs(http.MethodPost, "/projects/{key}/delivery-rank"),
	WriteClass:     routing.ScopeProject,
	Kind:           routing.KindComputation,
	ProjectOf:      routing.ProjectPathProject,
	DelegationRead: true,
	Shape: core.RouteShape{Status: http.StatusOK, Response: issues.DeliveryRankDecision{}, Request: issues.DeliveryRankRequest{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: issues.DeliveryRankUnread{}}}},
})
