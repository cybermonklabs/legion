package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/comments",
	Auth:    authAny,
	Recovery: func(s *server) recoveryRoute {
		return bindRecoveryRoute(recoveryHandle[commentRecovery]{server: s}, s.createComment, s.replayComment, nil)
	},
	Successor:  successorIs(http.MethodPost, "/issues/{key}/comments"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: commentWriteResponse{}, Request: commentInput{}, Advice: writeAdvice{},
	},
})
