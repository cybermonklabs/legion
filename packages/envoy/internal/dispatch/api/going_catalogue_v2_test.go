package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheV2GoingTableIsTheSuccessorsOfTheV1Table: each tool's /api/v2 rows are the routes that
// answer its /api/v1 rows under /api/v2 (each v1 row's Successor), no more and no fewer; a /api/v1
// row that names no Successor has
// no /api/v2 route to answer it and must be on the awaiting list (testdata/v1-awaiting-v2-routes.txt);
// a row one /api/v2 row file serves at both versions, as the restore of a document is, is a /api/v1
// row whose successor is its own /api/v2 mount;
// the /api/v2 catalogue builds on the served table, and a /api/v2 row naming a route of /api/v1, or
// fixing a body member the tool takes as an argument, fails the build.
func TestTheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T) {
	t.Parallel()
	v2 := goingtools.WritesV2()
	routes := (&server{}).routes()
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
	t.Run("an argument sent as a list at no member fails the build", func(t *testing.T) {
		table := maps.Clone(v2)
		table["dispatch_search"] = []goingtools.Route{{
			Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{},
			Members: map[string]goingtools.Member{"query": {List: true, Unsent: "the route takes no query"}},
		}}
		_, err := buildGoingCatalogueFrom(routes, apiV2, table)
		if err == nil || !strings.Contains(err.Error(), `dispatch_search: POST /api/v2/projects says of "query"`) {
			t.Fatalf("the build answered %v, want the list sent at no member refused", err)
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

// TestTheV2ClaimFollowAndResolveRunThroughTheCallerAgainstV2: the /api/v2 catalogue's claim action,
// both its rows, its follow and unfollow of an ask, and the ask resolve with its fixed state, performed by
// GoingCaller against /api/v2 of a running server, each send the row's method to the path its
// arguments fill, are answered the status the route answers, and send no body member their route
// does not declare: the argument that picks the row stays out, and the state is the row's own.
func TestTheV2ClaimFollowAndResolveRunThroughTheCallerAgainstV2(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	issue := tour.issue(t)
	ask := tour.ask(t, issue)
	doer := &handlerDoer{handler: tour.handler, login: "alice"}
	caller := GoingCaller{Catalogue: tour.served.goingV2, BaseURL: "https://dispatch.invalid", Session: tourRecipient, Doer: doer}
	for _, call := range []struct {
		action    string
		arguments map[string]any
		route     string
		path      string
		status    int
	}{
		{"dispatch_claim", map[string]any{"issue": issue.Key, "release": false}, "PUT /api/v2/issues/{key}/claim", "/api/v2/issues/" + issue.Key + "/claim", http.StatusOK},
		{"dispatch_claim", map[string]any{"issue": issue.Key, "release": true}, "DELETE /api/v2/issues/{key}/claim", "/api/v2/issues/" + issue.Key + "/claim", http.StatusOK},
		{"dispatch_follow", map[string]any{"ask": ask}, "PUT /api/v2/asks/{id}/followers/{session_id}",
			"/api/v2/asks/" + ask + "/followers/" + tourRecipient, http.StatusOK},
		{"dispatch_unfollow", map[string]any{"ask": ask}, "DELETE /api/v2/asks/{id}/followers/{session_id}",
			"/api/v2/asks/" + ask + "/followers/" + tourRecipient, http.StatusNoContent},
		{"dispatch_resolve_ask", map[string]any{"ask": ask, "kind": "retracted", "reason": "The tour has its answer elsewhere."},
			"PUT /api/v2/asks/{id}/state", "/api/v2/asks/" + ask + "/state", http.StatusOK},
	} {
		method, pattern, _ := strings.Cut(call.route, " ")
		route := tour.requireMounted(t, method, strings.TrimPrefix(pattern, "/api/v2"))
		response, err := caller.Do(t.Context(), call.action, call.arguments)
		if err != nil {
			t.Fatalf("%s %v: %v", call.action, call.arguments, err)
		}
		answer, _ := io.ReadAll(response.Body)
		if sent := response.Request.Method + " " + response.Request.URL.Path; response.StatusCode != call.status ||
			sent != route.Method+" "+call.path {
			t.Fatalf("%s %v: %s answered %d %s, want %s %s answered %d", call.action, call.arguments, sent, response.StatusCode, answer,
				route.Method, call.path, call.status)
		}
		declared := jsonMembersOf(route.Body)
		for member := range doer.sent[len(doer.sent)-1] {
			if !declared[member] {
				t.Errorf("%s %v sent the member %q, which %s does not declare", call.action, call.arguments, member, call.route)
			}
		}
	}
	var kind string
	if err := tour.database.Pool.QueryRow(t.Context(), `select resolution->>'kind' from asks where id = $1`, ask).Scan(&kind); err != nil {
		t.Fatalf("read the ask: %v", err)
	}
	if kind != "retracted" {
		t.Fatalf("the ask's resolution is %q, want retracted by the resolve sent with kind retracted", kind)
	}
}

// TestAGoingLinkRemovalIsRefusedWithNoRequestAndTheLinksStay: remove_external_link is CLI-only.
// Through either catalogue, GoingCaller answers 400 GOING_INPUT naming the command before any
// request, so no PATCH is sent and the issue keeps every link it had.
func TestAGoingLinkRemovalIsRefusedWithNoRequestAndTheLinksStay(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	issue := tour.issue(t)
	links := []map[string]string{{"url": "https://ci.example/run/1"}, {"url": "https://docs.example/guide"}}
	if linked := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"external_links": links}, "alice"); linked.Code != http.StatusOK {
		t.Fatalf("link the issue: %d %s", linked.Code, linked.Body.String())
	}
	read := func() []model.ExternalLink {
		t.Helper()
		answer := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("read the issue: %d %s", answer.Code, answer.Body.String())
		}
		return decodeBody[model.Issue](t, answer).ExternalLinks
	}
	before := read()
	if len(before) != len(links) {
		t.Fatalf("the issue links %v, want the %d links written", before, len(links))
	}
	for name, catalogue := range map[string]GoingCatalogue{"v1": tour.served.going, "v2": tour.served.goingV2} {
		doer := &handlerDoer{handler: tour.handler, login: "alice"}
		caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		response, err := caller.Do(t.Context(), "dispatch_issue_update", map[string]any{
			"issue": issue.Key, "remove_external_link": links[0]["url"],
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var refusal errorBody
		if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
			t.Fatalf("%s: read the refusal: %v", name, err)
		}
		if response.StatusCode != http.StatusBadRequest || refusal.Code != "GOING_INPUT" ||
			!strings.Contains(refusal.Error, "dispatch issue-update --remove-external-link") {
			t.Fatalf("%s: answered %d %+v, want 400 GOING_INPUT naming the command", name, response.StatusCode, refusal)
		}
		if len(doer.sent) != 0 {
			t.Fatalf("%s: the caller sent %d request(s), want none", name, len(doer.sent))
		}
	}
	if after := read(); !reflect.DeepEqual(after, before) {
		t.Fatalf("the issue links %v after the refusals, want %v", after, before)
	}
}

func TestAGoingCarryRefusesFieldsItsRouteDoesNotTake(t *testing.T) {
	t.Parallel()
	rig := newCarryRig(t, twoChecks)
	routes := (&server{}).routes()
	for _, version := range []apiVersion{apiV1, apiV2} {
		catalogue, err := buildGoingCatalogue(routes, version)
		if err != nil {
			t.Fatal(err)
		}
		for _, input := range []struct {
			name  string
			value any
		}{
			{"project", "ACME"}, {"verdict", "fail"}, {"verdict", "pass"}, {"observed", "a new observation"},
			{"run", "go test"}, {"surface", "cli"}, {"negative_control", "a new control"}, {"role", "tester"},
			{"failed", float64(0)}, {"skipped", float64(0)}, {"excluded", float64(0)},
		} {
			arguments := map[string]any{
				"issue": carryIssue, "check": "k1", "commit": formerB, "carried_from": formerA, "reason": carryReason,
				input.name: input.value,
			}
			doer := &handlerDoer{handler: rig.handler, login: "alice"}
			caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
			response, err := caller.Do(t.Context(), "dispatch_result", arguments)
			if err != nil {
				t.Fatalf("v%d carry naming %s=%v: %v", version, input.name, input.value, err)
			}
			var refusal errorBody
			if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusBadRequest || refusal.Code != "RESULT_INPUT" ||
				!strings.Contains(refusal.Error, input.name) {
				t.Fatalf("v%d carry naming %s=%v answered %d %+v, want 400 RESULT_INPUT naming the field",
					version, input.name, input.value, response.StatusCode, refusal)
			}
			if len(doer.sent) != 1 || doer.sent[0][input.name] != input.value {
				t.Fatalf("v%d carry naming %s sent %v, want the supplied field refused by its route", version, input.name, doer.sent)
			}
			if version == apiV2 {
				entry, _ := catalogue.Lookup("dispatch_result")
				steps, gaps, err := goingSteps(routes, entry, arguments, "")
				if err != nil || len(steps) != 1 || steps[0].path != "/api/v2/issues/"+carryIssue+"/result-carries" {
					t.Fatalf("plan a carry naming %s: steps=%v error=%v", input.name, steps, err)
				}
				if len(gaps) != 1 || gaps[0].Reason != gapInputNotDeclared || gaps[0].Input != input.name {
					t.Fatalf("a carry naming %s has gaps %+v, want its INPUT_NOT_DECLARED gap", input.name, gaps)
				}
				var body map[string]any
				if err := json.Unmarshal(steps[0].body, &body); err != nil {
					t.Fatal(err)
				}
				want := map[string]any{"check": "k1", "commit": formerB, "carried_from": formerA, "reason": carryReason, input.name: input.value}
				if input.name == "role" {
					delete(want, "role")
				}
				if !reflect.DeepEqual(body, want) {
					t.Fatalf("a carry naming %s planned %v, want %v", input.name, body, want)
				}
			}
			rig.requireNoCarryWrite(t)
		}
		for _, action := range []string{"dispatch_result", "dispatch_issue_update"} {
			doer := &countingDoer{}
			caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
			_, err := caller.Do(t.Context(), action, map[string]any{"issue": carryIssue, "carried_from": formerA, "colour": "red"})
			var refused GoingArgumentError
			if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "colour") || len(doer.requests) != 0 {
				t.Fatalf("v%d %s naming an unknown input answered %v and sent %d requests, want its argument refused and none sent",
					version, action, err, len(doer.requests))
			}
		}
		doer := &countingDoer{}
		caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		_, err = caller.Do(t.Context(), "dispatch_issue_update", map[string]any{"issue": carryIssue, "carried_from": formerA})
		var refused GoingArgumentError
		if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "carried_from") || len(doer.requests) != 0 {
			t.Fatalf("v%d issue update naming a carry source answered %v and sent %d requests, want its argument refused and none sent",
				version, err, len(doer.requests))
		}
	}
}

func TestAGoingCarryPreservesActorAndScreenshots(t *testing.T) {
	t.Parallel()
	rig := newCarryRig(t, twoChecks)
	rig.carrySourceResult(t, formerA, "pass")
	rig.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
	screenshot := "dispatch://" + carryIssue + "/artifact/" + uploadImage(t, rig.handler, carryIssue, "carry.png", "pixels").Artifact.Slug
	routes := (&server{}).routes()
	catalogue, err := buildGoingCatalogue(routes, apiV2)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := catalogue.Lookup("dispatch_result")
	steps, gaps, err := goingSteps(routes, entry, map[string]any{
		"issue": carryIssue, "check": "k1", "commit": formerB, "carried_from": formerA, "reason": carryReason,
		"screenshots": []any{screenshot},
	}, "")
	if err != nil || len(steps) != 1 || len(gaps) != 0 {
		t.Fatalf("plan a carry: steps=%v gaps=%v error=%v", steps, gaps, err)
	}
	data, err := withStepActor(steps[0], map[string]any{"kind": "session", "id": carrySession})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), steps[0].route.Method, "https://dispatch.invalid"+steps[0].path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Content-Type", "application/json")
	doer := &handlerDoer{handler: rig.handler}
	response, err := doer.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var stored recordedResult
	if err := json.NewDecoder(response.Body).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || stored.Result.Verdict != "pass" || stored.Result.Session != carrySession ||
		!slices.Equal(stored.Result.Screenshots, []string{screenshot}) {
		t.Fatalf("carry with actor and screenshots answered %d %+v, want a pass recorded by %s", response.StatusCode, stored, carrySession)
	}
	want := map[string]any{
		"actor": map[string]any{"kind": "session", "id": carrySession},
		"check": "k1", "commit": formerB, "carried_from": formerA, "reason": carryReason, "screenshots": []any{screenshot},
	}
	if len(doer.sent) != 1 || !reflect.DeepEqual(doer.sent[0], want) {
		t.Fatalf("carry sent %v, want one request with %v", doer.sent, want)
	}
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

var goingRoutesRefusingUndeclared = map[string]func(*testing.T){
	"POST /api/v2/issues/{key}/result-carries": TestAGoingCarryRefusesFieldsItsRouteDoesNotTake,
}

func TestEveryV2GoingArgumentReachesAMemberItsRouteDeclares(t *testing.T) {
	t.Parallel()
	served := (&server{}).routes()
	catalogue, err := buildGoingCatalogue(served, apiV2)
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]*apiRoute{}
	for index := range served {
		if route := &served[index]; route.Version == apiV2 {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	var faults []string
	for _, action := range catalogue.Actions() {
		taken := map[string]bool{}
		for _, row := range action.Routes {
			route := routes[row.Method+" "+row.Pattern]
			arguments := map[string]any{}
			for _, field := range action.Request {
				if !taken[field.Name] && (action.Action != goingCLIOnly.action || field.Name != goingCLIOnly.argument) {
					arguments[field.Name] = field.Name
				}
			}
			for _, argument := range row.path {
				taken[argument] = true
			}
			if set := goingOneOfArguments[action.Action]; set != nil {
				for _, argument := range set {
					if !slices.Contains(slices.Collect(maps.Values(row.path)), argument) {
						delete(arguments, argument)
					}
				}
			}
			if route == nil || !route.decoded() || route.Body.Kind == bodyUpload {
				continue
			}
			encoded, err := json.Marshal(goingRequestBody(action, row, arguments, apiV2))
			if err != nil {
				t.Fatal(err)
			}
			arm, err := armOf(route, stepPath{}, encoded)
			if err != nil {
				t.Fatalf("%s %s %s: %v", action.Action, row.Method, row.Pattern, err)
			}
			var body map[string]any
			if err := json.Unmarshal(encoded, &body); err != nil {
				t.Fatal(err)
			}
			if goingRoutesRefusingUndeclared[row.Method+" "+row.Pattern] != nil {
				continue
			}
			for _, member := range undeclaredGoingMembers(body, arm, "") {
				faults = append(faults, fmt.Sprintf("%s %s %s sends %s, which %s declares no member for", action.Action, row.Method, row.Pattern, member, arm))
			}
		}
	}
	sort.Strings(faults)
	if len(faults) > 0 {
		t.Errorf("a /api/v2 row of the going catalogue sends an argument its route's body drops:\n\t%s\n"+
			"Map each to the member its route reads (goingtools.Route.Members).", strings.Join(faults, "\n\t"))
	}
}

func undeclaredGoingMembers(body map[string]any, t reflect.Type, prefix string) []string {
	fields := map[string]reflect.Type{}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Struct {
		collectDeclaredMembers(t, func(name string, field reflect.Type) { fields[name] = field })
	}
	var undeclared []string
	for name, value := range body {
		field, declared := fields[name]
		if !declared {
			undeclared = append(undeclared, prefix+name)
			continue
		}
		if object, nested := value.(map[string]any); nested {
			undeclared = append(undeclared, undeclaredGoingMembers(object, field, prefix+name+".")...)
		}
	}
	return undeclared
}

func TestAnArgumentACallSendsNowhereIsAnInputNoStepReads(t *testing.T) {
	t.Parallel()
	routes := (&server{}).routes()
	catalogue, err := buildGoingCatalogue(routes, apiV2)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		name      string
		action    string
		arguments map[string]any
		sent      map[string]any
		gaps      []string
	}{
		{
			name:      "images and the issue's project",
			action:    "dispatch_comment",
			arguments: map[string]any{"issue": "DSP-1", "project": "DSP", "body": "A comment with a picture.", "images": []any{"shot.png"}},
			sent:      map[string]any{"body": "A comment with a picture."},
			gaps:      []string{"images", "project"},
		},
		{
			name:      "a document with no quote",
			action:    "dispatch_comment",
			arguments: map[string]any{"issue": "DSP-1", "body": "A comment on a document.", "artifact": "plan"},
			sent:      map[string]any{"body": "A comment on a document."},
			gaps:      []string{"artifact"},
		},
		{
			name:      "a document with its quote",
			action:    "dispatch_comment",
			arguments: map[string]any{"issue": "DSP-1", "body": "A comment on a quote.", "artifact": "plan", "quote": "A sentence."},
			sent:      map[string]any{"body": "A comment on a quote.", "anchor": map[string]any{"artifact": "plan", "quote": "A sentence."}},
		},
		{
			name:      "a board move between two issues",
			action:    "dispatch_issue_update",
			arguments: map[string]any{"issue": "DSP-1", "before": "DSP-3", "after": "DSP-2"},
			sent:      map[string]any{"rank": map[string]any{"before": "DSP-3", "after": "DSP-2"}},
		},
		{
			name:      "a board move above one issue",
			action:    "dispatch_issue_update",
			arguments: map[string]any{"issue": "DSP-1", "before": "DSP-3"},
			sent:      map[string]any{"rank": map[string]any{"before": "DSP-3"}},
		},
		{
			name:      "a sync of one source",
			action:    "dispatch_architecture_sync",
			arguments: map[string]any{"project": "CORE", "repo": "acme/infra"},
			sent:      map[string]any{"repos": []any{"acme/infra"}},
		},
		{
			name:      "an issue ask's document with no anchor",
			action:    "dispatch_ask",
			arguments: map[string]any{"issue": "DSP-1", "question": "Which way does it go?", "artifact": "plan"},
			sent:      map[string]any{"question": "Which way does it go?"},
			gaps:      []string{"artifact"},
		},
		{
			name:   "an issue ask's document and its anchor",
			action: "dispatch_ask",
			arguments: map[string]any{"issue": "DSP-1", "question": "Does this passage hold?", "artifact": "plan",
				"anchor": map[string]any{"artifact": "spec", "quote": "A sentence."}},
			sent: map[string]any{"question": "Does this passage hold?", "anchor": map[string]any{"artifact": "plan", "quote": "A sentence."}},
		},
		{
			name:   "an issue suggestion's nested quote and replacement",
			action: "dispatch_suggest",
			arguments: map[string]any{"issue": "DSP-1", "artifact": "plan", "quote": "A sentence.",
				"occurrence": 1, "replace_with": "A clearer sentence.", "body": "A rationale."},
			sent: map[string]any{"anchor": map[string]any{"artifact": "plan", "quote": "A sentence.", "occurrence": float64(1)},
				"suggestion": map[string]any{"replace_with": "A clearer sentence."}, "body": "A rationale."},
		},
		{
			name:   "a document suggestion's nested quote and replacement",
			action: "dispatch_suggest",
			arguments: map[string]any{"artifact": "01234567-0000-4000-8000-000000000001", "quote": "A sentence.",
				"replace_with": "A clearer sentence."},
			sent: map[string]any{"anchor": map[string]any{"artifact": "01234567-0000-4000-8000-000000000001", "quote": "A sentence."},
				"suggestion": map[string]any{"replace_with": "A clearer sentence."}},
		},
		{
			name:   "a document edit names its owner only in its path",
			action: "dispatch_doc_edit",
			arguments: map[string]any{"artifact": "01234567-0000-4000-8000-000000000001", "issue": "DSP-1", "project": "DSP",
				"ref": "dispatch://DSP-1/artifact/plan", "ops": []any{map[string]any{"op": "replace", "find": "A sentence.", "with": "A clearer sentence."}}},
			sent: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "A sentence.", "with": "A clearer sentence."}}},
			gaps: []string{"project", "ref"},
		},
	} {
		t.Run(call.name, func(t *testing.T) {
			entry, held := catalogue.Lookup(call.action)
			if !held {
				t.Fatalf("the /api/v2 catalogue holds no %s", call.action)
			}
			given, err := json.Marshal(call.arguments)
			if err != nil {
				t.Fatal(err)
			}
			doer := &countingDoer{}
			caller := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
			if _, err := caller.Do(context.Background(), call.action, call.arguments); err != nil {
				t.Fatalf("perform %s: %v", call.action, err)
			}
			if len(doer.requests) != 1 {
				t.Fatalf("the caller sent %d requests, want one", len(doer.requests))
			}
			var sent map[string]any
			if err := json.NewDecoder(doer.requests[0].Body).Decode(&sent); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(sent, call.sent) {
				t.Errorf("the call sent %v, want %v", sent, call.sent)
			}
			steps, gaps, err := goingSteps(routes, entry, call.arguments, "")
			if err != nil || len(steps) != 1 {
				t.Fatalf("the check planned %d steps and %v, want one step", len(steps), err)
			}
			var planned map[string]any
			if err := json.Unmarshal(withKnownIDs(steps[0]).body, &planned); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(planned, sent) {
				t.Errorf("the check planned the body %v, and the call sent %v", planned, sent)
			}
			var inputs []string
			for _, gap := range gaps {
				if gap.Reason != gapInputNotDeclared {
					t.Errorf("the check answered the gap %+v, want only INPUT_NOT_DECLARED gaps", gap)
				}
				inputs = append(inputs, gap.Input)
			}
			if !slices.Equal(inputs, call.gaps) {
				t.Errorf("the check answered INPUT_NOT_DECLARED for %v, want %v", inputs, call.gaps)
			}
			if after, err := json.Marshal(call.arguments); err != nil || !bytes.Equal(after, given) {
				t.Errorf("the arguments read %s after the call and the check (%v), want them as given, %s", after, err, given)
			}
		})
	}
}
