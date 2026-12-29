package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/text-model", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightDeployment,
		Read:  s.declaredRead("GET /api/v1/going/capability"),
		Description: "Whether this deployment has a text model configured: {model_configured} and nothing else, so no " +
			"endpoint, deployment name or credential can appear in it. Any caller Dispatch admits reads it, a pod's own " +
			"agent token included.",
		Handler:  s.getTextModelSetting,
		Resource: "text-model", Kind: kindSingleton,
		Shape:       routeShape{Status: http.StatusOK, Response: textModelSetting{}},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal},
		RefusalForm: RefusalProblem,
	}
})
