package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"
)

func (s *Server) keepsOwnRefusals(route core.ApiRoute) bool {
	return route.RefusalFormForAPI() == refusalform.V2Problem || s.BrokerRoutes[route.Method+" "+route.Pattern]
}
