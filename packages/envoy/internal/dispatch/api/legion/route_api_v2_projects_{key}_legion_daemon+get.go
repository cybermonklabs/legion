package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion/daemon", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: "The Legion daemon this project's state is read from, with the actor that first named it and when it was last written; null when the project names none. With NATS, Dispatch records the state events that daemon publishes, and reads its `GET /legion/v1/state` whole only where the events cannot carry the state. No route lists every project's daemon: a page that shows them all reads each project's. 400 INVALID_PROJECT for a key that is not a project key, 404 PROJECT_NOT_FOUND for a project that does not exist." +
			" No route lists every project's daemon: Dispatch serves one read across projects, and this is not it, " +
			"so the Legion section of the Settings page reads each project's daemon separately.",
		Handler:  (&Server{Server: s}).getLegionSetting,
		Refusals: []apicode.Refusal{pathProjectMalformedRefusal, core.ProjectMissingRefusal},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: legion.Settings{},
			Nullable: true,
		},
		Undecoded: true,
	}
})
