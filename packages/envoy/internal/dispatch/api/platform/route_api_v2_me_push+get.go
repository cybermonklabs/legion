package platform

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/push", Caller: core.CallerRule{Kind: core.CallerBrowserSignInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:       core.SightDeploymentForAPI,
		Description: "Read the public key for this deployment's push notifications, as a base64url uncompressed P-256 point, or null when push is off.",
		Handler:     (&Server{Server: s}).getPush,
		Resource:    "push", Kind: core.KindSingletonForAPI,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: pushPublicKeyAnswer{}},
		Read:        core.ReadNoHistory,
		RefusalForm: core.RefusalProblem,
	}
})
