//go:build testhooks

package testserver

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func NamesApprove(route core.ApiRouteForTest) bool {
	return slices.Contains(requestkit.CallerRuleScopesForTest(route.Caller), model.ScopeApprove) || slices.ContainsFunc(route.Authorities, func(rule core.AuthorityRuleForTest) bool {
		return slices.Contains(rule.Scopes, model.ScopeApprove)
	})
}

func ApproveRows(served *api.ServerForTest) []core.ApiRouteForTest {
	var rows []core.ApiRouteForTest
	for _, route := range core.RoutesAndEntries(ServedRoutes(served)) {
		if NamesApprove(route) {
			rows = append(rows, route)
		}
	}
	return rows
}

func ApproveProbeBody(t *testing.T, route core.ApiRouteForTest) json.RawMessage {
	t.Helper()
	if slices.Contains(requestkit.CallerRuleScopesForTest(route.Caller), model.ScopeApprove) {
		return json.RawMessage(RouteProbeBody(route))
	}
	for _, rule := range route.Authorities {
		if !slices.Contains(rule.Scopes, model.ScopeApprove) {
			continue
		}
		member := requestkit.UnionMemberForTest(route.Body)
		if rule.Where.In == core.PartBodyForTest && member == "" && rule.Value != "" {
			return json.RawMessage(fmt.Sprintf(`{%q: %q}`, rule.Where.Name, rule.Value))
		}
		if _, named := route.Body.Arms[rule.Value]; rule.Where.In != core.PartBodyForTest || member == "" || rule.Where.Name != member || !named {
			t.Fatalf("%s %s: its rule %s needs %s, and the walk probes only a rule on an arm of a union or on a value of a body's member",
				route.Method, route.Pattern, rule, model.ScopeApprove)
		}
		return UnionArmBody(t, route, rule.Value)
	}
	t.Fatalf("%s %s names %s on no scope and no rule", route.Method, route.Pattern, model.ScopeApprove)
	return nil
}

func UnionArmBody(t *testing.T, route core.ApiRouteForTest, arm string) json.RawMessage {
	t.Helper()
	members := map[string]any{}
	written, err := json.Marshal(reflect.Zero(route.Body.Arms[arm]).Interface())
	if err == nil {
		err = json.Unmarshal(written, &members)
	}
	if err != nil {
		t.Fatalf("%s %s: the arm %s writes no JSON object: %v", route.Method, route.Pattern, arm, err)
	}
	members[requestkit.UnionMemberForTest(route.Body)] = arm
	encoded, err := json.Marshal(members)
	if err != nil {
		t.Fatalf("%s %s: encode the arm %s: %v", route.Method, route.Pattern, arm, err)
	}
	return encoded
}

func NewCredentialRelayRig(t *testing.T, register RegisterServer) (*apitest.FakeBrokerRig, *BrokerTokenRig) {
	t.Helper()
	credentials := apitest.NewFakeBrokerRig(t)
	return credentials, NewBrokerTokenRigOn(t, TestServerOptions{AgentSecretsURL: credentials.Server.URL, Admins: []string{apitest.BrokerTestPerson}, Register: register})
}
