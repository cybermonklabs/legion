package requestkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func (s *Server) keepsOwnRefusals(route core.ApiRoute) bool {
	return route.RefusalFormForAPI() == apirefusal.V2Problem || s.BrokerRoutes[route.Method+" "+route.Pattern]
}
