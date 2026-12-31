package going

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func GoingWriteRoute(method, pattern string) bool {
	return core.GoingWriteRoutes[[2]string{method, pattern}]
}
