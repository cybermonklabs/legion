// going_catalogue_v2_test.go holds the /api/v2 going table to the /api/v1 table it succeeds and to
// the bodies its routes decode: each tool's /api/v2 rows are its /api/v1 rows' successors, every
// argument a row sends reaches a member its route declares, and GoingCaller performs the rows
// against a running server's /api/v2.
package api

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestTheV2GoingTableIsTheSuccessorsOfTheV1Table: each tool's /api/v2 rows are the routes that
// answer its /api/v1 rows under /api/v2 (each v1 row's Successor), no more and no fewer; a /api/v1
// row that names no Successor has
// no /api/v2 route to answer it and must be on the awaiting list (testdata/v1-awaiting-v2-routes.txt);
// a row one /api/v2 row file serves at both versions, as the restore of a document is, is a /api/v1
// row whose successor is its own /api/v2 mount;
// the /api/v2 catalogue builds on the served table, and a /api/v2 row naming a route of /api/v1,
// fixing a body member the tool takes as an argument, or sending an argument as the one item of a
// list at no member, fails the build.
//
//nolint:paralleltest // its subtests add a tool's rows to goingToolRoutesV2, the table every server of the package reads at Register.
func TestTheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T) {
	served := &server{}
	routes := served.routes()
	declared := map[string]bool{}
	successors := map[string]string{}
	for _, row := range v1Declarations() {
		name := row.Method + " " + row.Pattern
		declared[name] = true
		if row.Successor.Method != "" {
			successors[name] = row.Successor.Method + " /api/v2" + row.Successor.Pattern
		}
	}
	for _, row := range served.routeRows() {
		if row.Versions == bothVersions {
			name := row.Method + " /api/v1" + row.Pattern
			declared[name] = true
			successors[name] = row.Method + " /api/v2" + row.Pattern
		}
	}
	awaiting := readAwaitingV2Routes(t)
	if len(goingToolRoutesV2) != len(goingToolRoutes) {
		t.Fatalf("the /api/v2 table names %d tools, the /api/v1 table %d", len(goingToolRoutesV2), len(goingToolRoutes))
	}
	for tool, rows := range goingToolRoutes {
		var want, got []string
		for _, row := range rows {
			name := row.Method + " " + row.Pattern
			if !declared[name] {
				t.Fatalf("%s: %s is no v1 row", tool, name)
			}
			next, named := successors[name]
			if !named {
				if !slices.Contains(awaiting, name) {
					t.Errorf("%s: %s names no Successor and is not on %s", tool, name, v1AwaitingV2List)
				}
				continue
			}
			if !slices.Contains(want, next) {
				want = append(want, next)
			}
		}
		for _, row := range goingToolRoutesV2[tool] {
			if name := row.Method + " " + row.Pattern; !slices.Contains(got, name) {
				got = append(got, name)
			}
		}
		sort.Strings(want)
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s names the /api/v2 rows %v, want the successors of its /api/v1 rows %v", tool, got, want)
		}
	}
	if _, err := buildGoingCatalogue(routes, apiV2); err != nil {
		t.Fatalf("build the /api/v2 catalogue of the served table: %v", err)
	}

	t.Run("a v2 row naming a route of /api/v1 fails the build", func(t *testing.T) {
		goingToolRoutesV2["dispatch_whoami"] = []goingToolRoute{{Method: http.MethodPost, Pattern: "/api/v1/projects", Path: map[string]string{}}}
		testcleanup.Add(t, func() { delete(goingToolRoutesV2, "dispatch_whoami") })
		_, err := buildGoingCatalogue(routes, apiV2)
		if err == nil || !strings.Contains(err.Error(), "dispatch_whoami: POST /api/v1/projects is no row of the route table") {
			t.Fatalf("the build answered %v, want the v1 row named as no row of the /api/v2 table", err)
		}
	})
	t.Run("a fixed body member the tool takes as an argument fails the build", func(t *testing.T) {
		goingToolRoutesV2["dispatch_search"] = []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{}, Body: map[string]any{"query": "fixed"},
		}}
		testcleanup.Add(t, func() { delete(goingToolRoutesV2, "dispatch_search") })
		_, err := buildGoingCatalogue(routes, apiV2)
		if err == nil || !strings.Contains(err.Error(), `fixes the body member "query", which is an argument of the tool`) {
			t.Fatalf("the build answered %v, want the fixed member refused", err)
		}
	})
	t.Run("an argument sent as a list at no member fails the build", func(t *testing.T) {
		goingToolRoutesV2["dispatch_search"] = []goingToolRoute{{
			Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{},
			Members: map[string]goingMember{"query": {List: true, Unsent: "the route takes no query"}},
		}}
		testcleanup.Add(t, func() { delete(goingToolRoutesV2, "dispatch_search") })
		_, err := buildGoingCatalogue(routes, apiV2)
		if err == nil || !strings.Contains(err.Error(), `dispatch_search: POST /api/v2/projects says of "query"`) {
			t.Fatalf("the build answered %v, want the list sent at no member refused", err)
		}
	})
}

// handlerDoer performs a caller's request against a handler as a person at a browser, recording
// the body each request sent.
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

// jsonMembersOf is every top-level JSON member a route's body declares, over its type or each of
// its union's arms, an embedded struct's members included (membersDeclaredBy).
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

// TestEveryV2GoingArgumentReachesAMemberItsRouteDeclares holds each /api/v2 row of the going
// catalogue to the body its route decodes: every argument of the action that the row sends lands
// on a member the route's body type declares, at the nested place the row maps it to
// (goingToolRoute.Members), so a capability check and the call judge and perform what the tool
// means, and no argument a call names is dropped by the decoder as an undeclared member.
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
		// A call takes the first row whose path it fills, so a call that takes a later row names
		// no argument an earlier row's path takes, and a call names one argument of a set the
		// tool takes one of (goingOneOfArguments). No call names the argument only the command
		// line performs, which GoingCaller.Do refuses before it builds a body (goingCLIOnly).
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
			for _, member := range undeclaredGoingMembers(body, arm, "") {
				faults = append(faults, fmt.Sprintf("%s %s %s sends %s, which %s declares no member for", action.Action, row.Method, row.Pattern, member, arm))
			}
		}
	}
	sort.Strings(faults)
	if len(faults) > 0 {
		t.Errorf("a /api/v2 row of the going catalogue sends an argument its route's body drops:\n\t%s\n"+
			"Map each to the member its route reads (goingToolRoute.Members).", strings.Join(faults, "\n\t"))
	}
}

// undeclaredGoingMembers is each member of body, by its dotted path under prefix, that the struct
// type t, or the struct an object member decodes into, declares no member for.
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

// TestAnArgumentACallSendsNowhereIsAnInputNoStepReads holds a capability check to R1 for each
// argument of a /api/v2 call that the call's body leaves out: one its row sends nowhere
// (goingMember.Unsent), and one that joins an object no other argument of the call started
// (goingMember.Joins), as a comment's document does with no quote to anchor and an issue ask's
// document with no anchor. GoingCaller.Do sends the body without them, and the check plans the
// same body and answers each as an INPUT_NOT_DECLARED gap. The controls are the arguments a row
// sends under the shape its route reads them in, each an input the step reads: a quoted comment's
// document, which joins the anchor; a board move's neighbours, in rank; a sync's one repository, as
// the list repos; and an issue ask's document, which joins the anchor the call names. Neither the
// call nor the check changes the arguments it was given.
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
			if err := json.Unmarshal(steps[0].body, &planned); err != nil {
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
