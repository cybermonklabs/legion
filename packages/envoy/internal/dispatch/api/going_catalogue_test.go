// going_catalogue_test.go holds the catalogue to the tool specs it is built from and to the
// route table it is served beside: every row a write tool names is a write of that table, and
// the actions the catalogue serves are the nineteen the answer run's decision offers.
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

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// withThrowawayToolRoutes gives one tool a set of rows for the length of a test, so a build is
// shown failing on a row that is no write of the table. It writes those rows into goingWriteTools,
// the package's own map that every server reads at Register, and takes them out at the test's
// end, so a test that calls it does not run in parallel.
func withThrowawayToolRoutes(t *testing.T, tool string, rows ...goingToolRoute) {
	t.Helper()
	if _, held := goingWriteTools[tool]; held {
		t.Fatalf("%q already names rows; name a tool the catalogue does not hold", tool)
	}
	goingWriteTools[tool] = goingWriteTool{Routes: rows, Undo: goingUndoNotUndone, Class: goingClassField, Event: goingNoEvent}
	testcleanup.Add(t, func() { delete(goingWriteTools, tool) })
}

// goingDecisionActionNames is the nineteen actions the answer run's decision offers.
// going/record_test.go says what going/decision_models.json measured, and going_tools.go why
// neither follow tool is offered.
var goingDecisionActionNames = []string{
	"dispatch_issue", "dispatch_issue_update", "dispatch_claim", "dispatch_ask", "dispatch_edit_ask",
	"dispatch_resolve_ask", "dispatch_resolve_comment",
	"dispatch_comment", "dispatch_suggest", "dispatch_message", "dispatch_send_to_agent",
	"dispatch_doc_edit", "dispatch_request_approval", "dispatch_plan_approve", "dispatch_result",
	"dispatch_artifact", "dispatch_project", "dispatch_architecture_sync", "dispatch_handoff_write",
}

// TestTheCatalogueIsTheDispatchToolsThatWrite: the catalogue holds every write tool and nothing
// else — each entry carries that spec's own description and its own argument schema, unchanged
// — every row an entry names is a write of the table the server mounts, and the actions it
// serves are the nineteen the answer run's decision offers, dispatch_review not among them.
func TestTheCatalogueIsTheDispatchToolsThatWrite(t *testing.T) {
	// Not parallel: it writes tools' rows into goingWriteTools (withThrowawayToolRoutes, and an
	// entry of its own below), the table every server of the package reads at Register.
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	catalogue, err := buildGoingCatalogue(routes, apiV1)
	if err != nil {
		t.Fatalf("build the catalogue of the served table: %v", err)
	}

	specs := make(map[string]contracts.DispatchTool, len(contracts.DispatchTools))
	for _, spec := range contracts.DispatchTools {
		specs[spec.Name] = spec
	}
	mutating := mutatingRoutes(routes, apiV1)
	for name := range goingWriteTools {
		action, held := catalogue.Lookup(name)
		if !held {
			t.Errorf("the catalogue holds no %q, a write tool", name)
			continue
		}
		spec := specs[name]
		if action.Description != spec.Description {
			t.Errorf("%q serves a description the tool spec does not: %q", name, action.Description)
		}
		if !reflect.DeepEqual(action.Request, spec.Arguments) {
			t.Errorf("%q serves arguments the tool spec does not", name)
		}
		if string(action.Example) != string(spec.Example) {
			t.Errorf("%q serves the example %s, want the tool spec's %s", name, action.Example, spec.Example)
		}
		if len(action.Routes) == 0 {
			t.Errorf("%q names no route, so nothing performs it", name)
		}
		for _, route := range action.Routes {
			if !mutating[route.Method+" "+route.Pattern] {
				t.Errorf("%q names %s %s, which is no write of the route table", name, route.Method, route.Pattern)
			}
		}
	}
	if _, held := catalogue.Lookup("dispatch_search"); held {
		t.Error("the catalogue holds dispatch_search, a tool that writes nothing")
	}

	proposed := make([]string, 0, len(catalogue.Actions()))
	for _, action := range catalogue.Actions() {
		proposed = append(proposed, action.Action)
	}
	t.Logf("the catalogue holds %d write tools and serves %d actions", len(goingWriteTools), len(proposed))
	if !slices.Equal(proposed, goingDecisionActionNames) {
		t.Fatalf("the catalogue serves the actions %v, want the nineteen the decision offers %v", proposed, goingDecisionActionNames)
	}

	t.Run("a tool naming a row the table does not hold fails the build", func(t *testing.T) {
		withThrowawayToolRoutes(t, "dispatch_whoami", goingToolRoute{
			Method: http.MethodPost, Pattern: "/api/v1/widgets/{id}/paint",
			Path: map[string]string{"id": "widget"},
		})
		_, err := buildGoingCatalogue(routes, apiV1)
		if err == nil || !strings.Contains(err.Error(), "dispatch_whoami: POST /api/v1/widgets/{id}/paint is no row of the route table") {
			t.Fatalf("the build answered %v, want the row named as no row of the table", err)
		}
	})

	t.Run("a tool naming a read row fails the build", func(t *testing.T) {
		withThrowawayToolRoutes(t, "dispatch_whoami", goingToolRoute{
			Method: http.MethodGet, Pattern: "/api/v1/projects", Path: map[string]string{},
		})
		_, err := buildGoingCatalogue(routes, apiV1)
		if err == nil || !strings.Contains(err.Error(), "dispatch_whoami: GET /api/v1/projects is no write of the route table") {
			t.Fatalf("the build answered %v, want the row named as no write", err)
		}
	})

	t.Run("rows named for a tool that does not exist fail the build", func(t *testing.T) {
		withThrowawayToolRoutes(t, "dispatch_paint_widget", goingToolRoute{
			Method: http.MethodPost, Pattern: "/api/v1/projects", Path: map[string]string{},
		})
		_, err := buildGoingCatalogue(routes, apiV1)
		if err == nil || !strings.Contains(err.Error(), "dispatch_paint_widget: no dispatch tool of that name") {
			t.Fatalf("the build answered %v, want the tool name refused", err)
		}
	})

	t.Run("a placeholder no argument of the tool fills fails the build", func(t *testing.T) {
		withThrowawayToolRoutes(t, "dispatch_whoami", goingToolRoute{
			Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/claim",
			Path: map[string]string{"key": "issue"},
		})
		_, err := buildGoingCatalogue(routes, apiV1)
		if err == nil || !strings.Contains(err.Error(), `dispatch_whoami: {key} is bound to "issue", which is no argument of the tool`) {
			t.Fatalf("the build answered %v, want the binding refused", err)
		}
	})

	t.Run("an entry naming rows for a tool whose spec binds its routes fails the build", func(t *testing.T) {
		tool := goingWriteTools["dispatch_rename_document"]
		testcleanup.Add(t, func() { goingWriteTools["dispatch_rename_document"] = tool })
		named := tool
		named.Routes = []goingToolRoute{{Method: http.MethodPatch, Pattern: "/api/v1/artifacts/{id}",
			Path: map[string]string{"id": "document"}, Translate: goingTranslateNoBody}}
		goingWriteTools["dispatch_rename_document"] = named
		_, err := buildGoingCatalogue(routes, apiV1)
		if err == nil || !strings.Contains(err.Error(), "dispatch_rename_document: its rows are stated by its entry and its spec's routes both") {
			t.Fatalf("the build answered %v, want the two statements of the rows refused", err)
		}
	})
}

// TestTheCatalogueRefusesAToolTheBarNeitherServesNorLeavesOut: find_tools answers every tool of
// Dispatch going.UnofferedTools leaves in, so a tool of Dispatch that binds no route, that neither
// goingWriteTools nor goingReadTools names and that the list does not name - a tool main adds -
// would be found by the bar's model and refused when it called it. The build refuses such a tool
// by name, as it refuses a spec that binds its routes and that neither table names; each tool the
// list names, a read tool of the table and the served table's own build are the controls.
func TestTheCatalogueRefusesAToolTheBarNeitherServesNorLeavesOut(t *testing.T) {
	t.Parallel()
	unserved := contracts.DispatchTool{Name: "dispatch_paint_widget", Arguments: []contracts.ToolField{
		{Name: "widget", Kind: contracts.ToolFieldString, Required: true},
	}}
	// Each refusal names the tool and the place a developer settles it: the list that leaves a tool
	// out for one that binds no route, the tables for one that binds its routes.
	if refusal := goingUnheldTool(unserved); !strings.HasPrefix(refusal, "dispatch_paint_widget: ") || !strings.Contains(refusal, "going.UnofferedTools") {
		t.Errorf("the build judges a tool that binds no route and that no table and no list names %q, want it refused by name, naming going.UnofferedTools", refusal)
	}
	bound := unserved
	bound.Routes = []contracts.ToolRoute{{Method: http.MethodGet, Pattern: "/api/v1/widgets/{id}", Path: map[string]string{"id": "widget"}}}
	if refusal := goingUnheldTool(bound); !strings.HasPrefix(refusal, "dispatch_paint_widget: ") || !strings.Contains(refusal, "goingWriteTools") {
		t.Errorf("the build judges a tool that binds its routes and that no table names %q, want it refused by name, naming the tables", refusal)
	}

	specs := make(map[string]contracts.DispatchTool, len(contracts.DispatchTools))
	for _, spec := range contracts.DispatchTools {
		specs[spec.Name] = spec
	}
	for name := range going.UnofferedTools {
		spec, stated := specs[name]
		if !stated {
			t.Errorf("going.UnofferedTools names %s, which is no tool of Dispatch", name)
			continue
		}
		if refusal := goingUnheldTool(spec); refusal != "" {
			t.Errorf("the build refuses %s, which going.UnofferedTools leaves out: %s", name, refusal)
		}
	}
	if refusal := goingUnheldTool(specs["dispatch_whoami"]); refusal != "" {
		t.Errorf("the build refuses dispatch_whoami, a read tool of goingReadTools: %s", refusal)
	}
	if _, err := BuildGoingCatalogue(); err != nil {
		t.Fatalf("build the catalogue of the served table: %v", err)
	}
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

// countingDoer is an HTTP client that records what it was asked to send, so a test can prove
// nothing was sent at all.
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

	// A read tool is no action of the catalogue either: the catalogue is the tools that write.
	_, err = caller.Do(context.Background(), "dispatch_search", map[string]any{"query": "astrolabe"})
	if !errors.As(err, &unknown) || unknown.Action != "dispatch_search" {
		t.Fatalf("the caller answered %v, want the read tool refused by name", err)
	}

	// A call the action's own schema refuses is the same: refused before anything is sent.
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

		// A caller that is no session fills no such row, and the refusal says what each row
		// wanted rather than sending a request to a path with a hole in it.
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

// TestACallTheBarCanNeverSendIsRefusedWithNoRequestMade: a call naming what the bar has no way to
// send - a picture file, a place given by a dispatch:// link that names no place such a write goes
// (the link of a comment, of a block or of a version of a document), a file to upload, an upload
// with no text, a closing note on an update that does not close the issue, a sync's repository not
// written as owner/name - is refused as the call's own argument error before any request, read or
// write, is made; the same call without it goes on to its requests. A picture list written empty
// names no picture, and the schema's bound refuses it first: a list of pictures holds one at least.
func TestACallTheBarCanNeverSendIsRefusedWithNoRequestMade(t *testing.T) {
	t.Parallel()
	catalogue, err := BuildGoingCatalogue()
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	const issue = "INFRA-1042"
	edit := []any{map[string]any{"op": "replace", "find": "first line", "with": "opening line"}}
	for _, tc := range []struct {
		name, action      string
		refused, sendable map[string]any
	}{
		{"a comment with a picture", "dispatch_comment",
			map[string]any{"issue": issue, "body": "Reads well.", "images": []any{"shot.png"}},
			map[string]any{"issue": issue, "body": "Reads well."}},
		{"a comment with a list of no picture", "dispatch_comment",
			map[string]any{"issue": issue, "body": "Reads well.", "images": []any{}},
			map[string]any{"issue": issue, "body": "Reads well."}},
		{"a comment placed by the link of a comment", "dispatch_comment",
			map[string]any{"issue": issue, "body": "Reads well.", "ref": "dispatch://" + issue + "/comment/1"},
			map[string]any{"issue": issue, "body": "Reads well."}},
		{"a question with a picture", "dispatch_ask",
			map[string]any{"issue": issue, "question": "Ship it?", "images": []any{"shot.png"}},
			map[string]any{"issue": issue, "question": "Ship it?"}},
		{"a message with a picture", "dispatch_message",
			map[string]any{"issue": issue, "body": "Where are we?", "images": []any{"shot.png"}},
			map[string]any{"issue": issue, "body": "Where are we?"}},
		{"a suggestion placed by the link of a block", "dispatch_suggest",
			map[string]any{"quote": "says hello", "replace_with": "says hi", "ref": "dispatch://" + issue + "/spec#b-intro"},
			map[string]any{"issue": issue, "artifact": "spec", "quote": "says hello", "replace_with": "says hi"}},
		{"an edit placed by the link of a version", "dispatch_doc_edit",
			map[string]any{"ops": edit, "ref": "dispatch://" + issue + "/artifact/notes@v2"},
			map[string]any{"issue": issue, "artifact": "notes", "ops": edit}},
		{"an upload of a file", "dispatch_artifact",
			map[string]any{"issue": issue, "name": "notes.md", "path": "notes.md"},
			map[string]any{"issue": issue, "name": "notes.md", "content": "# Notes\n"}},
		{"an upload with no text", "dispatch_artifact",
			map[string]any{"issue": issue, "name": "notes.md"},
			map[string]any{"issue": issue, "name": "notes.md", "content": "# Notes\n"}},
		{"a closing note on an update that does not close the issue", "dispatch_issue_update",
			map[string]any{"issue": issue, "status": "in_progress", "reason": "Shipped in the last release."},
			map[string]any{"issue": issue, "status": "done", "reason": "Shipped in the last release."}},
		{"a sync of a repository not written as owner/name", "dispatch_architecture_sync",
			map[string]any{"project": "INFRA", "repo": "acme"},
			map[string]any{"project": "INFRA", "repo": "acme/arch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doer := &countingDoer{}
			// In-process, as the bar calls: an upload carries its create-only condition on its
			// context, which only an in-process request takes.
			caller := GoingCaller{Catalogue: catalogue, Doer: doer}
			_, err := caller.Do(context.Background(), tc.action, tc.refused)
			var refused GoingArgumentError
			if !errors.As(err, &refused) || len(doer.requests) != 0 {
				t.Fatalf("the call answered %v after %d request(s), want it refused as its own argument error with none made", err, len(doer.requests))
			}
			if _, err := caller.Do(context.Background(), tc.action, tc.sendable); len(doer.requests) == 0 {
				t.Fatalf("the same call without what the bar cannot send answered %v with no request made, want it to go on to its requests", err)
			}
		})
	}
}

// goingAskReadDoer answers each read of an ask with ask, as GET /api/v1/asks/{id} answers it under
// "ask", or with status and a refusal's body where status is no 200, and every other request with
// 200 and no body, recording each request it is handed.
type goingAskReadDoer struct {
	ask      map[string]any
	status   int
	requests []*http.Request
}

func (d *goingAskReadDoer) Do(request *http.Request) (*http.Response, error) {
	d.requests = append(d.requests, request)
	if request.Method != http.MethodGet || !strings.HasPrefix(request.URL.Path, "/api/v1/asks/") {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: request}, nil
	}
	body := []byte(`{"code":"NOT_FOUND","message":"ask not found"}`)
	if d.status == http.StatusOK {
		var err error
		if body, err = json.Marshal(map[string]any{"ask": d.ask}); err != nil {
			return nil, err
		}
	}
	return &http.Response{StatusCode: d.status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
}

// TestAnAnswerToAnApprovalRequestIsRefusedWithNoAnswerSent: dispatch_answer reads the ask it
// answers first, and an approval request - whose answer is a review of a document version, which
// the person records on the document's page and which the answer route would record as that
// review - is refused as the call's own argument error, in the words `dispatch answer` refuses it
// with, naming the document and the version where the ask names them, with nothing sent but that
// read. An ask the read refuses is refused with the read's refusal, and nothing is sent to the
// answer route. A question is the control: its answer is sent to the answer route.
func TestAnAnswerToAnApprovalRequestIsRefusedWithNoAnswerSent(t *testing.T) {
	t.Parallel()
	catalogue, err := BuildGoingCatalogue()
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	const ask = "01234567-0000-4000-8000-000000000001"
	arguments := map[string]any{"ask": "dispatch://DSP-1/ask/" + ask, "edited_at": "null", "options": []any{"Approve"}}
	answered := func(doer *goingAskReadDoer) bool {
		for _, request := range doer.requests {
			if request.Method == http.MethodPost && request.URL.Path == "/api/v1/asks/"+ask+"/answer" {
				return true
			}
		}
		return false
	}
	call := func(doer *goingAskReadDoer) error {
		_, err := GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}.Do(context.Background(), "dispatch_answer", arguments)
		return err
	}

	for _, tc := range []struct {
		name     string
		approval map[string]any
		what     string
	}{
		{"naming its document and version", map[string]any{"name": "spec.md", "version": 3}, "spec.md at version 3"},
		{"naming no document", nil, "a document"},
	} {
		t.Run("an approval request "+tc.name, func(t *testing.T) {
			read := map[string]any{"id": ask, "kind": "approval"}
			if tc.approval != nil {
				read["approval"] = tc.approval
			}
			doer := &goingAskReadDoer{ask: read, status: http.StatusOK}
			err := call(doer)
			want := "ask " + ask + " is an approval request: its answer is a review of " + tc.what +
				", which dispatch answer does not record. The person reviews that version on the document's page in Dispatch, which answers the request."
			var refused GoingArgumentError
			if !errors.As(err, &refused) || refused.Reason != want {
				t.Fatalf("the answer answered %v, want it refused as %q", err, want)
			}
			if answered(doer) || len(doer.requests) != 1 || doer.requests[0].URL.Path != "/api/v1/asks/"+ask {
				t.Fatalf("the refused answer made %d request(s), want the ask's read alone and no answer sent", len(doer.requests))
			}
		})
	}

	t.Run("an ask the read refuses", func(t *testing.T) {
		doer := &goingAskReadDoer{status: http.StatusNotFound}
		var refused goingRefusal
		if err := call(doer); !errors.As(err, &refused) || refused.Status != http.StatusNotFound {
			t.Fatalf("the answer answered %v, want the read's 404", err)
		}
		if answered(doer) {
			t.Fatal("an answer to an ask the read refused was sent")
		}
	})

	t.Run("a question, the control", func(t *testing.T) {
		doer := &goingAskReadDoer{ask: map[string]any{"id": ask, "kind": "question"}, status: http.StatusOK}
		if err := call(doer); err != nil {
			t.Fatalf("the answer to a question answered %v", err)
		}
		if !answered(doer) {
			t.Fatalf("the answer to a question made %d request(s), and none to the answer route", len(doer.requests))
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
	if len(doer.requests) != 0 {
		t.Fatalf("the caller sent %d request(s) for a call no row takes", len(doer.requests))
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

// TestAGoingRelationOutsideBothEdgeFamiliesFails: a catalogue entry names the relations its
// verbs write, and a name in neither edge family — the global relation names
// (model.GraphEdgeKinds) and the `block[]` attributes of the typed blocks (pmdoc.LinkKinds) — is
// refused, so no entry can promise an edge the graph has no kind for.
func TestAGoingRelationOutsideBothEdgeFamiliesFails(t *testing.T) {
	// Not parallel: it adds a tool's rows to goingWriteTools (withThrowawayToolRoutes), the table every
	// server of the package reads at Register.
	families := edgeFamilies()
	for _, relation := range append(slices.Clone(model.GraphEdgeKinds), pmdoc.LinkKinds()...) {
		if !slices.Contains(families, relation) {
			t.Errorf("the catalogue reads no %q, which one of the two edge families declares", relation)
		}
	}
	if slices.Contains(families, "reminds_of") {
		t.Fatal("reminds_of is a relation one of the edge families declares; pick a name neither has")
	}

	withThrowawayToolRoutes(t, "dispatch_whoami", goingToolRoute{
		Method: http.MethodPost, Pattern: "/api/v1/projects", Path: map[string]string{},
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
		if body.Total != len(body.Actions) || body.Total != len(goingDecisionActionNames) {
			t.Fatalf("the catalogue served %d of %d actions, want the %d the decision offers", len(body.Actions), body.Total, len(goingDecisionActionNames))
		}
		for _, action := range body.Actions {
			if action.Action != "dispatch_issue" {
				continue
			}
			want := ""
			for _, tool := range contracts.DispatchTools {
				if tool.Name == action.Action {
					want = tool.Description
				}
			}
			if want == "" || action.Description != want {
				t.Fatalf("the issue create's description is %q, want the tool spec's own, %q", action.Description, want)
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
		// A write tool whose /api/v2 rows await their routes - one goingToolRoutesV2 names with no
		// row, or one it does not name, as every write tool added after /api/v2 began, the
		// reasoning writes among them - is served no action.
		actions := map[string]goingActionV2{}
		for _, action := range body.Items {
			actions[action.Action] = action
		}
		performed := 0
		for tool, rows := range goingToolRoutesV2 {
			_, served := actions[tool]
			switch {
			case len(rows) > 0:
				performed++
			case served:
				t.Errorf("the catalogue serves %s, whose /api/v2 rows await their routes, so nothing can perform it", tool)
			}
		}
		for tool := range goingWriteTools {
			if _, named := goingToolRoutesV2[tool]; !named {
				if _, served := actions[tool]; served {
					t.Errorf("the catalogue serves %s, which the /api/v2 table names no row of, so nothing can perform it", tool)
				}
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

// goingV2SuccessorProblems is every way the /api/v2 table breaks the rule
// TestTheV2GoingTableIsTheSuccessorsOfTheV1Table states, read against routes, the served table,
// awaiting, the awaiting list, and v2Only, the rows that answer no /api/v1 row (goingV2OnlyRows),
// one line each, so a control can hand it another v2Only and see the same check refuse it.
// The served routes include both mounts of a dual-version row, each /api/v1 mount with its own
// /api/v2 successor, including a document's restore.
func goingV2SuccessorProblems(routes []apiRoute, awaiting []string, v2Only map[string][]string) []string {
	var problems []string
	report := func(format string, arguments ...any) {
		problems = append(problems, fmt.Sprintf(format, arguments...))
	}
	declared, mountedV2 := map[string]bool{}, map[string]bool{}
	successors, answering := map[string]string{}, map[string]bool{}
	for _, row := range routes {
		name := row.Method + " " + row.Pattern
		switch {
		case row.Version == apiV2:
			mountedV2[name] = true
		case row.Version == apiV1:
			declared[name] = true
			if row.Successor.Method != "" {
				next := row.Successor.Method + " /api/v2" + row.Successor.Pattern
				successors[name] = next
				answering[next] = true
			}
		}
	}
	specs := make(map[string]contracts.DispatchTool, len(contracts.DispatchTools))
	for _, spec := range contracts.DispatchTools {
		specs[spec.Name] = spec
	}
	for tool := range goingToolRoutesV2 {
		written, writes := goingWriteTools[tool]
		if !writes {
			report("the /api/v2 table names %s, which is no write tool of the /api/v1 table", tool)
			continue
		}
		var want, got []string
		rows, _ := goingToolRows(specs[tool], written.Routes, written.UndoRoutes)
		for _, row := range rows {
			name := row.Method + " " + row.Pattern
			if !declared[name] {
				report("%s: %s is no v1 row", tool, name)
				continue
			}
			if slices.Contains(slices.Collect(maps.Values(row.Path)), goingSendIssue) {
				continue
			}
			next, named := successors[name]
			if !named {
				if !slices.Contains(awaiting, name) {
					report("%s: %s names no Successor and is not on %s", tool, name, v1AwaitingV2List)
				}
				continue
			}
			if !slices.Contains(want, next) {
				want = append(want, next)
			}
		}
		for _, name := range v2Only[tool] {
			if !slices.Contains(want, name) {
				want = append(want, name)
			}
		}
		for _, row := range goingToolRoutesV2[tool] {
			name := row.Method + " " + row.Pattern
			if slices.Contains(slices.Collect(maps.Values(row.Path)), goingSendIssue) {
				report("%s: %s binds %s, the issue the bar's plan names, which no call of the tool fills", tool, name, goingSendIssue)
			}
			if !slices.Contains(got, name) {
				got = append(got, name)
			}
		}
		sort.Strings(want)
		sort.Strings(got)
		if !slices.Equal(got, want) {
			report("%s names the /api/v2 rows %v, want the successors of its /api/v1 rows and the rows goingV2OnlyRows names, %v", tool, got, want)
		}
	}
	for tool, names := range v2Only {
		if _, named := goingToolRoutesV2[tool]; !named {
			report("goingV2OnlyRows names rows of %s, which the /api/v2 table names no row of", tool)
		}
		for _, name := range names {
			switch {
			case !mountedV2[name]:
				report("goingV2OnlyRows names %s for %s, which /api/v2 does not serve", name, tool)
			case answering[name]:
				report("goingV2OnlyRows names %s for %s, which a /api/v1 route names as its Successor", name, tool)
			}
		}
	}
	return problems
}

// TestTheV2GoingTableIsTheSuccessorsOfTheV1Table: every tool the /api/v2 table names is a write
// tool of the /api/v1 table (goingWriteTools, which holds more tools besides, with no /api/v2 row
// yet), and each such tool's /api/v2 rows are the routes that answer its /api/v1 rows under
// /api/v2 (each v1 row's Successor) and the rows goingV2OnlyRows names for it, no more and no
// fewer, but for a /api/v1 row whose path the bar's plan fills (goingSendIssue): no call of the
// tool names that issue, so no /api/v2 row binds it; a row goingV2OnlyRows names is a route
// /api/v2 serves that no /api/v1 route names as its Successor; a /api/v1 row that names no
// Successor has no /api/v2 route to answer it and must be on the awaiting list
// (testdata/v1-awaiting-v2-routes.txt); a row served at both versions, as a document's restore is,
// names its own /api/v2 mount as its successor; the /api/v2 catalogue builds on the served table, and a
// /api/v2 row naming a route of /api/v1, fixing a body member the tool takes as an argument, or
// sending a header its call does not name, fails the build.
func TestTheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T) {
	// Not parallel: its subtests add a tool's rows to goingToolRoutesV2, the table every server of
	// the package reads at Register.
	served := &server{}
	routes := served.routes()
	awaiting := readAwaitingV2Routes(t)
	for _, problem := range goingV2SuccessorProblems(routes, awaiting, goingV2OnlyRows) {
		t.Error(problem)
	}
	if _, err := buildGoingCatalogue(routes, apiV2); err != nil {
		t.Fatalf("build the /api/v2 catalogue of the served table: %v", err)
	}

	t.Run("a v2 row that answers no v1 row and goingV2OnlyRows does not name fails", func(t *testing.T) {
		v2Only := maps.Clone(goingV2OnlyRows)
		delete(v2Only, "dispatch_edit_comment")
		problems := goingV2SuccessorProblems(routes, awaiting, v2Only)
		const want = "dispatch_edit_comment names the /api/v2 rows [PATCH /api/v2/comments/{id} PUT /api/v2/comments/{id}/body], " +
			"want the successors of its /api/v1 rows and the rows goingV2OnlyRows names, [PATCH /api/v2/comments/{id}]"
		if !slices.Contains(problems, want) {
			t.Fatalf("leaving the body's PUT out of goingV2OnlyRows answered %q, want %q", problems, want)
		}
	})
	t.Run("goingV2OnlyRows naming a successor fails", func(t *testing.T) {
		v2Only := maps.Clone(goingV2OnlyRows)
		v2Only["dispatch_edit_comment"] = []string{"PUT /api/v2/comments/{id}/body", "PATCH /api/v2/comments/{id}"}
		problems := goingV2SuccessorProblems(routes, awaiting, v2Only)
		const want = "goingV2OnlyRows names PATCH /api/v2/comments/{id} for dispatch_edit_comment, which a /api/v1 route names as its Successor"
		if !slices.Contains(problems, want) {
			t.Fatalf("naming the PATCH in goingV2OnlyRows answered %q, want %q", problems, want)
		}
	})
	// withHeaders is the served table with row's GoingHeaders set to headers, on a copy.
	withHeaders := func(t *testing.T, row string, headers map[string]string) []apiRoute {
		t.Helper()
		changed := slices.Clone(routes)
		for index, route := range changed {
			if route.Version == apiV2 && route.Method+" "+route.Pattern == row {
				changed[index].GoingHeaders = headers
				return changed
			}
		}
		t.Fatalf("the served table holds no /api/v2 row %s", row)
		return nil
	}
	t.Run("a header on the row a call takes without naming its argument fails the build", func(t *testing.T) {
		_, err := buildGoingCatalogue(withHeaders(t, "PATCH /api/v2/comments/{id}", map[string]string{"If-Match": "etag"}), apiV2)
		if err == nil || !strings.Contains(err.Error(), `dispatch_edit_comment: PATCH /api/v2/comments/{id} sends "etag" as If-Match, and the row is not the one a call takes by naming "etag"`) {
			t.Fatalf("the build answered %v, want the PATCH's header refused", err)
		}
	})
	t.Run("a header bound on a row the catalogue does not hold fails the build", func(t *testing.T) {
		_, err := buildGoingCatalogue(withHeaders(t, "GET /api/v2/openapi", map[string]string{"If-Match": "etag"}), apiV2)
		if err == nil || !strings.Contains(err.Error(), "GoingHeaders binds a header of GET /api/v2/openapi, which is no /api/v2 row of the catalogue") {
			t.Fatalf("the build answered %v, want the binding of no row refused", err)
		}
	})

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

// TestTheV2CommentEditRoutesChooseByETagPresence holds the edit's two guards to every spelling
// of presence: a named etag, even an empty or null one the action's schema will refuse, takes the
// PUT alone and never the PATCH. Only an absent etag takes the PATCH.
func TestTheV2CommentEditRoutesChooseByETagPresence(t *testing.T) {
	t.Parallel()
	catalogue, err := buildGoingCatalogue((&server{}).routes(), apiV2)
	if err != nil {
		t.Fatalf("build the /api/v2 catalogue: %v", err)
	}
	edit, held := catalogue.Lookup("dispatch_edit_comment")
	if !held || len(edit.Routes) != 2 {
		t.Fatalf("the /api/v2 catalogue holds the edit %+v, want its two rows", edit)
	}
	for _, test := range []struct {
		name    string
		etag    any
		present bool
	}{
		{"absent", nil, false},
		{"the ETag read", `"1-body"`, true},
		{"empty", "", true},
		{"null", nil, true},
		{"false", false, true},
		{"zero", 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			arguments := map[string]any{"comment": goingGuardUUID(1), "body": "The edited body."}
			wantMethod, wantPattern := http.MethodPatch, "/api/v2/comments/{id}"
			if test.present {
				arguments["etag"] = test.etag
				wantMethod, wantPattern = http.MethodPut, "/api/v2/comments/{id}/body"
			}
			taken := 0
			for _, route := range edit.Routes {
				if route.takes(arguments) {
					taken++
					if route.Method != wantMethod || route.Pattern != wantPattern {
						t.Errorf("etag %s takes %s %s, want %s %s", test.name, route.Method, route.Pattern, wantMethod, wantPattern)
					}
				}
			}
			if taken != 1 {
				t.Fatalf("etag %s takes %d rows, want exactly one", test.name, taken)
			}
			route, _, chosen := chooseGoingRoute(edit, arguments, "")
			if !chosen || route.Method != wantMethod || route.Pattern != wantPattern {
				t.Fatalf("etag %s chooses %s %s (%v), want %s %s", test.name, route.Method, route.Pattern, chosen, wantMethod, wantPattern)
			}
		})
	}
}

// TestTheServedV2CommentEditRowsKeepTheETagPrecondition follows the served catalogue's own
// guards and header bindings against the real routes. An etag names the body PUT: leaving its
// If-Match out is 400 PRECONDITION_REQUIRED, a matching tag writes and a stale tag is 409
// PRECONDITION_FAILED with nothing changed. GoingCaller sends that same header and no etag body
// member or in-process condition, and a call naming no etag still sends the PATCH.
func TestTheServedV2CommentEditRowsKeepTheETagPrecondition(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "A catalogue edit held to its read", "Context\n")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma."}, "alice")
	response := dispatchRequest(t, handler, http.MethodGet, goingActionsPath, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the catalogue: %d %s", response.Code, response.Body.String())
	}
	actions := decodeBody[page[goingActionV2]](t, response)
	at := slices.IndexFunc(actions.Items, func(action goingActionV2) bool { return action.Action == "dispatch_edit_comment" })
	if at < 0 {
		t.Fatalf("the served catalogue holds no dispatch_edit_comment: %s", response.Body.String())
	}
	edit := actions.Items[at]
	if len(edit.Routes) != 2 {
		t.Fatalf("the served edit names the rows %+v, want the PATCH and the body PUT", edit.Routes)
	}
	patch, put := edit.Routes[0], edit.Routes[1]
	if patch.Method != http.MethodPatch || patch.Pattern != "/api/v2/comments/{id}" ||
		patch.WhenArgument != "etag" || patch.WhenPresent == nil || *patch.WhenPresent || len(patch.Headers) != 0 || len(patch.Body) != 0 {
		t.Fatalf("the first edit row is %+v, want the PATCH taken only when etag is absent, with no headers or fixed body", patch)
	}
	if put.Method != http.MethodPut || put.Pattern != "/api/v2/comments/{id}/body" ||
		put.WhenArgument != "etag" || put.WhenPresent == nil || !*put.WhenPresent ||
		!reflect.DeepEqual(put.Headers, map[string]string{"If-Match": "etag"}) || len(put.Body) != 0 ||
		!strings.Contains(put.Description, "etag") || !strings.Contains(put.Description, "If-Match") {
		t.Fatalf("the second edit row is %+v, want the body's PUT taken when etag is present, and etag sent as If-Match", put)
	}
	for _, field := range []string{"body", "blocks", "base_revision", "etag"} {
		if !slices.ContainsFunc(edit.Request, func(argument contracts.ToolField) bool { return argument.Name == field }) {
			t.Fatalf("the served edit's arguments hold no %s", field)
		}
	}
	etagField := edit.Request[slices.IndexFunc(edit.Request, func(argument contracts.ToolField) bool { return argument.Name == "etag" })]
	if etagField.Min == nil || *etagField.Min != 1 {
		t.Fatalf("the served edit's etag field is %+v, want its minimum of one character", etagField)
	}
	selectRow := func(arguments map[string]any) goingRouteV2 {
		t.Helper()
		for _, row := range edit.Routes {
			_, present := arguments[row.WhenArgument]
			if row.WhenArgument == "" || row.WhenPresent != nil && *row.WhenPresent == present {
				return row
			}
		}
		t.Fatalf("the served rows %+v take no call %v", edit.Routes, arguments)
		return goingRouteV2{}
	}
	follow := func(arguments map[string]any, headers bool) *httptest.ResponseRecorder {
		t.Helper()
		row := selectRow(arguments)
		body := maps.Clone(arguments)
		delete(body, "comment")
		for _, pick := range edit.Routes {
			delete(body, pick.WhenArgument)
		}
		for _, argument := range row.Headers {
			delete(body, argument)
		}
		maps.Copy(body, row.Body)
		request := newDispatchRequest(t, row.Method, strings.ReplaceAll(row.Pattern, "{id}", comment.ID), body, "alice")
		if headers {
			for header, argument := range row.Headers {
				value, _ := arguments[argument].(string)
				request.Header.Set(header, value)
			}
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	_, etag := commentBodyRead(t, handler, comment.ID)
	const edited = "Alpha.\n\nGamma.\n\nBeta, said otherwise."
	arguments := map[string]any{"comment": comment.ID, "body": edited, "etag": etag,
		"blocks": carriedBlocks("b1", 0, "b3", 8, "b2", 16)}
	before := commentBodyState(t, handler, database, issue.Key, comment.ID)
	requireBodyRefusal(t, "the catalogue's etag row without If-Match", follow(arguments, false), apicode.PreconditionRequired)
	if after := commentBodyState(t, handler, database, issue.Key, comment.ID); after != before {
		t.Fatalf("following the etag row without its header changed the comment:\n%s\nwant:\n%s", after, before)
	}
	written, current, _ := commentBodyWriteAnswer(t, "the catalogue's etag row at the matching tag", follow(arguments, true))
	if written.Body != edited || current == etag {
		t.Fatalf("the matching catalogue edit answered %q under %s, want %q under a tag other than %s", written.Body, current, edited, etag)
	}
	requireCommentBlocks(t, database, comment.ID, "the catalogue's conditional edit", "b1@1 b3@1 b2@2", 2)
	stale := map[string]any{"comment": comment.ID, "body": "Words at the old tag.", "etag": etag}
	before = commentBodyState(t, handler, database, issue.Key, comment.ID)
	requireBodyRefusal(t, "the catalogue's etag row at the stale tag", follow(stale, true), apicode.PreconditionFailed)
	if after := commentBodyState(t, handler, database, issue.Key, comment.ID); after != before {
		t.Fatalf("following the etag row at the stale tag changed the comment:\n%s\nwant:\n%s", after, before)
	}
	unconditional := map[string]any{"comment": comment.ID, "body": "The PATCH without an etag."}
	if row := selectRow(unconditional); row.Method != patch.Method || row.Pattern != patch.Pattern {
		t.Fatalf("the served rows select %+v for a call without etag, want the PATCH", row)
	}
	if answer := follow(unconditional, true); answer.Code != http.StatusOK {
		t.Fatalf("the catalogue's row without etag answered %d %s, want the PATCH's 200", answer.Code, answer.Body.String())
	}
	if read, _ := commentBodyRead(t, handler, comment.ID); read.Body != unconditional["body"] {
		t.Fatalf("the catalogue's PATCH left the body %q, want %q", read.Body, unconditional["body"])
	}

	doer := &handlerDoer{handler: handler, login: "alice"}
	caller := GoingCaller{Catalogue: served.goingV2, BaseURL: "https://dispatch.invalid", Doer: doer}
	call := func(arguments map[string]any, status int, code string) {
		t.Helper()
		beforeSends := len(doer.sent)
		answer, err := caller.Do(t.Context(), edit.Action, arguments)
		if err != nil {
			t.Fatalf("the /api/v2 caller's edit %v: %v", arguments, err)
		}
		body, err := io.ReadAll(answer.Body)
		answer.Body.Close()
		if err != nil || answer.StatusCode != status {
			t.Fatalf("the /api/v2 caller's edit %v answered %d %s (%v), want %d", arguments, answer.StatusCode, body, err, status)
		}
		if code != "" {
			var refusal errorBody
			if err := json.Unmarshal(body, &refusal); err != nil || refusal.Code != code {
				t.Fatalf("the /api/v2 caller's refusal is %s (%v), want %s", body, err, code)
			}
		}
		row := selectRow(arguments)
		if len(doer.sent) != beforeSends+1 || answer.Request.Method != row.Method ||
			answer.Request.URL.Path != strings.ReplaceAll(row.Pattern, "{id}", comment.ID) {
			t.Fatalf("the /api/v2 caller made %d requests, last %s %s, want one %s %s",
				len(doer.sent)-beforeSends, answer.Request.Method, answer.Request.URL.Path, row.Method, row.Pattern)
		}
		wantTag, _ := arguments["etag"].(string)
		if got := answer.Request.Header.Get("If-Match"); got != wantTag {
			t.Fatalf("the /api/v2 caller sent If-Match %q, want %q", got, wantTag)
		}
		if condition := goingConditionOf(answer.Request); !reflect.DeepEqual(condition, goingCondition{}) {
			t.Fatalf("the /api/v2 caller sent in-process condition %+v, want none", condition)
		}
		sent := doer.sent[len(doer.sent)-1]
		if !reflect.DeepEqual(sent, map[string]any{"body": arguments["body"]}) {
			t.Fatalf("the /api/v2 caller sent the body %v, want the new body alone", sent)
		}
	}
	_, current = commentBodyRead(t, handler, comment.ID)
	call(map[string]any{"comment": comment.ID, "body": "The caller's conditional PUT.", "etag": current}, http.StatusOK, "")
	if read, _ := commentBodyRead(t, handler, comment.ID); read.Body != "The caller's conditional PUT." {
		t.Fatalf("the /api/v2 caller's matching PUT left the body %q", read.Body)
	}
	before = commentBodyState(t, handler, database, issue.Key, comment.ID)
	call(map[string]any{"comment": comment.ID, "body": "The caller at the stale tag.", "etag": current},
		apicode.PreconditionFailed.Status(), apicode.PreconditionFailed.Name())
	if after := commentBodyState(t, handler, database, issue.Key, comment.ID); after != before {
		t.Fatalf("the /api/v2 caller's stale edit changed the comment:\n%s\nwant:\n%s", after, before)
	}
	call(map[string]any{"comment": comment.ID, "body": "The caller's PATCH without an etag."}, http.StatusOK, "")
	if read, _ := commentBodyRead(t, handler, comment.ID); read.Body != "The caller's PATCH without an etag." {
		t.Fatalf("the /api/v2 caller's PATCH left the body %q", read.Body)
	}
	for _, arguments := range []map[string]any{
		{"comment": comment.ID, "body": "An empty tag.", "etag": ""},
		{"comment": comment.ID, "body": "A null tag.", "etag": nil},
		{"comment": comment.ID, "body": "Two revision arguments.", "etag": current, "base_revision": 1},
	} {
		beforeSends := len(doer.sent)
		before = commentBodyState(t, handler, database, issue.Key, comment.ID)
		_, err := caller.Do(t.Context(), edit.Action, arguments)
		var refused GoingArgumentError
		if !errors.As(err, &refused) || len(doer.sent) != beforeSends {
			t.Fatalf("the /api/v2 caller's invalid edit %v answered %v after %d request(s), want a GoingArgumentError before any", arguments, err, len(doer.sent)-beforeSends)
		}
		if after := commentBodyState(t, handler, database, issue.Key, comment.ID); after != before {
			t.Fatalf("the /api/v2 caller's invalid edit changed the comment:\n%s\nwant:\n%s", after, before)
		}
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
