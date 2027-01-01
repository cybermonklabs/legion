package legion

import (
	"net/http"

	legionwire "github.com/cybermonklabs/legion/packages/envoy/dispatchwire/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/controller", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Read the current Legion controller record for this project. Status_session identifies the registered controller for status writes. " +
			"Session identifies the controller for P0 writes. Either can be null when no session holds that authority. " +
			"Written_at is the time session last changed, or null if it has never changed. " +
			"Revision is the highest accepted daemon revision, or null before the first publication. A manual clear does not change it. " +
			"A missing or invisible project is 404 PROJECT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getProjectController,
		Read:     core.ReadNoHistory,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: legionwire.ProjectControllerRecord{}},
		Resource: "controller", Kind: core.KindSingletonForAPI,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
