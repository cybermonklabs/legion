package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion/fence", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Read:  core.ReadNoHistory,
		Sight: core.SightPathForAPI,
		Description: "The Legion fence of the project its path names, {project, epoch, raised_at, raised_by}: the " +
			"highest epoch a leader of the project's Legion daemon raised it to (PUT /projects/{key}/legion/fence), " +
			"when that raise wrote it, holding the gate, just before its commit, and the session that made it; epoch 0 " +
			"with raised_at and raised_by null where " +
			"no raise set it. A write of the daemon whose Legion-Epoch is below it, or that names none once it is " +
			"above 0, is refused 409 STALE_EPOCH. 404 PROJECT_NOT_FOUND for a project that does not exist and, one " +
			"answer for both, for a private project the caller does not see: its person neither owns it nor is on its " +
			"access list, or it is an agent's credential that does not list it.",
		Handler:  requestkit.Of((&Server{Server: s}).Server).GetLegionFence,
		Resource: "fence", Kind: core.KindSingletonForAPI,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: requestkit.LegionFenceAnswer{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
	}
})
