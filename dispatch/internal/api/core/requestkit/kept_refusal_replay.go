package requestkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/refusalform"
)

func (s *Server) keepsOwnRefusals(route core.ApiRoute) bool {
	return route.RefusalFormForAPI() == refusalform.V2Problem || s.BrokerRoutes[route.Method+" "+route.Pattern]
}
