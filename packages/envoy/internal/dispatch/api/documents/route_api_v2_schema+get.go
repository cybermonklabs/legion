package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/schema", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightDeployment,
		Read:  core.ReadNoHistory,
		Description: "What a write to this server may hold, in one answer: version, nodes, marks and types, the typed document block schema " +
			"this process installed; lens_kinds, the lens catalogue by id, each kind with its address, its words and its sources; and limits, " +
			"the bounds a write is held to. lens_kinds is read from the store on every request, so a new lens kind needs no restart and " +
			"does not move version. Dispatch-Trees: 1 adds words_tree to each lens kind, and standard_tree and " +
			"reference_tree to each of its sources. The members of limits are " + platform.LimitSetText + ".",
		Handler:  (&Server{Server: s}).getSchema,
		Resource: "schema", Kind: routing.KindSingleton,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: schemaRead{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal},
	}
})
