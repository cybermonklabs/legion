package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/delivery", Auth: authAny,
		Sight:       sightUntilPrivate,
		Read:        readNoHistory,
		Description: "The delivery timeline's one configuration record (deploy repository, workflow paths, production job names, optional production apply step, population authors, excluded repositories, and the Pipeline page's optional staging end-to-end, staging deploy and PR-checks roll-up job names), or null when it has not been set. Its check_catchup is the newest PR-checks catch-up request of the deploy repository where that request was made under these settings (requested_at, workflow_path and reread_proved, then enumerated_at, gaps, and the gaps open, closed and unavailable, null until a reconcile pass enumerates it and null while the request is unknown; outcome, which is pending, enumerated, or unknown where its listing read no validated page or never saw its planted run; and unknown_reason, which names why, or null), or null when there is none or the settings were saved since.",
		Handler:     s.getDeliverySettings,
		Shape: routeShape{
			Status: http.StatusOK, Response: delivery.DeliverySettings{},
			Nullable: true,
		},
		OfINFRA979: true,
	}
})
