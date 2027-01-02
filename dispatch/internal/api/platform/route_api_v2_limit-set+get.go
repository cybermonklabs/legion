package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/limit-set", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:       routing.SightDeployment,
		Read:        s.DeclaredRead("GET /api/v1/limits"),
		Description: "The bounds a write is held to, each read from the constant that enforces it.",
		Handler:     (&Server{Server: s}).getLimitSet,
		Resource:    "limit-set", Kind: routing.KindSingleton,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: model.DispatchLimitSet{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal},
	}
})
