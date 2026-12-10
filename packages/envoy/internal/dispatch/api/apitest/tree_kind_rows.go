package apitest

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

// TreeKindThreadFixture names the source identities for the block-ask and human-thread rows.
type TreeKindThreadFixture struct {
	Issue, Spec, SpecKey, QuestionDocument, QuestionKey, Ask, Head, Reply string
}

func CheckTreeKindIdentitiesAndThreads(t testing.TB, database Database, send TreeSend, project string) TreeKindThreadFixture {
	t.Helper()
	created := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Kind identity and selected text", "spec": ":::requirement{#r1}\nWords that a human discusses.\n:::\n", "force": true}, "", 201)
	var f TreeKindThreadFixture
	f.Issue, f.Spec = TreeCreatedIssue(t, created)
	f.SpecKey = TreeRefKey(t, database, f.Spec)
	f.QuestionDocument = TreeUploadedDocument(t, send, f.Issue, "questions.md", ":::ask{#q1}\nWhich exact source?\n\n- Keep\n- Change\n:::\n")
	f.QuestionKey = TreeRefKey(t, database, f.QuestionDocument)
	// Settlement reconciles document ask blocks asynchronously (and runs with an hour delay here).
	// Open a real question ask through the route and bind it to the uploaded document's block.
	f.Ask = TreeWriteID(t, TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+f.Issue+"/asks", map[string]any{
		"question": "Which exact source?", "options": []map[string]string{{"label": "Keep"}, {"label": "Change"}}}, "", 201))
	if _, err := database.Exec(context.Background(), `update asks set block_artifact_id = $1::uuid, block_id = 'q1' where id = $2::uuid`, f.QuestionDocument, f.Ask); err != nil {
		t.Fatal(err)
	}
	askRead := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=ask", nil, ""))
	TreeSelection(t, askRead, "tree", []string{"ask:" + f.Ask}, []string{"issue:" + f.Issue})
	for _, node := range askRead.Nodes {
		if node.ID == f.QuestionKey+"#q1" {
			t.Error("T03 kind=ask must not return a second document-block identity")
		}
		if node.ID == f.Ask && (node.Document == nil || node.Document.ArtifactID != f.QuestionDocument) {
			t.Errorf("T03 ask UUID keeps its document placement: %+v", node)
		}
	}
	f.Head = TreeComment(t, send, f.Issue, "A human discusses selected words.", map[string]any{"anchor": map[string]any{"artifact": f.Spec, "quote": "Words that a human discusses."}})
	f.Reply = TreeWriteID(t, TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{"body": "The agent replies in the human thread.", "reply_to": f.Head}, "tree-agent", 201))
	read := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=requirement", nil, ""))
	TreeSelection(t, read, "tree", []string{"block:" + f.SpecKey + "#r1"}, []string{"issue:" + f.Issue, "comment:" + f.Head, "comment:" + f.Reply})
	view := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=spec", nil, ""))
	TreeSelection(t, view, "query", []string{"block:" + f.SpecKey + "#r1"}, []string{"issue:" + f.Issue, "comment:" + f.Head, "comment:" + f.Reply})
	for _, node := range view.Nodes {
		if node.Kind == "comment" && (node.Role != "context" || node.Parent != nil) {
			t.Errorf("T05 unselected human-voiced text comments supply view context: %+v", node)
		}
	}
	for _, query := range []string{"", "?kind=comment"} {
		admitted := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree"+query, nil, ""))
		if query != "" {
			TreeSelection(t, admitted, "tree", []string{"comment:" + f.Head, "comment:" + f.Reply}, []string{"issue:" + f.Issue, "artifact:" + f.SpecKey})
		}
		for _, node := range admitted.Nodes {
			if node.Kind == "comment" && node.Role != "tree" {
				t.Errorf("T05 no-view and selected comments remain tree members: %+v", node)
			}
			if node.ID == f.Reply && (node.Parent == nil || node.Parent.Kind != "comment" || node.Parent.ID != f.Head) {
				t.Errorf("T05 selected text keeps the human thread's reply parent: %+v", node)
			}
		}
	}
	return f
}

type TreeDescendantFixture struct {
	Issue, SpecKey, Child, Grandchild, Check string
}

// CheckTreeDescendantScope proves a grandchild's serving state, actual owner identity and the
// visibility-safe subtree boundary using the legacy scope readers, not placement-derived coverage.
func CheckTreeDescendantScope(t testing.TB, database Database, send TreeSend, project string) TreeDescendantFixture {
	t.Helper()
	var f TreeDescendantFixture
	root := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Ancestor requirements", "spec": ":::requirement{#r1}\nA descendant can serve this requirement.\n:::\n", "force": true}, "", 201)
	var document string
	f.Issue, document = TreeCreatedIssue(t, root)
	f.SpecKey = TreeRefKey(t, database, document)
	child := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Intermediate child", "parent": f.Issue, "spec": ":::callout{#own}\nThe child's own spec.\n:::\n", "force": true}, "", 201)
	f.Child, _ = TreeCreatedIssue(t, child)
	grandchild := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Evidence owner", "parent": f.Child, "spec": ":::callout{#own}\nThe grandchild's own spec.\n:::\n", "force": true}, "", 201)
	f.Grandchild, _ = TreeCreatedIssue(t, grandchild)
	checkDocument := TreeUploadedDocument(t, send, f.Grandchild, "verification.md", ":::check{#deep serves=\"dispatch://"+f.Issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./deep\"}\nThe grandchild's check.\n:::\n")
	f.Check = TreeRefKey(t, database, checkDocument) + "#deep"
	statePath := "/api/v1/issues/" + f.Grandchild + "/nodes/" + url.PathEscape(f.Check) + "/state"
	TreeRequire(t, send, http.MethodPost, statePath, map[string]any{"state": "proposed"}, "", 200)
	proposed := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=verification", nil, ""))
	TreeSelection(t, proposed, "query", nil, []string{"issue:" + f.Issue, "block:" + f.SpecKey + "#r1"})
	if err := TreeUnservedRequirementError(proposed, f.SpecKey+"#r1"); err != nil {
		t.Error(err)
	}
	own := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Grandchild+"/tree?view=verification", nil, ""))
	TreeSelection(t, own, "query", []string{"block:" + f.Check}, []string{"issue:" + f.Grandchild, "block:" + f.SpecKey + "#r1"})
	for _, node := range own.Nodes {
		if node.ID == f.Check && (node.State != "proposed" || node.Check == nil) {
			t.Errorf("T03 an own proposed check remains a query member with its result-reader answer: %+v", node)
		}
	}
	TreeRequire(t, send, http.MethodPost, statePath, map[string]any{"state": "live"}, "", 200)
	read := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=verification", nil, ""))
	TreeSelection(t, read, "query", nil, []string{"issue:" + f.Issue, "issue:" + f.Child, "issue:" + f.Grandchild, "block:" + f.SpecKey + "#r1", "block:" + f.Check})
	for _, node := range read.Nodes {
		if node.ID == f.SpecKey+"#r1" && (node.Checks == nil || *node.Checks != 1) {
			t.Errorf("C01 visible descendant serves count: %+v", node)
		}
		if node.ID == f.Check && (node.Issue != f.Grandchild || !node.ReadOnly || node.Check == nil || node.Parent == nil || node.Parent.ID != f.Grandchild || node.Parent.Issue != f.Grandchild) {
			t.Errorf("T03 grandchild evidence owns its identity and visible parent: %+v", node)
		}
		if node.ID == f.Check && node.State != "live" {
			t.Errorf("C01 the same descendant check becomes serving evidence when live: %+v", node)
		}
	}
	// No legacy route sets author-only issue visibility, so the fixture writes that stored fact.
	if _, err := database.Exec(context.Background(), `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = 'issue' and id = $1`, f.Child); err != nil {
		t.Fatal(err)
	}
	hidden := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=verification", nil, ""))
	TreeSelection(t, hidden, "query", nil, []string{"issue:" + f.Issue, "issue:" + f.Grandchild, "block:" + f.SpecKey + "#r1", "block:" + f.Check})
	for _, node := range hidden.Nodes {
		if node.ID == f.Child {
			t.Errorf("hidden intermediate child must not appear: %+v", node)
		}
		// Verification keeps an ancestor-only issue as detached context, with parent:null.
		// The fixed scopes below assert the lifted issue's canonical parent on the wire.
		if node.ID == f.Grandchild && (node.Role != "context" || node.Parent != nil) {
			t.Errorf("Verification keeps its ancestor-only issue context shape: %+v", node)
		}
		if node.ID == f.SpecKey+"#r1" && (node.Checks == nil || *node.Checks != 1) {
			t.Errorf("C01 lifted visible grandchild check still serves r1: %+v", node)
		}
		if node.ID == f.Check && (node.Issue != f.Grandchild || !node.ReadOnly || node.Parent == nil || node.Parent.ID != f.Grandchild || node.Parent.Issue != f.Grandchild) {
			t.Errorf("T03 lifted grandchild check keeps canonical parent and owner: %+v", node)
		}
	}
	for _, view := range []string{"conversation", "graph"} {
		scope := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view="+view, nil, ""))
		foundIssue, foundCheck := false, false
		for _, node := range scope.Nodes {
			if node.ID == f.Child {
				t.Errorf("%s leaks hidden intermediate issue: %+v", view, node)
			}
			if node.ID == f.Grandchild {
				foundIssue = true
				if node.Role != "query" || node.Parent == nil || node.Parent.Kind != "issue" || node.Parent.ID != f.Issue {
					t.Errorf("%s visible grandchild must lift under root: %+v", view, node)
				}
			}
			if node.ID == f.Check {
				foundCheck = true
				if node.Role != "query" || node.Issue != f.Grandchild || !node.ReadOnly || node.Parent == nil || node.Parent.ID != f.Grandchild || node.Parent.Issue != f.Grandchild {
					t.Errorf("%s lifted grandchild check keeps canonical parent and owner: %+v", view, node)
				}
			}
		}
		if !foundIssue || !foundCheck {
			t.Errorf("%s must keep visible grandchild and serving check below hidden intermediate: issue=%t check=%t", view, foundIssue, foundCheck)
		}
	}
	return f
}
