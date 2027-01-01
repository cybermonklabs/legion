package delivery

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/settings/delivery", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:       routing.SightOpenOnly,
		Read:        core.ReadNoHistory,
		Description: "The delivery timeline's one configuration record (deploy repository, workflow paths, production job names, optional production apply step, population authors, excluded repositories, and the Pipeline page's optional staging end-to-end, staging deploy and PR-checks roll-up job names), or null when it has not been set. For a caller who does not see every project last_error is one fixed sentence in place of the error's words, and last_event_at is null.",
		Handler:     (&Server{Server: s}).getDeliverySettings,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: delivery.DeliverySettings{},
			Nullable: true,
		},
		Undecoded: true,
	}
})
