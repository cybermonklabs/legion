package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method:      http.MethodGet,
		Pattern:     "/settings/delivery",
		Caller:      callerRule{Kind: callerSignedIn},
		Sight:       sightOpenOnly,
		OwnerRules:  []store.OwnerRule{delivery.OwnerReadsDeliverySettings},
		Read:        readNoHistory,
		Description: "The delivery timeline's one configuration record (deploy repository, workflow paths, production job names, optional production apply step, population authors, excluded repositories, and the Pipeline page's optional staging end-to-end, staging deploy and PR-checks roll-up job names), or null when it has not been set.",
		Handler:     s.getDeliverySettings,
		Shape: routeShape{
			Status: http.StatusOK, Response: delivery.DeliverySettings{},
			Nullable: true,
		},
		OfINFRA979: true,
	}
})
