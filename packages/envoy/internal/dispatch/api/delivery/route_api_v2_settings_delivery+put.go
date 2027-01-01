package delivery

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/settings/delivery", Caller: routing.Caller{Kind: routing.CallerSettings}, Versions: routing.OnlyV2,
		Sight:       routing.SightOpenOnly,
		Description: "Set the delivery timeline's configuration. For deploy_workflow_path and pr_checks_workflow_path, send a workflow file name or path in the deploy repository. Dispatch saves the full path GitHub returns. If GitHub cannot find a workflow, the write returns 400 DELIVERY_SETTINGS_INPUT and leaves the settings unchanged. If the GitHub App cannot read the deploy repository, the write returns 409 DELIVERY_SETTINGS_ACCESS. Requires the settings scope (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Going:       goingapi.Declared{Row: "Set the delivery timeline settings", Words: map[string]string{"deploy_repo": "deploy repository", "deploy_workflow_path": "deploy workflow", "pr_checks_rollup_job_name": "pull request checks roll-up job", "pr_checks_workflow_path": "pull request checks workflow", "production_apply_step_name": "production apply step", "staging_apply_job_name": "staging apply job", "staging_e2e_job_name": "staging end-to-end job"}, Example: "set the deploy workflow to .github/workflows/deploy.yml"},
		Handler:     (&Server{Server: s}).putDeliverySettings,
		Refusals: slices.Concat(core.HandlerJSONBodyRefusals, []apicode.Refusal{
			core.SourceInputRefusal, deliverySettingsInvalidRefusal, deliveryRepositoryUnreadableRefusal, core.GitHubReadFailedRefusal,
		}),
		Body:      routing.RequestBody{Kind: routing.BodyJSON, Type: deliverySettingsInput{}},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: delivery.DeliverySettings{}},
		Scope:     routing.ScopeDeployment,
		Undecoded: true,
	}
})
