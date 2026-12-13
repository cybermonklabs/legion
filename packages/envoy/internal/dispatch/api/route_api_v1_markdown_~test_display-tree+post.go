package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/markdown/_test/display-tree",
	Auth:        authAny,
	Description: "Test hook: {markdown, soft_breaks} answers the display tree the server's engine reads markdown into as a body, with each soft break read as soft_breaks says: space, as every body is read, or line, as the live view of an agent's turn reads it.",
	Handler:     (*server).displayTreeHook,
	TestHook:    true,
	WriteClass:  scopeNoWrite,
	Shape:       routeShape{Status: http.StatusOK, Response: displayTreeHookResponse{}, Request: displayTreeHookInput{}},
})
