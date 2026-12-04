package api

// broker_fixed_messages_test.go holds the fixed messages /api/v1 and /api/v2 answer a refusal of
// the secrets broker with (brokerFixedMessages, decision D1 and R2 of dispatch://INFRA-7638) to
// the codes the broker's calls declare, and the list of routes that relay such a refusal
// (brokerRelayRoutes) to the routes themselves.

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Every code a brokerCall declares has a fixed message, so no refusal of the broker is answered
// with the broker's own words and none is answered with an empty message: the code of each call's
// Refusals, of brokerAccountRefusals, which every call makes, and of each call's Missing.
func TestEveryDeclaredBrokerCodeHasAFixedMessage(t *testing.T) {
	t.Parallel()
	declared := make(map[apicode.Code]bool)
	for _, call := range brokerCalls {
		for _, refusal := range call.Refusals {
			declared[refusal.Code] = true
		}
		if !call.Missing.Code.IsZero() {
			declared[call.Missing.Code] = true
		}
	}
	for _, account := range brokerAccountRefusals {
		declared[account.Refusal.Code] = true
	}
	for _, code := range slices.SortedFunc(maps.Keys(declared), func(a, b apicode.Code) int {
		return strings.Compare(a.String(), b.String())
	}) {
		if message := brokerFixedMessage(code); message == "" {
			t.Errorf("the broker code %s has no fixed message in brokerFixedMessages", code)
		} else if strings.Contains(message, "broker returned") {
			t.Errorf("the fixed message of %s reads like an error's text: %q", code, message)
		}
	}
	for code := range brokerFixedMessages {
		if !declared[code] {
			t.Errorf("brokerFixedMessages holds %s, which no brokerCall declares", code)
		}
	}
	t.Run("the calls of every /api/v2 credential route are listed", func(t *testing.T) {
		for _, calls := range v2BrokerCalls {
			for _, call := range calls {
				if !slices.ContainsFunc(brokerCalls, func(listed brokerCall) bool { return slices.Equal(listed.Routes, call.Routes) }) {
					t.Errorf("brokerCalls does not hold the call of %q", call.Routes)
				}
			}
		}
	})
}

// brokerRelayRoutes holds exactly the routes whose handler relays a refusal of the secrets broker:
// the /api/v2 rows that declare the broker's own refusals, and the /api/v1 routes they succeed. A
// kept refusal of one of them is replayed under the broker's rule (replayedBrokerRefusal), so a
// route left out would replay the broker's own words.
func TestEveryBrokerRelayRouteIsListed(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{TestHooksEnabled: true}}
	mounted := served.routes()
	relaying := make(map[string]bool)
	for _, route := range servedAt(apiV2, mounted) {
		if !slices.Contains(route.Refusals, brokerUnconfiguredRefusal) {
			continue
		}
		relaying[route.Method+" "+route.Pattern] = true
	}
	for _, route := range servedAt(apiV1, mounted) {
		if route.Successor.Pattern == "" {
			continue
		}
		if relaying[route.Successor.Method+" /api/v2"+route.Successor.Pattern] {
			relaying[route.Method+" "+route.Pattern] = true
		}
	}
	if listed, found := slices.Sorted(maps.Keys(brokerRelayRoutes)), slices.Sorted(maps.Keys(relaying)); !slices.Equal(listed, found) {
		t.Fatalf("brokerRelayRoutes lists %q, and the routes that relay the broker are %q", listed, found)
	}
	if isBrokerRelayRoute(http.MethodPost + " /api/v1/issues") {
		t.Error("POST /api/v1/issues reads as a broker relay")
	}
}
