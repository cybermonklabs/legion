//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
		if rule.Where.In == routing.PartHeader {
			return nil
		}
		if route.Body.Kind == routing.BodyJSON && rule.Where.In == core.PartBodyForTest && rule.Value != "" {
			encoded, err := json.Marshal(map[string]string{rule.Where.Name: rule.Value})
			if err != nil {
				t.Fatalf("%s %s: encode the body of its rule %s: %v", route.Method, route.Pattern, rule, err)
			}
			return encoded
		}
		member := requestkit.UnionMemberForTest(route.Body)
		if _, named := route.Body.Arms[rule.Value]; rule.Where.In != core.PartBodyForTest || member == "" || rule.Where.Name != member || !named {
			t.Fatalf("%s %s: its rule %s needs %s, and the walk probes only a rule on a value of a body's member",
				route.Method, route.Pattern, rule, model.ScopeApprove)
		}
		return UnionArmBody(t, route, rule.Value)
	}
	t.Fatalf("%s %s names %s on no scope and no rule", route.Method, route.Pattern, model.ScopeApprove)
	return nil
}

// PresentApproveProbe puts on request the headers that a rule of route on a header needs approve for.
func PresentApproveProbe(request *http.Request, route core.ApiRouteForTest) *http.Request {
	for _, rule := range route.Authorities {
		if rule.Where.In == routing.PartHeader && !rule.Absent && slices.Contains(rule.Scopes, model.ScopeApprove) {
			request.Header.Set(rule.Where.Name, "ABCD-2345")
		}
	}
	return request
}

// StateBodies holds a body for each state that a request to route can name: an arm of its union, or a value
// that the state of its plain body lists.
func StateBodies(t *testing.T, route core.ApiRouteForTest) map[string]json.RawMessage {
	t.Helper()
	bodies := map[string]json.RawMessage{}
	for arm := range route.Body.Arms {
		bodies[arm] = UnionArmBody(t, route, arm)
	}
	if route.Body.Kind != routing.BodyJSON {
		return bodies
	}
	typ := reflect.TypeOf(route.Body.Type)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	for _, field := range reflect.VisibleFields(typ) {
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "state" {
			continue
		}
		for state := range strings.SplitSeq(field.Tag.Get("enum"), ",") {
			bodies[state] = json.RawMessage(`{"state":"` + state + `"}`)
		}
	}
	return bodies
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
