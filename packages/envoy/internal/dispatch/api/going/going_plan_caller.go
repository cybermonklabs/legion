package going

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func GoingWriteRoute(method, pattern string) bool {
	return core.GoingWriteRoutes[[2]string{method, pattern}]
}
