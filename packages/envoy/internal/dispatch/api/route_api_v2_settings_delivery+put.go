package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/settings/delivery", Auth: authAny,
		Sight:       sightOpenOnly,
		Description: "Set the delivery timeline's configuration after proving the GitHub App can read the deploy repository; 409 DELIVERY_SETTINGS_ACCESS a credential or repository problem. Needs the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     s.putDeliverySettings,
		Refusals:    slices.Concat(handlerJSONBodyRefusals, []apicode.Refusal{sourceInputRefusal, deliverySettingsInvalidRefusal, deliveryRepositoryUnreadableRefusal}),
		Body:        requestBody{Kind: bodyJSON, Type: deliverySettingsInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: delivery.DeliverySettings{}},
		// A deployment-wide setting, which a credential scoped to one project may not change.
		Scope:       scopeDeployment,
		OAuthScopes: settingsScope,
		OfINFRA979:  true,
	}
})
