package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents/pods", Auth: authAny,
		Sight:       sightUntilPrivate,
		Read:        readNoHistoryNoted("Reads the listener's session list, then Cloud Monitoring, and answers BigQuery reads a background read keeps."),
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
