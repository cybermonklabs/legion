package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/pods", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Sight:       core.SightOpenOnlyForAPI,
		OwnerRules:  []store.OwnerRule{store.OwnerReadsPodMetrics},
		Read:        core.ReadEntry{Writes: core.ReadWritesStateForAPI, AsOf: core.AsOfNoHistoryForAPI, WriteNote: "Records demand in podview_metric_cache and, when a refresh is due, leases it through podview_metric_refreshes and stores the result in podview_metric_cache."},
		Description: agentPodsDescription,
		Handler:     (&Server{Server: s}).listAgentPods,
		Resource:    "pods", Kind: core.KindCollectionForAPI,
		Query: agentPodsQuery{},
		List:  core.ListBoundsForAPI{Default: contracts.KnownSessionsMax, Max: contracts.KnownSessionsMax},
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
		RefusalForm: core.RefusalProblem,
	}
})
