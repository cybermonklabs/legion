// going_catalogue_test.go holds the catalogue to the tool specs it is built from and to the
// route table it is served beside: every row a tool names is a write of that table.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func withThrowawayToolRoutes(t *testing.T, tool string, rows ...goingToolRoute) {
	t.Helper()
	if _, held := goingToolRoutes[tool]; held {
		t.Fatalf("%q already names rows; name a tool the catalogue does not hold", tool)
	}
	goingToolRoutes[tool] = rows
	testcleanup.Add(t, func() { delete(goingToolRoutes, tool) })
}

func servedRef(t *testing.T, routes []apiRoute, name string) RouteRef {
	t.Helper()
	for _, route := range routes {
		if route.Method+" "+route.Pattern == name {
			return route.ref
		}
	}
	t.Fatalf("the table serves no %s", name)
	return RouteRef{}
}

func goingRowName(routes []apiRoute, version apiVersion, row goingToolRoute) string {
	for _, route := range routes {
		if route.ref == row.Route && route.Version == version {
			return route.Method + " " + route.Pattern
		}
	}
	return ""
}

//nolint:paralleltest // it adds a tool's rows to goingToolRoutes (withThrowawayToolRoutes), the table every server of the package reads at Register.
func TestTheCatalogueIsTheDispatchToolsThatWrite(t *testing.T) {
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	t.Run("a tool naming a route the table does not serve fails the build", func(t *testing.T) {
		withThrowawayToolRoutes(t, "dispatch_whoami", goingToolRoute{Path: map[string]string{"id": "widget"}})
		_, err := buildGoingCatalogue(routes, apiV1)
		if err == nil || !strings.Contains(err.Error(), "dispatch_whoami: its row 1 names no route the table serves at /api/v1") {
			t.Fatalf("the build answered %v, want the row named as naming no route of the table", err)
		}
	})

	t.Run("a tool naming a read row fails the build", func(t *testing.T) {
		withThrowawayToolRoutes(t, "dispatch_whoami", goingToolRoute{
			Route: servedRef(t, routes, "GET /api/v1/projects"), Path: map[string]string{},
		})
		_, err := buildGoingCatalogue(routes, apiV1)
		if err == nil || !strings.Contains(err.Error(), "dispatch_whoami: GET /api/v1/projects is no write of the route table") {
			t.Fatalf("the build answered %v, want the row named as no write", err)
		}
	})

	t.Run("rows named for a tool that does not exist fail the build", func(t *testing.T) {
		withThrowawayToolRoutes(t, "dispatch_paint_widget", goingToolRoute{
			Route: servedRef(t, routes, "POST /api/v1/projects"), Path: map[string]string{},
		})
		_, err := buildGoingCatalogue(routes, apiV1)
		if err == nil || !strings.Contains(err.Error(), "dispatch_paint_widget: no dispatch tool of that name") {
			t.Fatalf("the build answered %v, want the tool name refused", err)
		}
	})

	t.Run("a placeholder no argument of the tool fills fails the build", func(t *testing.T) {
		withThrowawayToolRoutes(t, "dispatch_whoami", goingToolRoute{
			Route: servedRef(t, routes, "POST /api/v1/issues/{key}/claim"),
			Path:  map[string]string{"key": "issue"},
		})
		_, err := buildGoingCatalogue(routes, apiV1)
		if err == nil || !strings.Contains(err.Error(), `dispatch_whoami: {key} is bound to "issue", which is no argument of the tool`) {
			t.Fatalf("the build answered %v, want the binding refused", err)
		}
	})
}

// TestEveryGoingActionAcceptsItsExampleAndRefusesAMissingArgument: each entry's schema accepts
// the call the tool spec carries, and refuses that call with any one required argument left out.
func TestEveryGoingActionAcceptsItsExampleAndRefusesAMissingArgument(t *testing.T) {
	t.Parallel()
	catalogue, err := buildGoingCatalogue((&server{}).routes(), apiV1)
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	for _, action := range catalogue.Actions() {
		t.Run(action.Action, func(t *testing.T) {
			var example map[string]any
			if err := json.Unmarshal(action.Example, &example); err != nil {
				t.Fatalf("decode the example call: %v", err)
			}
			if refusal := checkGoingArguments(action.Request, example); refusal != "" {
				t.Fatalf("the schema refused its own example %s: %s", action.Example, refusal)
			}
			for _, field := range action.Request {
				if !field.Required {
					continue
				}
				short := maps.Clone(example)
				delete(short, field.Name)
				refusal := checkGoingArguments(action.Request, short)
				if !strings.Contains(refusal, `argument "`+field.Name+`" is required`) {
					t.Errorf("a call without %q was refused %q, want it named as required", field.Name, refusal)
				}
			}
		})
	}
}

type countingDoer struct {
	requests []*http.Request
}

func (d *countingDoer) Do(request *http.Request) (*http.Response, error) {
	d.requests = append(d.requests, request)
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: request}, nil
}

// TestAGoingActionTheCatalogueDoesNotHoldIsRefusedWithNoRequestMade: a proposal naming an action
// nobody serves is refused with the caller's own error, and the client is never asked to send
// anything. The action it does hold is the control: that one is sent.
func TestAGoingActionTheCatalogueDoesNotHoldIsRefusedWithNoRequestMade(t *testing.T) {
	t.Parallel()
	catalogue, err := BuildGoingCatalogue()
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	doer := &countingDoer{}
	caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}

	_, err = caller.Do(context.Background(), "dispatch_paint_widget", map[string]any{"id": "7"})
	var unknown GoingUnknownActionError
	if !errors.As(err, &unknown) || unknown.Action != "dispatch_paint_widget" {
		t.Fatalf("the caller answered %v, want the unknown action refused by name", err)
	}
	if len(doer.requests) != 0 {
		t.Fatalf("the caller sent %d request(s) for an action the catalogue does not hold", len(doer.requests))
	}

	_, err = caller.Do(context.Background(), "dispatch_search", map[string]any{"query": "astrolabe"})
	if !errors.As(err, &unknown) || unknown.Action != "dispatch_search" {
		t.Fatalf("the caller answered %v, want the read tool refused by name", err)
	}

	_, err = caller.Do(context.Background(), "dispatch_issue", map[string]any{"project": "INFRA"})
	var refused GoingArgumentError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, `argument "title" is required`) {
		t.Fatalf("the caller answered %v, want the missing title refused", err)
	}
	if len(doer.requests) != 0 {
		t.Fatalf("the caller sent %d request(s) for a call the schema refuses", len(doer.requests))
	}

	response, err := caller.Do(context.Background(), "dispatch_issue", map[string]any{"project": "INFRA", "title": "A new issue"})
	if err != nil {
		t.Fatalf("perform an action the catalogue holds: %v", err)
	}
	if response.StatusCode != http.StatusOK || len(doer.requests) != 1 {
		t.Fatalf("the caller sent %d request(s), want the one action it holds", len(doer.requests))
	}
	sent := doer.requests[0]
	if sent.Method != http.MethodPost || sent.URL.String() != "https://dispatch.invalid/api/v1/issues" {
		t.Fatalf("the caller sent %s %s", sent.Method, sent.URL)
	}

	t.Run("a placeholder is filled from the arguments rather than sent as a body field", func(t *testing.T) {
		doer := &countingDoer{}
		caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		if _, err := caller.Do(context.Background(), "dispatch_claim", map[string]any{"issue": "INFRA-1042"}); err != nil {
			t.Fatalf("claim an issue: %v", err)
		}
		sent := doer.requests[0]
		if sent.Method != http.MethodPost || sent.URL.Path != "/api/v1/issues/INFRA-1042/claim" {
			t.Fatalf("the caller sent %s %s", sent.Method, sent.URL.Path)
		}
	})

	t.Run("the argument that tells two rows apart picks the row", func(t *testing.T) {
		doer := &countingDoer{}
		caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		if _, err := caller.Do(context.Background(), "dispatch_claim", map[string]any{"issue": "INFRA-1042", "release": true}); err != nil {
			t.Fatalf("release a claim: %v", err)
		}
		sent := doer.requests[0]
		if sent.Method != http.MethodDelete || sent.URL.Path != "/api/v1/issues/INFRA-1042/claim" {
			t.Fatalf("the caller sent %s %s", sent.Method, sent.URL.Path)
		}
	})

	t.Run("an option of the status change picks its route, and a call with none the PATCH", func(t *testing.T) {
		for _, option := range []string{optionIncludeChildren, optionUnlinkChildren} {
			doer := &countingDoer{}
			caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
			arguments := map[string]any{"issue": "INFRA-1042", "status": "in_progress", option: true}
			if _, err := caller.Do(context.Background(), "dispatch_issue_update", arguments); err != nil {
				t.Fatalf("a status change with %s: %v", option, err)
			}
			sent := doer.requests[0]
			if sent.Method != http.MethodPost || sent.URL.Path != "/api/v1/issues/INFRA-1042/status-change" {
				t.Fatalf("a status change with %s was sent as %s %s", option, sent.Method, sent.URL.Path)
			}
			var body map[string]any
			if err := json.NewDecoder(sent.Body).Decode(&body); err != nil {
				t.Fatalf("read the body of a status change with %s: %v", option, err)
			}
			if want := map[string]any{"status": "in_progress", option: true}; !reflect.DeepEqual(body, want) {
				t.Fatalf("a status change with %s sent %v, want %v", option, body, want)
			}
		}
		doer := &countingDoer{}
		caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		if _, err := caller.Do(context.Background(), "dispatch_issue_update", map[string]any{"issue": "INFRA-1042", "status": "in_progress"}); err != nil {
			t.Fatalf("a status change with no option: %v", err)
		}
		sent := doer.requests[0]
		if sent.Method != http.MethodPatch || sent.URL.Path != "/api/v1/issues/INFRA-1042" {
			t.Fatalf("a status change with no option was sent as %s %s", sent.Method, sent.URL.Path)
		}
	})

	t.Run("a row addressing the calling session takes it from the caller", func(t *testing.T) {
		doer := &countingDoer{}
		caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Session: "sess-7", Doer: doer}
		arguments := map[string]any{"ask": "01234567-0000-4000-8000-000000000001"}
		if _, err := caller.Do(context.Background(), "dispatch_follow", arguments); err != nil {
			t.Fatalf("follow an ask: %v", err)
		}
		sent := doer.requests[0]
		if sent.Method != http.MethodPut || sent.URL.Path != "/api/v1/asks/01234567-0000-4000-8000-000000000001/followers/sess-7" {
			t.Fatalf("the caller sent %s %s", sent.Method, sent.URL.Path)
		}

		doer = &countingDoer{}
		caller = GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		_, err := caller.Do(context.Background(), "dispatch_follow", arguments)
		var refused GoingArgumentError
		if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "the calling session") {
			t.Fatalf("the caller answered %v, want the rows' needs named", err)
		}
		if len(doer.requests) != 0 {
			t.Fatalf("the caller sent %d request(s) for a call no row takes", len(doer.requests))
		}
	})

	t.Run("a follow and an unfollow name an ask or a comment, and one naming both or neither is refused with no request", func(t *testing.T) {
		const ask, comment = "01234567-0000-4000-8000-000000000001", "01234567-0000-4000-8000-000000000002"
		for _, row := range []struct{ action, argument, id, method, path string }{
			{"dispatch_follow", "ask", ask, http.MethodPut, "/api/v1/asks/" + ask + "/followers/sess-7"},
			{"dispatch_unfollow", "ask", ask, http.MethodDelete, "/api/v1/asks/" + ask + "/followers/sess-7"},
			{"dispatch_follow", "comment", comment, http.MethodPut, "/api/v1/comments/" + comment + "/followers/sess-7"},
			{"dispatch_unfollow", "comment", comment, http.MethodDelete, "/api/v1/comments/" + comment + "/followers/sess-7"},
		} {
			doer := &countingDoer{}
			caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Session: "sess-7", Doer: doer}
			if _, err := caller.Do(context.Background(), row.action, map[string]any{row.argument: row.id}); err != nil {
				t.Fatalf("%s an %s: %v", row.action, row.argument, err)
			}
			if sent := doer.requests[0]; sent.Method != row.method || sent.URL.Path != row.path {
				t.Fatalf("%s an %s was sent as %s %s, want %s %s", row.action, row.argument, sent.Method, sent.URL.Path, row.method, row.path)
			}
		}
		for _, action := range []string{"dispatch_follow", "dispatch_unfollow"} {
			for name, arguments := range map[string]map[string]any{
				"both":    {"ask": ask, "comment": comment},
				"neither": {},
			} {
				doer := &countingDoer{}
				caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Session: "sess-7", Doer: doer}
				_, err := caller.Do(context.Background(), action, arguments)
				var refused GoingArgumentError
				if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "exactly one of ask and comment") {
					t.Fatalf("%s naming %s answered %v, want the exactly-one refusal", action, name, err)
				}
				if len(doer.requests) != 0 {
					t.Fatalf("%s naming %s sent %d request(s)", action, name, len(doer.requests))
				}
			}
		}
	})
}

// TestAGoingResultCallNamingAProjectFillsNoRoute: dispatch_result's project form is a CI job's
// write with its own results token, which no session holds, so the catalogue gives it no row: a
// call that names project and no issue fills neither row of dispatch_result, and the caller
// refuses it before any request, naming what the issue row needs.
func TestAGoingResultCallNamingAProjectFillsNoRoute(t *testing.T) {
	t.Parallel()
	catalogue, err := BuildGoingCatalogue()
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	doer := &countingDoer{}
	caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
	_, err = caller.Do(context.Background(), "dispatch_result", map[string]any{
		"project": "ACME", "check": "p-1", "verdict": "pass",
		"commit": "1111111111111111111111111111111111111111",
	})
	var refused GoingArgumentError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "POST /api/v1/issues/{key}/results needs issue") {
		t.Fatalf("the caller answered %v, want the project form refused naming what the issue row needs", err)
	}
	if strings.Contains(refused.Reason, "<nil>") || !strings.Contains(refused.Reason, "POST /api/v1/issues/{key}/result-carries needs issue with carried_from") {
		t.Errorf("the refusal %q, want the carry row named as needing issue with carried_from", refused.Reason)
	}
	if len(doer.requests) != 0 {
		t.Fatalf("the caller sent %d request(s) for a call no row takes", len(doer.requests))
	}
}

func TestAGoingCarryUsesOnlyTheDedicatedRoute(t *testing.T) {
	t.Parallel()
	for _, version := range []apiVersion{apiV1, apiV2} {
		catalogue, err := buildGoingCatalogue((&server{}).routes(), version)
		if err != nil {
			t.Fatal(err)
		}
		doer := &countingDoer{}
		caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		if _, err := caller.Do(t.Context(), "dispatch_result", map[string]any{
			"issue": "ACME-1", "check": "k1", "commit": formerB, "carried_from": formerA, "reason": "the tests still pass",
		}); err != nil {
			t.Fatalf("carry at v%d: %v", version, err)
		}
		want := versionPrefix(version) + "/issues/ACME-1/result-carries"
		if len(doer.requests) != 1 || doer.requests[0].URL.Path != want {
			t.Fatalf("carry at v%d sent %v, want only %s", version, doer.requests, want)
		}
		var body map[string]any
		if err := json.NewDecoder(doer.requests[0].Body).Decode(&body); err != nil || body["carried_from"] != formerA || len(body) != 4 {
			t.Fatalf("carry at v%d sent %v (decode error %v), want the four carry fields", version, body, err)
		}
	}
}

// TestAGoingCallerNamesItsRunOnEveryWriteItMakes: a caller acting for a run sends the run in
// contracts.GoingRunHeader on every request Do makes, whichever row the action takes, so the
// server can name each node the write changes as changed by that run. A caller acting for no run
// sends no such header.
func TestAGoingCallerNamesItsRunOnEveryWriteItMakes(t *testing.T) {
	t.Parallel()
	catalogue, err := BuildGoingCatalogue()
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	const run = "01234567-89ab-4cde-8f01-23456789abcd"
	doer := &countingDoer{}
	caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Session: "sess-7", Run: run, Doer: doer}
	for _, call := range []struct {
		action    string
		arguments map[string]any
	}{
		{"dispatch_issue", map[string]any{"project": "ACME", "title": "A new issue"}},
		{"dispatch_claim", map[string]any{"issue": "ACME-1042", "release": true}},
		{"dispatch_follow", map[string]any{"ask": "01234567-0000-4000-8000-000000000001"}},
	} {
		if _, err := caller.Do(context.Background(), call.action, call.arguments); err != nil {
			t.Fatalf("perform %s: %v", call.action, err)
		}
	}
	if len(doer.requests) != 3 {
		t.Fatalf("the caller sent %d request(s), want one for each of its 3 actions", len(doer.requests))
	}
	for _, sent := range doer.requests {
		if named := sent.Header.Values(contracts.GoingRunHeader); len(named) != 1 || named[0] != run {
			t.Errorf("the caller's %s %s names the run %v in %s, want %s once", sent.Method, sent.URL.Path, named, contracts.GoingRunHeader, run)
		}
	}

	doer = &countingDoer{}
	caller = GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
	if _, err := caller.Do(context.Background(), "dispatch_issue", map[string]any{"project": "ACME", "title": "A new issue"}); err != nil {
		t.Fatalf("perform dispatch_issue for no run: %v", err)
	}
	if named := doer.requests[0].Header.Values(contracts.GoingRunHeader); len(named) != 0 {
		t.Fatalf("a caller acting for no run sent %s %v, want none", contracts.GoingRunHeader, named)
	}
}

func TestAGoingCallerSendsTheDeleteCountOnlyAsTheWritesOwn(t *testing.T) {
	t.Parallel()
	catalogue, err := BuildGoingCatalogue()
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	edit := func(precondition map[string]any, count any) map[string]any {
		arguments := map[string]any{"issue": "DSP-1", "artifact": "spec",
			"ops": []any{map[string]any{"op": "delete_column", "block": "table-123", "index": 1}}, "precondition": precondition}
		if count != nil {
			arguments["delete_count"] = count
		}
		return arguments
	}
	guard := func() map[string]any {
		return map[string]any{"blocks": []any{map[string]any{"id": "table-123", "token": "sha256:current-table-token"}}}
	}
	doer := &countingDoer{}
	caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
	if _, err := caller.Do(context.Background(), "dispatch_doc_edit", edit(guard(), 2)); err != nil {
		t.Fatalf("a call naming the count in the body: %v", err)
	}
	if len(doer.requests) != 1 {
		t.Fatalf("the caller sent %d request(s), want 1", len(doer.requests))
	}
	var body struct {
		DeleteCount  *float64       `json:"delete_count"`
		Precondition map[string]any `json:"precondition"`
	}
	if err := json.NewDecoder(doer.requests[0].Body).Decode(&body); err != nil {
		t.Fatalf("read the sent body: %v", err)
	}
	if body.DeleteCount == nil || *body.DeleteCount != 2 {
		t.Errorf("the write's delete_count is %v, want 2", body.DeleteCount)
	}
	for _, args := range []map[string]any{
		edit(func() map[string]any { g := guard(); g["delete_count"] = 2; return g }(), nil),
		edit(func() map[string]any { g := guard(); g["delete_count"] = 2; return g }(), 2),
	} {
		doer := &countingDoer{}
		caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		var refused GoingArgumentError
		if _, err := caller.Do(context.Background(), "dispatch_doc_edit", args); !errors.As(err, &refused) || len(doer.requests) != 0 {
			t.Fatalf("a call naming a count inside its precondition = %v with %d request(s), want a GoingArgumentError and none sent", err, len(doer.requests))
		}
	}
}

//nolint:paralleltest // it adds a tool's rows to goingToolRoutes (withThrowawayToolRoutes), the table every server of the package reads at Register.
func TestAGoingRelationOutsideBothEdgeFamiliesFails(t *testing.T) {
	families := edgeFamilies()
	if slices.Contains(families, "reminds_of") {
		t.Fatal("reminds_of is a relation one of the edge families declares; pick a name neither has")
	}

	withThrowawayToolRoutes(t, "dispatch_whoami", goingToolRoute{
		Route: servedRef(t, (&server{}).routes(), "POST /api/v1/projects"), Path: map[string]string{},
		Relations: []string{"mentions", "reminds_of"},
	})
	_, err := buildGoingCatalogue((&server{}).routes(), apiV1)
	if err == nil || !strings.Contains(err.Error(), `relation "reminds_of" is neither a structural edge kind`) {
		t.Fatalf("the build answered %v, want the relation in neither family named", err)
	}
	if strings.Contains(err.Error(), `relation "mentions"`) {
		t.Fatalf("the build refused a relation one family declares: %v", err)
	}
}

// TestTheGoingCatalogueIsMountedOnTheServedTable: the server builds each catalogue from the table
// it mounts, so each route serves what the tests above check rather than a copy built elsewhere:
// GET /api/v1/going/catalogue the /api/v1 rows, and GET /api/v2/going-actions, read whole by
// default, the /api/v2 rows with each state route's fixed body.
func TestTheGoingCatalogueIsMountedOnTheServedTable(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	t.Run("v1", func(t *testing.T) {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/catalogue", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET the catalogue: status=%d body=%s", response.Code, response.Body.String())
		}
		body := decodeBody[goingCatalogueBody](t, response)
		if body.Total != len(body.Actions) {
			t.Fatalf("the catalogue served %d of %d actions", len(body.Actions), body.Total)
		}
		for _, action := range body.Actions {
			if action.Action != "dispatch_issue" {
				continue
			}
			if len(action.Routes) != 1 || action.Routes[0].Method != http.MethodPost || action.Routes[0].Pattern != "/api/v1/issues" {
				t.Fatalf("the issue create names the routes %v", action.Routes)
			}
			return
		}
		t.Fatalf("the served catalogue holds no issue create: %d actions", len(body.Actions))
	})
	t.Run("v2", func(t *testing.T) {
		response := dispatchRequest(t, handler, http.MethodGet, goingActionsPath, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET the catalogue: status=%d body=%s", response.Code, response.Body.String())
		}
		body := decodeBody[page[goingActionV2]](t, response)
		actions := map[string]goingActionV2{}
		for _, action := range body.Items {
			actions[action.Action] = action
		}
		performed := 0
		for tool, rows := range goingtools.WritesV2() {
			_, served := actions[tool]
			switch {
			case len(rows) > 0:
				performed++
			case served:
				t.Errorf("the catalogue serves %s, whose /api/v2 rows await their routes, so nothing can perform it", tool)
			}
		}
		if body.Total != len(body.Items) || body.Total != performed || body.Limit != body.Total || body.Offset != 0 {
			t.Fatalf("the catalogue served %d of %d actions at limit %d, want every one of the %d tool specs that write and name a /api/v2 row, on one page",
				len(body.Items), body.Total, body.Limit, performed)
		}
		if routes := actions["dispatch_issue"].Routes; len(routes) != 1 || routes[0].Method != http.MethodPost ||
			routes[0].Pattern != "/api/v2/issues" || routes[0].Body != nil {
			t.Fatalf("the issue create names the routes %+v, want POST /api/v2/issues with no fixed body", routes)
		}
		resolve := actions["dispatch_resolve_ask"].Routes
		if len(resolve) != 2 || resolve[0].Method != http.MethodPut || resolve[0].Pattern != "/api/v2/asks/{id}/state" ||
			resolve[1].Method != http.MethodPut || resolve[1].Pattern != "/api/v2/asks/{id}/state" ||
			!reflect.DeepEqual(resolve[0].Body, map[string]any{"state": "resolved"}) ||
			!reflect.DeepEqual(resolve[1].Body, map[string]any{"state": "retracted"}) {
			t.Fatalf("the ask resolve names the routes %+v, want PUT /api/v2/asks/{id}/state carrying state resolved, then retracted", resolve)
		}
	})
}

func theV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T, routes []apiRoute) {
	v2 := goingtools.WritesV2()
	if _, err := buildGoingCatalogue(routes, apiV2); err != nil {
		t.Fatalf("build the /api/v2 catalogue of the served table: %v", err)
	}

	t.Run("a v2 row naming a route of /api/v1 fails the build", func(t *testing.T) {
		table := maps.Clone(v2)
		table["dispatch_whoami"] = []goingtools.Route{{Method: http.MethodPost, Pattern: "/api/v1/projects", Path: map[string]string{}}}
		_, err := buildGoingCatalogueFrom(routes, apiV2, table)
		if err == nil || !strings.Contains(err.Error(), "dispatch_whoami: POST /api/v1/projects is no row of the route table") {
			t.Fatalf("the build answered %v, want the v1 row named as no row of the /api/v2 table", err)
		}
	})
	t.Run("a fixed body member the tool takes as an argument fails the build", func(t *testing.T) {
		table := maps.Clone(v2)
		table["dispatch_search"] = []goingtools.Route{{
			Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{}, Body: map[string]any{"query": "fixed"},
		}}
		_, err := buildGoingCatalogueFrom(routes, apiV2, table)
		if err == nil || !strings.Contains(err.Error(), `fixes the body member "query", which is an argument of the tool`) {
			t.Fatalf("the build answered %v, want the fixed member refused", err)
		}
	})
}

type handlerDoer struct {
	handler http.Handler
	login   string
	sent    []map[string]any
}

func (d *handlerDoer) Do(request *http.Request) (*http.Response, error) {
	data, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, err
	}
	d.sent = append(d.sent, body)
	request.Body = io.NopCloser(bytes.NewReader(data))
	request.Header.Set("X-Dispatch-User", d.login)
	response := httptest.NewRecorder()
	d.handler.ServeHTTP(response, request)
	answer := response.Result()
	answer.Request = request
	return answer, nil
}

func jsonMembersOf(body requestBody) map[string]bool {
	members := map[string]bool{}
	types := []any{body.Type}
	for _, arm := range body.Arms {
		types = append(types, arm)
	}
	for _, value := range types {
		if value == nil {
			continue
		}
		for name := range membersDeclaredBy(reflect.TypeOf(value)) {
			members[name] = true
		}
	}
	return members
}

func TestGoingIssueUpdateKeepsTheCloseRefusal(t *testing.T) {
	t.Parallel()
	for _, version := range []apiVersion{apiV1, apiV2} {
		catalogue, err := buildGoingCatalogue((&server{}).routes(), version)
		if err != nil {
			t.Fatal(err)
		}
		for _, refusal := range []struct {
			code apicode.Code
			text string
		}{
			{apicode.IssueChecksNotPassing, "The release check failed."},
			{apicode.IssueCloseBasisChanged, "Save the links first."},
			{apicode.IssueChecksUnreadable, "Dispatch could not read the release check."},
			{apicode.IssueChecksChanged, "The release check changed; retry the close."},
		} {
			name, status := renderCode(version, refusal.code, 0)
			t.Run(name, func(t *testing.T) {
				doer := &handlerDoer{handler: http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
					if request.Method != http.MethodPatch || !strings.HasSuffix(request.URL.Path, "/issues/TEST-1") {
						t.Fatalf("close sent %s %s", request.Method, request.URL.Path)
					}
					writeVersionedError(w, version, refusal.code, 0, refusal.text)
				})}
				caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
				response, err := caller.Do(t.Context(), "dispatch_issue_update", map[string]any{"issue": "TEST-1", "status": "done"})
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				if len(doer.sent) != 1 || doer.sent[0]["status"] != "done" {
					t.Fatalf("close sent %v, want one request to close the issue", doer.sent)
				}
				var got errorBody
				if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				if response.StatusCode != status || got != (errorBody{Code: name, Error: refusal.text}) {
					t.Fatalf("response=%d %+v; want %d %s: %s", response.StatusCode, got, status, name, refusal.text)
				}
			})
		}
	}
}
