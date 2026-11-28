package dispatch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

// TestPlanTreeReadsEveryPageAtTheVersion catches a lost page or relation, addresses resolved
// against the wrong document, and a block read from the head or with a different body cut.
func TestPlanTreeReadsEveryPageAtTheVersion(t *testing.T) {
	const issue = "ACME-1"
	const cursor = "block:a +/#"
	const primary = "dispatch://ACME-1/spec"
	const other = "dispatch://ACME-1/artifact/extra-md"
	const planRef = "dispatch://ACME-1/artifact/plan-md"
	const verification = "dispatch://ACME-1/artifact/verification-md"
	const room = "dispatch://ACME-1/tree"
	const taskID = "ACME-1/tree-2#a"
	const requirementID = "ACME-1/tree-2#r1"
	const roleID = `role # & "x"`
	const roleNodeID = "ACME-1/extra-md#" + roleID
	const childID = "ACME-2/tree#a"
	const taskText = "::::plan_task{#a steps=\"implementer reviewer\" needs=\"dispatch://ACME-1/artifact/extra-md#b-role\" future_attribute=\"&lt;&amp;&#x22;&gt;&#xA;&#xD;\"}\nDo it.  \n\n:::note\nAn example.\n:::\n::::"
	const roleText = ":::plan_role{id=\"role # &amp; &#x22;x&#x22;\"}\nOwn the review.\n:::"
	taskEnd := map[string]string{"kind": "block", "id": taskID}
	roleEnd := map[string]string{"kind": "block", "id": roleNodeID}
	childEnd := map[string]string{"kind": "block", "id": childID, "issue": "ACME-2"}
	requirementEnd := map[string]string{"kind": "block", "id": requirementID}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet {
			t.Fatalf("request = %s %s, want GET", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v1/issues/ACME-1":
			writeJSON(t, w, map[string]any{
				"queries": []map[string]string{
					{"query": "spec", "artifact_id": "spec-1"},
					{"query": "plan", "artifact_id": "PLAN-1"},
					{"query": "verification", "artifact_id": "VERIFICATION-1"},
					{"query": "decisions", "artifact_id": "decisions-1"},
				},
				"artifacts": []map[string]any{
					{"id": "spec-1", "slug": "spec-md", "primary": true},
					{"id": "plan-1", "slug": "plan-md"},
					{"id": "verification-1", "slug": "verification-md"},
					{"id": "extra-1", "slug": "extra-md", "primary": false},
				},
			})
		case "/api/v1/issues/ACME-1/tree":
			q := r.URL.Query()
			if q.Get("view") != "plan" || q.Get("v") != "3" {
				t.Fatalf("tree query = %v, want view=plan and v=3", q)
			}
			page := map[string]any{"issue": issue, "view": "plan", "version": 3, "converted": true}
			switch {
			case !q.Has("cursor"):
				// The first page refers to room blocks without giving the room slug in a node.
				page["nodes"] = []map[string]any{
					{"kind": "block", "id": roleNodeID, "block_id": roleID, "supertag": "plan_role", "role": "query", "issue": issue,
						"parent": requirementEnd, "text": roleText},
				}
				page["tuples"] = []map[string]any{{"kind": "part_of", "from": roleEnd, "to": requirementEnd}}
				page["cursor"] = cursor
			case q.Get("cursor") == cursor:
				page["nodes"] = []map[string]any{
					{"kind": "block", "id": taskID, "block_id": "a", "supertag": "plan_task", "role": "query", "parent": roleEnd,
						"text": taskText, "attributes": map[string]string{"steps": "planner"}, "plan": map[string]any{"position": 999},
						"document": map[string]any{"artifact_id": "plan-1", "slug": "plan-md", "position": 0}},
					{"kind": "block", "id": childID, "block_id": "a", "supertag": "plan_task", "role": "query", "issue": "ACME-2", "text": "not our plan",
						"document": map[string]any{"artifact_id": "plan-2", "slug": "plan-md", "position": 0}},
					{"kind": "block", "id": requirementID, "block_id": "r1", "supertag": "requirement", "role": "context",
						"document": map[string]any{"artifact_id": "spec-1", "slug": "spec-md", "position": 0}},
				}
				page["tuples"] = []map[string]any{{"kind": "needs", "from": taskEnd, "to": childEnd}}
				page["cursor"] = nil
			default:
				t.Fatalf("cursor = %q, want %q", q.Get("cursor"), cursor)
			}
			writeJSON(t, w, page)
		case "/api/v1/artifacts/plan-1/versions/3":
			if r.URL.Query().Get("blocks") != "true" {
				t.Fatalf("document query = %v, want blocks=true", r.URL.Query())
			}
			writeJSON(t, w, map[string]any{"number": 3, "markdown": taskText + "\n", "blocks": []map[string]any{{
				"id": "a", "type": "plan_task", "from": 0, "to": len(taskText), "attributes": []map[string]string{
					{"name": "steps", "value": "implementer reviewer"},
					{"name": "needs", "value": "dispatch://ACME-1/artifact/extra-md#b-role"},
					{"name": "future_attribute", "value": "<&\">\n\r"},
				},
			}}})
		case "/api/v1/artifacts/plan-1":
			writeJSON(t, w, map[string]string{"issue_key": issue})
		default:
			t.Fatalf("unexpected request %s", r.URL)
		}
	}))
	defer server.Close()
	client := New(server.URL, BearerTransport(dispatchToken, nil))

	tree, err := client.PlanTree(context.Background(), issue, "plan-1", 3)
	if err != nil {
		t.Fatal(err)
	}
	document, err := client.PlanDocument(context.Background(), "plan-1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(document.Blocks) != 1 || document.Blocks[0].Text != "Do it.  \n\n:::note\nAn example.\n:::" {
		t.Fatalf("document blocks = %+v, want exactly the task body, with spaces and inner fence", document.Blocks)
	}
	task := TreeEnd{Kind: "block", ID: taskID, Document: room, BlockID: "a"}
	requirement := TreeEnd{Kind: "block", ID: requirementID, Document: room, BlockID: "r1"}
	otherEnd := TreeEnd{Kind: "block", ID: roleNodeID, Document: other, BlockID: roleID}
	foreign := TreeEnd{Kind: "block", ID: childID}
	want := PlanTree{Issue: issue, Room: []string{primary, planRef, verification}, Nodes: []TreeNode{
		{Kind: "block", ID: roleNodeID, BlockID: roleID, Parent: &requirement, Document: other,
			Block: &DocumentBlock{ID: roleID, Type: "plan_role", Text: "Own the review.", Attributes: map[string]string{}}},
		{Kind: "block", ID: taskID, BlockID: "a", Parent: &otherEnd, Document: room, Block: &document.Blocks[0]},
		{Kind: "block", ID: childID, BlockID: "a"},
		{Kind: "block", ID: requirementID, BlockID: "r1", Document: room},
	}, Tuples: []TreeTuple{{Kind: "part_of", From: otherEnd, To: requirement}, {Kind: "needs", From: task, To: foreign}}}
	if !reflect.DeepEqual(tree, want) {
		t.Errorf("tree = %+v, want %+v", tree, want)
		for i, node := range tree.Nodes {
			if i < len(want.Nodes) && !reflect.DeepEqual(node, want.Nodes[i]) {
				t.Errorf("node %d = %+v (block %+v), want %+v (block %+v)", i, node, node.Block, want.Nodes[i], want.Nodes[i].Block)
			}
		}
	}
}

// TestPlanTreeDistinguishesFallbackFromFailedReads catches fallback on a failed read, a page
// from the wrong cut, a paging loop, or malformed text or ids at the cut.
func TestPlanTreeDistinguishesFallbackFromFailedReads(t *testing.T) {
	const issuePath = "/api/v1/issues/ACME-1"
	for _, tc := range []struct {
		name        string
		issue       map[string]any
		issueStatus int
		treeStatus  int
		page        map[string]any
		pages       int32
		fallback    bool
		code        string
		reason      string
	}{
		{name: "no queries member", issue: map[string]any{}, fallback: true, reason: "answers no queries"},
		{name: "no plan row", issue: map[string]any{"queries": []any{}}, fallback: true, reason: `no plan query artifact for "plan-1"`},
		{name: "another artifact", issue: map[string]any{"queries": []map[string]string{{"query": "plan", "artifact_id": "other-1"}}}, fallback: true, reason: `"other-1", not "plan-1"`},
		{name: "issue read refusal", issueStatus: http.StatusForbidden, issue: map[string]any{"code": "FORBIDDEN", "error": "not allowed"}, code: "FORBIDDEN"},
		{name: "no route", pages: 1, treeStatus: http.StatusNotFound, page: map[string]any{"code": "NOT_FOUND", "error": "no route for GET /api/v1/issues/ACME-1/tree"}, fallback: true, code: "NOT_FOUND", reason: "no tree route"},
		{name: "no query version", pages: 1, treeStatus: http.StatusNotFound, page: map[string]any{"code": "QUERY_VERSION_NOT_FOUND", "error": "no such version"}, fallback: true, code: "QUERY_VERSION_NOT_FOUND", reason: "holds version 3"},
		{name: "unrecorded version", pages: 1, treeStatus: http.StatusNotFound, page: map[string]any{"code": "QUERY_VERSION_NOT_RECORDED", "error": "not recorded"}, code: "QUERY_VERSION_NOT_RECORDED"},
		{name: "no such issue", pages: 1, treeStatus: http.StatusNotFound, page: map[string]any{"code": "NOT_FOUND", "error": "issue not found"}, code: "NOT_FOUND"},
		{name: "wrong version", pages: 1, page: map[string]any{"version": 4}, reason: "version 4"},
		{name: "null version", pages: 1, page: map[string]any{"version": nil}, reason: "version null"},
		{name: "wrong issue", pages: 1, page: map[string]any{"issue": "ACME-2"}, reason: `issue "ACME-2"`},
		{name: "wrong view", pages: 1, page: map[string]any{"view": "spec"}, reason: `view "spec"`},
		{name: "repeated cursor", pages: 2, page: map[string]any{"cursor": "same"}, reason: `repeated cursor "same"`},
		{name: "not typed text", pages: 1, page: map[string]any{"nodes": []map[string]any{{
			"kind": "block", "id": "ACME-1/tree#a", "block_id": "a", "supertag": "plan_task", "role": "query", "text": "ordinary text",
			"document": map[string]any{"artifact_id": "plan-1", "slug": "plan-md", "position": 0},
		}}}, reason: `node "ACME-1/tree#a" has text that is not a fenced typed block`},
		{name: "wrong closing fence", pages: 1, page: map[string]any{"nodes": []map[string]any{{
			"kind": "block", "id": "ACME-1/tree#a", "block_id": "a", "supertag": "plan_task", "role": "query", "text": ":::plan_task{#a}\nDo it.\n:::garbage",
			"document": map[string]any{"artifact_id": "plan-1", "slug": "plan-md", "position": 0},
		}}}, reason: `node "ACME-1/tree#a" has text that is not a fenced typed block`},
		{name: "wrong text id", pages: 1, page: map[string]any{"nodes": []map[string]any{{
			"kind": "block", "id": "ACME-1/tree#a", "block_id": "a", "supertag": "plan_task", "role": "query", "text": ":::plan_task{#b}\nDo it.\n:::",
			"document": map[string]any{"artifact_id": "plan-1", "slug": "plan-md", "position": 0},
		}}}, reason: `node "ACME-1/tree#a" has text for plan_task block "b"`},
		{name: "wrong wire id", pages: 1, page: map[string]any{"nodes": []map[string]any{{
			"kind": "block", "id": "ACME-1/tree#a", "block_id": "b", "supertag": "plan_task", "role": "query", "text": ":::plan_task{#b}\nDo it.\n:::",
			"document": map[string]any{"artifact_id": "plan-1", "slug": "plan-md", "position": 0},
		}}}, reason: `node "ACME-1/tree#a" has block_id "b"`},
		{name: "conflicting room slugs", pages: 1, page: map[string]any{"nodes": []map[string]any{
			{"kind": "block", "id": "ACME-1/tree#a", "block_id": "a", "document": map[string]any{"artifact_id": "plan-1", "slug": "plan-md", "position": 0}},
			{"kind": "block", "id": "ACME-1/tree-2#b", "block_id": "b", "document": map[string]any{"artifact_id": "plan-1", "slug": "plan-md", "position": 1}},
		}}, reason: `different room slugs "tree" and "tree-2"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var issueRead atomic.Bool
			var pages atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertBearer(t, r)
				switch r.URL.Path {
				case issuePath:
					issueRead.Store(true)
					switch {
					case tc.issueStatus != 0:
						writeJSONStatus(t, w, tc.issueStatus, tc.issue)
					case tc.issue != nil:
						writeJSON(t, w, tc.issue)
					default:
						writeJSON(t, w, map[string]any{
							"queries":   []map[string]string{{"query": "plan", "artifact_id": "plan-1"}},
							"artifacts": []map[string]string{{"id": "plan-1", "slug": "plan-md"}},
						})
					}
				case issuePath + "/tree":
					if !issueRead.Load() || pages.Add(1) > tc.pages {
						t.Errorf("unexpected tree request %s", r.URL)
						http.Error(w, "unexpected tree request", http.StatusBadRequest)
						return
					}
					if tc.treeStatus != 0 {
						writeJSONStatus(t, w, tc.treeStatus, tc.page)
						return
					}
					page := map[string]any{"issue": "ACME-1", "view": "plan", "version": 3, "cursor": nil}
					for key, value := range tc.page {
						page[key] = value
					}
					writeJSON(t, w, page)
				default:
					t.Fatalf("unexpected request %s", r.URL)
				}
			}))
			defer server.Close()
			client := New(server.URL, BearerTransport(dispatchToken, nil))
			_, err := client.PlanTree(context.Background(), "ACME-1", "plan-1", 3)
			if err == nil || errors.Is(err, ErrNoPlanTree) != tc.fallback || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("PlanTree error = %v, want fallback=%t and reason containing %q", err, tc.fallback, tc.reason)
			}
			if tc.code != "" {
				var refusal *Error
				if !errors.As(err, &refusal) || refusal.Code != tc.code {
					t.Fatalf("PlanTree error = %v, want a Dispatch refusal with code %s", err, tc.code)
				}
				if !tc.fallback && err != refusal {
					t.Errorf("PlanTree wraps refusal %s, want it passed through", tc.code)
				}
			}
			if got := pages.Load(); got != tc.pages {
				t.Errorf("tree requests = %d, want %d", got, tc.pages)
			}
		})
	}
}
