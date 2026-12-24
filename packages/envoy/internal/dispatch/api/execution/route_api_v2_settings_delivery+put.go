package execution

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func DeliverySettingsWriteRoute(handler http.HandlerFunc) apiroute.Row {
	return apiroute.Row{
		Method: http.MethodPut, Pattern: "/settings/delivery", Auth: apiroute.AuthAny,
		Sight:       apiroute.SightOpenOnly,
		Description: "Set the delivery timeline's configuration after proving the GitHub App can read the deploy repository; 409 DELIVERY_SETTINGS_ACCESS a credential or repository problem. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     handler,
		Body:        apiroute.RequestBody{Kind: apiroute.BodyJSON, Type: deliverySettingsInput{}},
		Shape:       apiroute.Shape{Status: http.StatusOK, Response: delivery.DeliverySettings{}},
		Scope:       apiroute.ScopeDeployment,
		OfINFRA979:  true,
	}
}
