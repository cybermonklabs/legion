package api

import (
	"net/http"
)

type untaggedHookAnswer struct {
	OK bool `json:"ok"`
}

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/_test/untagged",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightDeployment,
	Description: "Test hook: the control of a hook route file with no build tag.",
	Handler: func(_ *server, w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, untaggedHookAnswer{OK: true})
	},
	TestHook: true,
	Read:     readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:    routeShape{Status: http.StatusOK, Response: untaggedHookAnswer{}},
})
