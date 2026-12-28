package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/delivery", Caller: callerRule{Kind: callerSignedIn},
		Sight:       sightUntilPrivate,
		Read:        readNoHistory,
		Description: "The delivery timeline's one configuration record (deploy repository, workflow paths, production job names, optional production apply step, population authors, excluded repositories, and the Pipeline page's optional staging end-to-end, staging deploy and PR-checks roll-up job names), or null when it has not been set. Its check_catchup is the newest PR-checks catch-up request of the deploy repository where that request was made under these settings (requested_at, workflow_path, reread_proved and the listing window listing_since to listing_until pinned when it was made; enumerated_at, or stop_reason where a pass stopped the enumeration for good; then gaps, and the gaps open, in_progress (open with a numbered jobs listing partway), closed, deleted (proved deleted: the run's read answered 404 and the repository's read 200 in one pass) and unavailable, null until a reconcile pass enumerates it), or null when there is none or the settings were saved since.",
		Handler:     s.getDeliverySettings,
		Shape: routeShape{
			Status: http.StatusOK, Response: delivery.DeliverySettings{},
			Nullable: true,
		},
		OfINFRA979: true,
	}
})
