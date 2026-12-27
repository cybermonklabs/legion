package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents/pods", Caller: callerRule{Kind: callerSignedIn},
		OwnerRules:  []store.OwnerRule{store.OwnerReadsPodMetrics},
		Sight:       sightFiltered,
		Read:        readEntry{Writes: readWritesState, AsOf: asOfNoHistory, WriteNote: "After filtering sessions for the viewer, reads and records demand in podview_metric_cache as a declared owner operation. Background system work leases refreshes through podview_metric_refreshes and stores their results in podview_metric_cache."},
		Description: agentPodsDescription,
		Handler:     s.listAgentPods,
		Resource:    "pods", Kind: kindCollection,
		Query: agentPodsQuery{},
		List:  listBounds{Default: contracts.KnownSessionsMax, Max: contracts.KnownSessionsMax},
		Shape: routeShape{
			Status: http.StatusOK, Response: page[agentPodRow]{},
			NoETag: "Each read answers the pods' series as Cloud Monitoring holds them within the last minute, which move " +
				"each minute, so a tag would almost never match.",
		},
		Refusals: listRefusals(envoyListenerRefusals(
			apicode.Refusal{Condition: apicode.PodViewNotConfigured, Code: apicode.PodViewUnavailable},
			apicode.Refusal{Condition: apicode.PodSeriesUnreadable, Code: apicode.PodViewUnavailable},
		)...),
	}
})
