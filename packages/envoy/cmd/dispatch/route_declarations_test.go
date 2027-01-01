package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

type printedDeclaration struct {
	Method              string `json:"method"`
	Path                string `json:"path"`
	NoRequestKey        *bool  `json:"no_request_key"`
	CallerIntrospection *bool  `json:"caller_introspection"`
	AnswersAsOf         *bool  `json:"answers_as_of"`
}

func routeDeclarations(t *testing.T) []printedDeclaration {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"route-declarations"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch route-declarations: exit %d, stderr %q", code, stderr.String())
	}
	var printed struct {
		Routes []printedDeclaration `json:"routes"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("read route declarations: %v", err)
	}
	for _, row := range printed.Routes {
		if row.NoRequestKey == nil || row.CallerIntrospection == nil || row.AnswersAsOf == nil {
			t.Fatalf("%s %s is printed without no_request_key, caller_introspection or answers_as_of", row.Method, row.Path)
		}
	}
	return printed.Routes
}

type v2IndexItem struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Kind   string `json:"kind"`
}

func v2RouteIndex(t *testing.T) []v2IndexItem {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"routes", "--version", "2"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch routes --version 2: exit %d, stderr %q", code, stderr.String())
	}
	var index struct {
		Items []v2IndexItem `json:"items"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &index); err != nil {
		t.Fatalf("read the /api/v2 route index: %v", err)
	}
	if len(index.Items) == 0 {
		t.Fatal("envoy-dispatch routes --version 2 lists no route")
	}
	return index.Items
}

func TestRouteDeclarationsListsTheRoutesOfGETAPIV2InItsOrder(t *testing.T) {
	t.Parallel()
	items := v2RouteIndex(t)
	want := make([]string, len(items))
	for i, item := range items {
		want[i] = item.Method + " " + item.Path
	}
	declarations := routeDeclarations(t)
	got := make([]string, len(declarations))
	for i, row := range declarations {
		got[i] = row.Method + " " + row.Path
	}
	if !slices.Equal(got, want) {
		t.Fatalf("route-declarations lists %q, want the routes of GET /api/v2 in its order, %q", got, want)
	}
}

// TestRouteDeclarationsMarkWhatEachRouteAnswers serves each printed route through its own chain and reads each
// mark from the answers: every limited token is let through on a caller-introspection route, a
// malformed as_of is refused as malformed only where the route answers as_of, and a limited token's
// refusal of a write names the invocation's steps only where the write takes a request key.
func TestRouteDeclarationsMarkWhatEachRouteAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	limited := []struct {
		token   string
		refusal apicode.Code
	}{
		{"results-only", apicode.ResultsOnlyToken},
		{"approve-only", apicode.ApproveOnlyToken},
		{"deploys-only", apicode.DeploysOnlyToken},
	}
	rig.Broker.Says("results-only", apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject))
	rig.Broker.Says("approve-only", apitest.ApproveOnlyAnswer(caller.Jkt))
	rig.Broker.Says("deploys-only", apitest.DeploysOnlyToken(caller.Jkt))
	rig.Broker.Says("person", apitest.PersonScopedTokenAnswer(caller.Jkt))
	served := map[string]core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		served[route.Method+" "+route.Pattern] = route
	}
	kinds := map[string]string{}
	for _, item := range v2RouteIndex(t) {
		kinds[item.Method+" "+item.Path] = item.Kind
	}
	serve := func(route core.ApiRouteForTest, token, query string, header http.Header) (*httptest.ResponseRecorder, int) {
		t.Helper()
		recorder := &apitest.CutRecorder{}
		route.Handler = recorder.Handler
		request := caller.Presenting(t, route.Method, testserver.ReadOnlyProbePath(route.Pattern)+query, token, testserver.RouteProbePayload(route))
		for name, values := range header {
			request.Header[name] = values
		}
		mux := http.NewServeMux()
		mux.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(rig.Served, route))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response, len(recorder.Runs)
	}
	refused := func(response *httptest.ResponseRecorder, status int, codes ...apicode.Code) bool {
		code := apitest.GateRefusalOf(response).Code
		return response.Code == status && slices.ContainsFunc(codes, func(want apicode.Code) bool { return apitest.AnswersCode(code, want) })
	}
	asOf := "?" + url.Values{core.AsOfParameterForTest: {apitest.MalformedAsOf}}.Encode()

	declarations := routeDeclarations(t)
	var introspecting, answering, gateAlone, keyed, unkeyed int
	for index, row := range declarations {
		name := row.Method + " " + row.Path
		route, held := served[name]
		if !held {
			t.Errorf("route-declarations prints %s, which the server does not serve", name)
			continue
		}
		write := row.Method != http.MethodGet
		admitted, judged, takesKey := 0, false, false
		for _, token := range limited {
			header := http.Header{}
			if write {
				header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("route-declarations-%s-%d", token.token, index))
				header.Set(contracts.DispatchInvocationIDHeader, "route-declarations")
				header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
			}
			response, _ := serve(route, token.token, "", header)
			if !refused(response, http.StatusForbidden, token.refusal) {
				admitted++
				continue
			}
			if write && !judged {
				var members map[string]json.RawMessage
				if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
					t.Fatalf("%s refused %s with a body that is no JSON object: %v: %s", name, token.token, err, response.Body)
				}
				form := apirefusal.V2
				if apirefusal.IsProblem(response.Header()) {
					form = apirefusal.V2Problem
				}
				_, takesKey = members[apirefusal.InvocationStepsMember(form)]
				judged = true
			}
		}
		if introspects := admitted == len(limited); introspects != *row.CallerIntrospection {
			t.Errorf("%s let %d of the %d limited tokens through, and route-declarations prints caller_introspection=%t", name, admitted, len(limited), *row.CallerIntrospection)
		} else if introspects {
			introspecting++
		}

		response, _ := serve(route, "person", asOf, nil)
		answers, told := refused(response, http.StatusBadRequest, apicode.InvalidAsOf), refused(response, http.StatusBadRequest, apicode.InvalidAsOf, apicode.AsOfNotServed, apicode.QueryKeyUnknown)
		if !told {
			recorder, gated := &apitest.CutRecorder{}, httptest.NewRecorder()
			request := core.AdmitCaller(httptest.NewRequest(route.Method, testserver.ReadOnlyProbePath(route.Pattern)+asOf, nil), core.ResolvedCaller{Human: true})
			api.ServerAsOfGateForTest(rig.Served, route, recorder.Handler)(gated, request)
			answers = refused(gated, http.StatusBadRequest, apicode.InvalidAsOf)
			if !answers && !refused(gated, http.StatusBadRequest, apicode.AsOfNotServed) && len(recorder.Runs) != 1 {
				t.Errorf("%s answered a person's malformed as_of %d %s through its chain and %d %s through its as_of gate alone, neither of which says whether it answers as_of",
					name, response.Code, strings.TrimSpace(response.Body.String()), gated.Code, strings.TrimSpace(gated.Body.String()))
				continue
			}
			gateAlone++
		}
		if answers != *row.AnswersAsOf {
			t.Errorf("%s answered a malformed as_of %d %s, and route-declarations prints answers_as_of=%t", name, response.Code, strings.TrimSpace(response.Body.String()), *row.AnswersAsOf)
		} else if answers {
			answering++
		}

		if !write {
			if *row.NoRequestKey {
				t.Errorf("%s is no write, and route-declarations prints no_request_key=true", name)
			}
			continue
		}
		if kinds[name] == "" && !*row.NoRequestKey {
			continue
		}
		if !judged {
			response, runs := serve(route, "person", "", http.Header{contracts.IdempotencyKeyHeader: {strings.Repeat("k", contracts.IdempotencyKeyMax+1)}})
			switch {
			case refused(response, http.StatusBadRequest, apicode.KeyInvalid):
				takesKey = true
			case runs != 1:
				t.Errorf("%s answered a malformed %s %d %s without running its handler, and no limited token was refused there, so nothing says whether it takes a key",
					name, contracts.IdempotencyKeyHeader, response.Code, strings.TrimSpace(response.Body.String()))
				continue
			}
		}
		if takesKey == *row.NoRequestKey {
			t.Errorf("%s takes a request key: %t, and route-declarations prints no_request_key=%t", name, takesKey, *row.NoRequestKey)
		} else if takesKey {
			keyed++
		} else {
			unkeyed++
		}
	}
	if introspecting == 0 || answering == 0 || keyed == 0 || unkeyed == 0 {
		t.Fatalf("of %d printed routes, %d let every limited token through, %d answer as_of, %d writes take a key and %d take none; want some of each",
			len(declarations), introspecting, answering, keyed, unkeyed)
	}
	t.Logf("%d printed routes: %d caller-introspection, %d answering as_of (%d told by the as_of gate alone), %d keyed and %d unkeyed writes",
		len(declarations), introspecting, answering, gateAlone, keyed, unkeyed)
}

func TestRouteDeclarationsRefusesAnArgument(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(t.Context(), []string{"route-declarations", "extra"}, envGetter(nil), &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `"extra"`) {
		t.Errorf("envoy-dispatch route-declarations extra: exit %d, stdout %q, stderr %q; want exit 2 naming the argument", code, stdout.String(), stderr.String())
	}
}
