package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/limit-set", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightDeploymentForAPI,
		Read:        s.DeclaredRead("GET /api/v1/limits"),
		Description: "The bounds a write is held to, each read from the constant that enforces it: " + LimitSetText + ".",
		Handler:     (&Server{Server: s}).getLimitSet,
		Resource:    "limit-set", Kind: core.KindSingletonForAPI,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: model.DispatchLimitSet{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal},
	}
})
