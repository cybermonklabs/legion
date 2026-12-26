package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/delivery/measures", Auth: authAny,
		Sight:       sightFiltered,
		OwnerRules:  []store.OwnerRule{delivery.OwnerReadsDeliverySettings, delivery.OwnerManagesSessionGroups},
		Read:        readEntry{Writes: readWritesState, AsOf: asOfNoHistory, WriteNote: "As the timeline's: an insert into delivery_run_warnings for a deploy run with no matching production job or apply step, on the request's context, once per process for each run and configuration (firstToWarn)."},
		Description: "The four delivery measures and the default KPI targets for [from, to) (default the last 7 days) and the same facets the timeline takes: deploys a day, lead time (merge, first commit and open to production; open to merge), change failure rate per PR and per deploy (flags_source says whether stored flags fed it), time to restore, rework share, deploy-run success, a per-UTC-day series, the open P0 issues with no owner, and whether each target is met; 404 DELIVERY_NOT_CONFIGURED without a delivery_settings row.",
		Handler:     s.getDeliveryMeasures,
		Query:       deliveryWindowQuery{},
		Shape: routeShape{
			Status: http.StatusOK, Response: deliveryMeasuresResponse{},
			NoETag: "Its computed_at is the clock (getDeliveryMeasures), as its window's to is where the request " +
				"names none (parseDeliveryWindow).",
		},
		OfINFRA979: true,
	}
})
