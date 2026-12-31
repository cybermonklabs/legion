package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/settings/text-model", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightDeploymentForAPI,
		Read:  s.DeclaredRead("GET /api/v1/going/capability"),
		Description: "Whether this deployment has a text model configured: {model_configured} and nothing else, so no " +
			"endpoint, deployment name or credential can appear in it. Any caller Dispatch admits reads it, a pod's own " +
			"agent token included.",
		Handler:  (&Server{Server: s}).getTextModelSetting,
		Resource: "text-model", Kind: core.KindSingletonForAPI,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: textModelSetting{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
