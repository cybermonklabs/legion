package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AgentPodsRead is the read class of the pods. A route that answers them only for some requests holds
// those requests to it.
var AgentPodsRead = routing.Read{Writes: routing.ReadWritesState, AsOf: routing.AsOfNoHistory, WriteNote: "Records demand in podview_metric_cache and, when a refresh is due, leases it through podview_metric_refreshes and stores the result in podview_metric_cache."}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/pods", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:       routing.SightOpenOnly,
		OwnerRules:  []store.OwnerRule{store.OwnerReadsPodMetrics},
		Read:        AgentPodsRead,
		Description: agentPodsDescription,
		Handler:     (&Server{Server: s}).listAgentPods,
		Resource:    "pods", Kind: routing.KindCollection, Key: "{session_id}",
		Query: agentPodsQuery{},
		List:  routing.ListBounds{Default: contracts.KnownSessionsMax, Max: contracts.KnownSessionsMax},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.Page[agentPodRow]{},
			NoETag: "Each read answers the pods' series as Cloud Monitoring holds them within the last minute, which move " +
				"each minute, so a tag would almost never match.",
		},
		Refusals: core.ListRefusals(core.EnvoyListenerRefusals(
			apicode.Refusal{Condition: apicode.PodViewNotConfigured, Code: apicode.PodViewUnavailable},
			apicode.Refusal{Condition: apicode.PodSeriesUnreadable, Code: apicode.PodViewUnavailable},
			apicode.Refusal{Condition: apicode.AgentStatesNamesInvalid, Code: apicode.InvalidQuery},
		)...),
		RefusalForm: routing.RefusalProblem,
	}
})
