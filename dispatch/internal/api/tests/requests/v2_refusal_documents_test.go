//go:build testhooks

package requests_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/refusalform"
)

// TestTheV2GuardHoldsEachRoutesRefusalToItsDocument: the guard the test binary puts around
// every /api/v2 route (heldV2Answers) keeps each refusal body a route or a test hook
// answers, and the check that ends the run (takeHeldV2Refusals) fails on a body that holds to no
// schema the route's operation declares at its status, naming the route, its status and its code,
// and passes a body that holds to one. A hook's body is held to the hooks' own document. A body of
// a route that no document has is not held: the report lists the route, and the run passes.
// Each probe route is a copy at a path of its own that only this test's documents have, and the
// test takes the probes' bodies back so the run's own check never sees them.
func TestTheV2GuardHoldsEachRoutesRefusalToItsDocument(t *testing.T) {
	t.Parallel()
	routes := api.OpenAPIRoutesForTest(core.ApiV2ForTest)
	index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return core.ApiRouteDecodedForTest(route) && route.Method == http.MethodGet && !strings.Contains(route.Pattern, "{")
	})
	if index < 0 {
		t.Fatal("the /api/v2 table has no bound GET row without a path parameter to copy")
	}
	decoded, unkeyed := routes[index], routes[index]
	decoded.Pattern = "/api/v2/refusal-guard-probe"
	unkeyed.Pattern, unkeyed.Undecoded, unkeyed.Query = "/api/v2/refusal-guard-probe-undecoded", true, nil
	rendered, err := api.RenderV2OpenAPIDocumentForTest([]core.ApiRouteForTest{decoded, unkeyed}, false)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := testserver.TourContractOf("https://dispatch.test/refusal-guard-probe.json", rendered)
	if err != nil {
		t.Fatal(err)
	}
	hooked := api.ServerRoutesForTest(api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))
	index = slices.IndexFunc(hooked, func(route core.ApiRouteForTest) bool {
		return route.TestHook.Marked() && route.Version == core.ApiV2ForTest && route.Method == http.MethodGet && !strings.Contains(route.Pattern, "{")
	})
	if index < 0 {
		t.Fatal("no test hook is a GET under /api/v2 without a path parameter to copy")
	}
	hook, undocumented := hooked[index], decoded
	hook.Pattern, undocumented.Pattern = "/api/v2/_test/refusal-guard-probe", "/api/v2/refusal-guard-probe-undocumented"
	hooks, err := testserver.TourContractOf("https://dispatch.test/refusal-guard-hook-probe.json", testserver.CommittedOpenAPIAt(t, api.OpenAPITestHooksDocumentPath))
	if err != nil {
		t.Fatal(err)
	}
	paths := hooks.Document["paths"].(map[string]any)
	paths[hook.Pattern] = paths[hooked[index].Pattern]
	const malformed = `{"code":"INTERNAL","error":"the probe's malformed refusal","undeclared":true}`
	answer := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("body") == "malformed" {
			w.Header().Set("Content-Type", r.URL.Query().Get("type"))
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(malformed))
			return
		}
		core.WriteErrorForTest(w, r, apicode.InternalError, "the probe's own fault")
	}
	load := func(document string) (*testserver.TourContract, error) {
		if document == api.OpenAPITestHooksDocumentPath {
			return hooks, nil
		}
		return contract, nil
	}
	for _, probe := range []struct {
		route        core.ApiRouteForTest
		contentType  string
		undocumented bool
	}{{decoded, refusalform.ProblemContentType, false}, {unkeyed, refusalform.ProblemContentType, false}, {hook, "application/json", false}, {undocumented, refusalform.ProblemContentType, true}} {
		route := probe.route
		served := api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, answer)
		for _, body := range []string{"malformed", "well-formed"} {
			query := url.Values{"body": {body}, "type": {probe.contentType}}
			served(httptest.NewRecorder(), httptest.NewRequest(route.Method, route.Pattern+"?"+query.Encode(), nil))
		}
		held := testserver.TakeHeldV2RefusalsOf(route.Method, route.Pattern)
		if len(held) != 2 {
			t.Fatalf("the guard kept %d bodies of %s, want its two", len(held), route.Pattern)
		}
		for refusal, count := range held {
			kept := map[testserver.HeldV2Refusal]int{refusal: count}
			report, failed := testserver.HeldV2Report(kept, load)
			if probe.undocumented {
				if failed || !strings.Contains(report, "no document has it: "+route.Method+" "+route.Pattern) {
					t.Errorf("the guard's check of %s, which no document has, failed=%t, want a pass that lists it:\n%s", refusal.Body, failed, report)
				}
				continue
			}
			named := fmt.Sprintf("%s %s %d INTERNAL", route.Method, route.Pattern, http.StatusInternalServerError)
			switch {
			case refusal.Body == malformed && (!failed || !strings.Contains(report, named)):
				t.Errorf("the guard's check of the malformed refusal failed=%t, want a failure naming %q:\n%s", failed, named, report)
			case refusal.Body != malformed && failed:
				t.Errorf("the guard's check of the well-formed refusal %s of %s failed:\n%s", refusal.Body, route.Pattern, report)
			}
		}
	}
}

// Controls: a policy that leaves out the rows marked Undecoded, and a document without one operation, each
// fail on the rows they no longer read.
func TestTheTwoRefusalChecksReadEveryV2Row(t *testing.T) {
	t.Parallel()
	documents := map[string]map[string]any{}
	for _, path := range []string{api.OpenAPIV2DocumentPath, api.OpenAPIInternalDocumentPath, api.OpenAPITestHooksDocumentPath} {
		var document map[string]any
		if err := json.Unmarshal(testserver.CommittedOpenAPIAt(t, path), &document); err != nil {
			t.Fatalf("read the committed %s: %v", path, err)
		}
		documents[path] = document
	}
	ofV2 := func(route core.ApiRouteForTest) bool {
		return route.Version == core.ApiV2ForTest && !testserver.MadeUp(route)
	}
	visits := apptest.VisitsOf(t, true, ofV2)
	read := map[string]int{}
	for _, route := range apptest.Table(true) {
		if !ofV2(route) {
			continue
		}
		kind := "decoded"
		switch {
		case route.TestHook.Marked():
			kind = "test hook"
		case route.Undecoded:
			kind = "undecoded"
		}
		read[kind]++
		policy := api.RouteRefusalPolicyForTest(route)
		if codes := policy != nil; codes == route.TestHook.Marked() {
			t.Errorf("%s %s, a %s row: the check of the codes reads it=%t; want every row but a test hook, which declares none", route.Method, route.Pattern, kind, codes)
		}
		document := testserver.OpenAPIPathOf(route)
		operation := apitest.OpenAPIAt(documents[document], "paths", route.Pattern, strings.ToLower(route.Method))
		if (document == api.OpenAPITestHooksDocumentPath) != route.TestHook.Marked() || operation["responses"] == nil {
			t.Errorf("%s %s, a %s row: %s, the document that the check of the bodies holds it to, has no operation of it", route.Method, route.Pattern, kind, document)
		}
		if _, listed := operation["x-refusal-codes"]; listed == route.TestHook.Marked() {
			t.Errorf("%s %s, a %s row: its operation lists the codes it answers=%t; want every operation but a test hook's to list them", route.Method, route.Pattern, kind, listed)
		}
		visits.Add(route)
	}
	for _, kind := range []string{"decoded", "undecoded", "test hook"} {
		if read[kind] == 0 {
			t.Errorf("the table has no %s row under /api/v2, so this test read none", kind)
		}
	}
	t.Logf("rows read: %v", read)
}
