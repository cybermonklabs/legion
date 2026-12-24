package execution

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func DeliverySettingsReadRoute(handler http.HandlerFunc) apiroute.Row {
	return apiroute.Row{
		Method: http.MethodGet, Pattern: "/settings/delivery", Auth: apiroute.AuthAny,
		Sight:       apiroute.SightUntilPrivate,
		Read:        apiroute.ReadNoHistory,
		Description: "The delivery timeline's one configuration record (deploy repository, workflow paths, production job names, optional production apply step, population authors, excluded repositories, and the Pipeline page's optional staging end-to-end, staging deploy and PR-checks roll-up job names), or null when it has not been set.",
		Handler:     handler,
		Shape: apiroute.Shape{
			Status: http.StatusOK, Response: delivery.DeliverySettings{},
			Nullable: true,
		},
		OfINFRA979: true,
	}
}
