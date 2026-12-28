package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{delivery.OwnerReadsDeliverySettings, store.OwnerReadsAccess},
		Method:     http.MethodGet, Pattern: "/settings/delivery", Caller: callerRule{Kind: callerSignedIn},
		Sight:       sightOpenOnly,
		Read:        readNoHistory,
		Description: "The delivery timeline's one configuration record (deploy repository, workflow paths, production job names, optional production apply step, population authors, excluded repositories, and the Pipeline page's optional staging end-to-end, staging deploy and PR-checks roll-up job names), or null when it has not been set. A caller who does not see every project gets no last_event_at, a fixed text in place of last_error, and an updated_by without the keys of issues hidden from them; the configured names are answered as they were typed.",
		Handler:     s.getDeliverySettings,
		Shape: routeShape{
			Status: http.StatusOK, Response: delivery.DeliverySettings{},
			Nullable: true,
		},
		OfINFRA979: true,
	}
})
