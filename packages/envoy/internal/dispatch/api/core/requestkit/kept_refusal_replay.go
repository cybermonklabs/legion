package requestkit

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

func (s *Server) keepsOwnRefusals(route core.ApiRoute) bool {
	return route.RefusalFormForAPI().Problem() || s.BrokerRoutes[route.Method+" "+route.Pattern]
}
