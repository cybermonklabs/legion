package api

// broker_fixed_messages_test.go holds the fixed messages /api/v1 and /api/v2 answer a refusal of
// the secrets broker with (brokerFixedMessages, decision D1 and R2 of dispatch://INFRA-7638) to
// the codes the broker's calls declare.

import (
	"maps"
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
		if message := brokerFixedMessages[code]; message == "" {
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
