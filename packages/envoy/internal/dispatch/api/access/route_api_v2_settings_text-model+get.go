package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/settings/text-model", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightDeployment,
		Read:  s.DeclaredRead("GET /api/v1/going/capability"),
		Description: "Whether the command bar's card can be answered here, only when both the answer model and the decision model are set: " +
			"{model_configured} and nothing else, so no " +
			"endpoint, deployment name or credential can appear in it. Any caller Dispatch admits reads it, a pod's own " +
			"agent token included.",
		Handler:  (&Server{Server: s}).getTextModelSetting,
		Resource: "text-model", Kind: routing.KindSingleton,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: textModelSetting{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
