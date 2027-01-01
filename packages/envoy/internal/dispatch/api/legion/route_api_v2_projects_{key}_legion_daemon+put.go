package legion

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/legion/daemon", Caller: routing.Caller{Kind: routing.CallerSettings},
		Sight: routing.SightProjectSettings,
		Description: "Name the Legion daemon this project's state is read from {state_url}: an absolute http(s) URL with a host, no path and no user, password, query or fragment, else 400 LEGION_SETTING_INPUT. With NATS, a write can have Dispatch read that daemon whole. The daemon belongs to the deployment, so a project-scoped credential is refused it, the project this path names included. 400 INVALID_PROJECT for a key that is not a project key, 404 PROJECT_NOT_FOUND for a project that does not exist." +
			" PUT sets state_url. With NATS enabled, the intake reads the daemon's full state when it needs a " +
			"starting point. Setting the same URL keeps a full read that a message already holds. Otherwise, the " +
			"setting change wakes the intake to read when due, unless the next message or an in-progress read " +
			"supplies the starting point first. The URL points Dispatch at a host and belongs to the deployment. " +
			"A project-scoped credential gets 403 PROJECT_SCOPE_DEPLOYMENT, even for the named project. This " +
			"write appends no event. The settings row records who created it and when it last changed. Needs " +
			"the settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Going:     goingapi.Declared{Row: "Read the Legion daemon of", Words: map[string]string{"state_url": "state address"}, Example: "read the Legion daemon of WEB at https://legion.example.com/state"},
		Handler:   (&Server{Server: s}).putLegionSetting,
		Refusals:  slices.Concat(core.HandlerJSONBodyRefusals, []apicode.Refusal{legionStateURLInvalidRefusal, pathProjectMalformedRefusal, core.ProjectMissingRefusal}),
		Body:      routing.RequestBody{Kind: routing.BodyJSON, Type: putLegionSettingInput{}},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: legion.Settings{}},
		Scope:     routing.ScopeDeployment,
		Undecoded: true,
	}
})
