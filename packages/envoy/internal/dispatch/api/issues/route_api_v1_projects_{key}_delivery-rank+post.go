package issues

import (
	"net/http"

	rankops "github.com/sjawhar/envoy/dispatchops/deliveryrank"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/delivery-rank", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV1,
		Sight:    routing.SightPath,
		Resource: "delivery-rank", Kind: routing.KindComputation, DelegationRead: true,
		NoRequestKey: true,
		Description:  rankops.Description,
		Handler:      (&Server{Server: s}).postDeliveryRankV1,
		GoingExempt:  GoingWriteReadAsPost,
		Body:         routing.RequestBody{Kind: routing.BodyJSON, Type: issues.DeliveryRankRequest{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: issues.DeliveryRankDecision{},
			Also: []routing.StatusBody{{Status: http.StatusOK, Body: issues.DeliveryRankUnread{}}}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, OwnProjectOnly: true,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, core.ValuePastBoundRefusal,
			{Condition: apicode.DeliveryRankBodyInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
		},
	}
})
