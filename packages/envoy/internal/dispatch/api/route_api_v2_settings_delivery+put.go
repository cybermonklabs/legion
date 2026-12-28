package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/settings/delivery", Caller: callerRule{Kind: callerSettings},
		Sight:       sightOpenOnly,
		Description: "Set the delivery timeline's configuration. For deploy_workflow_path and pr_checks_workflow_path, send a workflow file name or path in the deploy repository. Dispatch saves the full path GitHub returns. If GitHub cannot find a workflow, the write returns 400 DELIVERY_SETTINGS_INPUT and leaves the settings unchanged. If the GitHub App cannot read the deploy repository, the write returns 409 DELIVERY_SETTINGS_ACCESS. Requires the settings scope (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     s.putDeliverySettings,
		Refusals: slices.Concat(handlerJSONBodyRefusals, []apicode.Refusal{
			sourceInputRefusal, deliverySettingsInvalidRefusal, deliveryRepositoryUnreadableRefusal, gitHubReadFailedRefusal,
		}),
		GoingExempt: goingWriteNoToolYet,
		Body:        requestBody{Kind: bodyJSON, Type: deliverySettingsInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: delivery.DeliverySettings{}},
		Scope:       scopeDeployment,
		OfINFRA979:  true,
	}
})
