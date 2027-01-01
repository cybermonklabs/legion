package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/push", Caller: routing.Caller{Kind: routing.CallerBrowserSignIn}, Versions: routing.OnlyV2,
		Sight:       routing.SightDeployment,
		Description: "Read the public key for this deployment's push notifications, as a base64url uncompressed P-256 point, or null when push is off.",
		Handler:     (&Server{Server: s}).getPush,
		Resource:    "push", Kind: routing.KindSingleton,
		Shape: core.RouteShape{Status: http.StatusOK, Response: pushPublicKeyAnswer{}},
		Read:  core.ReadNoHistory,
	}
})
