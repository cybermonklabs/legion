package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		RefusalForm: RefusalProblem,
		Method:      http.MethodGet, Pattern: "/agents/pods", Caller: callerRule{Kind: callerSignedIn},
		Sight:       sightUntilPrivate,
		Read:        readEntry{Writes: readWritesState, AsOf: asOfNoHistory, WriteNote: "Records demand in podview_metric_cache and, when a refresh is due, leases it through podview_metric_refreshes and stores the result in podview_metric_cache."},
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
			apicode.Refusal{Condition: apicode.AgentStatesNamesInvalid, Code: apicode.InvalidQuery},
		)...),
	}
})
