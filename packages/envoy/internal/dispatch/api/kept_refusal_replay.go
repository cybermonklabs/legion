package api

import (
	"slices"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *server) mountBrokerReplays(routes []core.ApiRoute) map[string]bool {
	declared := map[string][]apicode.Code{}
	brokerRoutes := make(map[string]bool)
	for route := range core.AnsweringRoutes(routes) {
		if route.Version == core.ApiV2 && slices.Contains(route.Refusals, apiaccess.BrokerUnconfiguredRefusal) {
			row := route.RowAddress()
			declared[row.Method+" "+row.Pattern] =
				routeOwnRefusalCodes(mountedPolicy(*route), routeFactsOf(*route))
			brokerRoutes[route.Method+" "+route.Pattern] = true
		}
	}
	for route := range core.AnsweringRoutes(routes) {
		successorCodes, successorRelays := declared[route.Successor.Method+" "+route.Successor.Pattern]
		if !brokerRoutes[route.Method+" "+route.Pattern] && !(route.Version == core.ApiV1 && successorRelays) {
			continue
		}
		brokerRoutes[route.Method+" "+route.Pattern] = true
		codes := operationCodes(mountedPolicy(*route), routeFactsOf(*route))
		if route.Version == core.ApiV1 {
			codes = append(codes, successorCodes...)
		}
		route.Recovery.Keyed.Replay = apiaccess.Of(s.Server).BrokerReplay(codes, route.Recovery.Keyed.Replay)
	}
	return brokerRoutes
}
