package requestkit

import (
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	searchDegradedMeaningPartial = "meaning_partial"

	SearchCauseGraphMissing = "graph_missing"
	SearchCauseGraphCold    = "graph_cold"
	SearchCauseReachFailed  = "reach_failed"
	SearchCauseGraphHeld    = "graph_held"
	SearchCauseFilterBudget = "filter_budget"
)

var SearchRecordDegradedReasons = []string{
	contracts.SearchDegradedEmbedderUnavailable, contracts.SearchDegradedMeaningTimeout,
	contracts.SearchDegradedIndexesBuilding, searchDegradedMeaningPartial,
}
