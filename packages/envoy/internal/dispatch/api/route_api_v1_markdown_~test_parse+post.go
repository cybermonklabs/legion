package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/markdown/_test/parse",
	Auth:        authAny,
	Description: "Test hook: {markdown} answers {doc}, the tree this build's parse makes of markdown, before an upload takes its anchor marks and server-owned attributes off. A text the parse refuses is refused with the status and code an upload of it gets.",
	Handler:     (*server).parseHook,
	TestHook:    true,
	WriteClass:  scopeNoWrite,
	Shape:       routeShape{Status: http.StatusOK, Response: parseHookResponse{}, Request: parseHookInput{}},
})
