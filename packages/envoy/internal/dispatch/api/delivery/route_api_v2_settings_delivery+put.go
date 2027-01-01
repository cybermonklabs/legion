package delivery

import (
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/settings/delivery", Caller: core.CallerRule{Kind: core.CallerSettingsForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightOpenOnlyForAPI,
		Description: "Set the delivery timeline's configuration. For deploy_workflow_path and pr_checks_workflow_path, send a workflow file name or path in the deploy repository. Dispatch saves the full path GitHub returns. If GitHub cannot find a workflow, the write returns 400 DELIVERY_SETTINGS_INPUT and leaves the settings unchanged. If the GitHub App cannot read the deploy repository, the write returns 409 DELIVERY_SETTINGS_ACCESS. Requires the settings scope (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     (&Server{Server: s}).putDeliverySettings,
		Refusals: slices.Concat(core.HandlerJSONBodyRefusals, []apicode.Refusal{
			core.SourceInputRefusal, deliverySettingsInvalidRefusal, deliveryRepositoryUnreadableRefusal, core.GitHubReadFailedRefusal,
		}),
		GoingExempt: core.GoingWriteNoToolYet,
		Body:        core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: deliverySettingsInput{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: delivery.DeliverySettings{}},
		Scope:       core.ScopeDeploymentForAPI,
		OfINFRA979:  true,
	}
})
