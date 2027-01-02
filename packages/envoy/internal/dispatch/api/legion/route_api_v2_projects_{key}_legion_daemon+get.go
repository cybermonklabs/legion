package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion/daemon", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "Read the project's saved Legion daemon address, who first set it, and when it was last written. " +
			"Returns null when no address is saved or the daemon has answered a whole-state request through Dispatch. " +
			"During rollout, Dispatch keeps saved addresses for older daemon releases and compatible rollbacks. " +
			"An invalid project key returns 400 INVALID_PROJECT. A missing project returns 404 PROJECT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getLegionSetting,
		Refusals: []apicode.Refusal{pathProjectMalformedRefusal, core.ProjectMissingRefusal},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: legion.Settings{},
			Nullable: true,
		},
		Undecoded: true,
	}
})
