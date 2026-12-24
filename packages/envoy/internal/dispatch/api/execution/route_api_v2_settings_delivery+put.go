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
		Description: "Set the delivery timeline's configuration. For deploy_workflow_path and pr_checks_workflow_path, send a workflow file name or path in the deploy repository. Dispatch saves the full path GitHub returns. If GitHub cannot find a workflow, the write returns 400 DELIVERY_SETTINGS_INPUT and leaves the settings unchanged. If the GitHub App cannot read the deploy repository, the write returns 409 DELIVERY_SETTINGS_ACCESS. Requires the settings scope (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     handler,
		Body:        apiroute.RequestBody{Kind: apiroute.BodyJSON, Type: deliverySettingsInput{}},
		Shape:       apiroute.Shape{Status: http.StatusOK, Response: delivery.DeliverySettings{}},
		Scope:       apiroute.ScopeDeployment,
		OfINFRA979:  true,
	}
}
