package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/limit-set", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:       routing.SightDeployment,
		Read:        s.DeclaredRead("GET /api/v1/limits"),
		Description: "The bounds a write is held to, each read from the constant that enforces it: " + LimitSetText + ".",
		Handler:     (&Server{Server: s}).getLimitSet,
		Resource:    "limit-set", Kind: routing.KindSingleton,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: model.DispatchLimitSet{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal},
	}
})
