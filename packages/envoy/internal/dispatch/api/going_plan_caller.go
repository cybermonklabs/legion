package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func goingWriteRoute(method, pattern string) bool {
	return core.GoingWriteRoutes[[2]string{method, pattern}]
}
