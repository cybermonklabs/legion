package api

import (
	"slices"

	"strings"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *server) mountBrokerReplays(routes []core.ApiRoute) map[string]bool {
	declared := map[string][]apicode.Code{}
	brokerRoutes := make(map[string]bool)
	for _, route := range routes {
		if route.Version == core.ApiV2 && slices.Contains(route.Refusals, apiaccess.BrokerUnconfiguredRefusal) {
			declared[route.Method+" "+strings.TrimPrefix(route.Pattern, core.VersionPrefix(core.ApiV2))] =
				routeOwnRefusalCodes(mountedPolicy(route), routeFactsOf(route))
			brokerRoutes[route.Method+" "+route.Pattern] = true
		}
	}
	for index := range routes {
		route := &routes[index]
		successorCodes, successorRelays := declared[route.Successor.Method+" "+route.Successor.Pattern]
		if !brokerRoutes[route.Method+" "+route.Pattern] && !(route.Version == core.ApiV1 && successorRelays) {
			continue
		}
		brokerRoutes[route.Method+" "+route.Pattern] = true
		codes := operationCodes(mountedPolicy(*route), routeFactsOf(*route))
		if route.Version == core.ApiV1 {
			codes = append(codes, successorCodes...)
		}
		route.Replay = apiaccess.Of(s.Server).BrokerReplay(codes, route.Replay)
	}
	return brokerRoutes
}
