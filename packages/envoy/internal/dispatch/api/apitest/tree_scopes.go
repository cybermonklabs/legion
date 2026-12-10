package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TreeScopeFixture extends the existing source fixture with serving tasks and standing nodes.
// Identities come from write receipts and the block index, never the tree being tested.
type TreeScopeFixture struct {
	TreeViewFixture
	Task, ChildTask, Grandchild, GrandchildCheck, Lens, Finding, Risk   string
	ChildComment, ChildAsk, ChildMessage, ChildStatement, ChildDecision string
}

// SeedTreeScopeFixture needs a staged writer for its plan_role, which this build reads but does
// not yet create. Callers restore the ordinary schema before checking any tree answer.
func SeedTreeScopeFixture(t testing.TB, database Database, send TreeSend, project string) TreeScopeFixture {
	t.Helper()
	f := TreeScopeFixture{TreeViewFixture: SeedTreeViewFixture(t, database, send, project)}
	plan := TreeUploadedDocument(t, send, f.Issue, "plan.md",
		":::plan_task{#same}\nOwn task.\n:::\n\n:::plan_role{#role type=\"testing\" model=\"tree-model\"}\nUnscheduled role.\n:::\n")
	f.Task = TreeRefKey(t, database, plan) + "#same"
	childPlan := TreeUploadedDocument(t, send, f.Child, "plan.md",
		":::plan_task{#same serves=\"dispatch://"+f.Issue+"/spec#b-r1\"}\nChild serving task.\n:::\n")
	f.ChildTask = TreeRefKey(t, database, childPlan) + "#same"
	grandchild := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project,
		"title":   "Grandchild evidence owner",
		"parent":  f.Child,
		"spec": ":::requirement{#private-to-child}\nChild statement.\n:::\n\n" +
			":::decision{#child-decision}\nChild decision.\n:::\n",
		"force": true,
	}, "", http.StatusCreated)
	var spec string
	f.Grandchild, spec = TreeCreatedIssue(t, grandchild)
	specKey := TreeRefKey(t, database, spec)
	f.ChildStatement, f.ChildDecision = specKey+"#private-to-child", specKey+"#child-decision"
	verification := TreeUploadedDocument(t, send, f.Grandchild, "verification.md",
		":::check{#deep serves=\"dispatch://"+f.Issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./tree\"}\nGrandchild check.\n:::\n")
	f.GrandchildCheck = TreeRefKey(t, database, verification) + "#deep"
	f.ChildComment = TreeComment(t, send, f.Grandchild, "Descendant comment must stay out.", nil)
	f.ChildAsk = TreeWriteID(t, TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+f.Grandchild+"/asks", map[string]any{
		"question": "Descendant question?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, "", http.StatusCreated))
	f.ChildMessage = TreeWriteID(t, TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+f.Grandchild+"/messages", map[string]any{
		"body": "Descendant message must stay out.",
	}, "", http.StatusCreated))
	f.Lens, f.Risk = uuid.NewString(), uuid.NewString()
	f.Finding = "lens/" + f.Lens + "#finding"
	// Standing identities and relations are retained store facts, like SeedTreeViewFixture's constraint.
	for _, n := range []struct{ kind, id, tag, parentKind, parent string }{
		{"lens", f.Lens, "lens", "issue", f.Issue},
		{"block", f.Finding, "finding", "lens", f.Lens},
		{"risk", f.Risk, "risk", "lens", f.Lens},
	} {
		if _, err := database.Exec(context.Background(), `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ($1, $2, $3, 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, n.kind, n.id, n.tag); err != nil {
			t.Fatal(err)
		}
		for _, tie := range []struct{ kind, toKind, to string }{
			{"part_of", n.parentKind, n.parent},
			{"text", "value", "Standing source words."},
		} {
			if _, err := database.Exec(context.Background(), `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"alice"}', 0, true)`,
				n.kind, n.id, tie.kind, tie.toKind, tie.to); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

// TreeScopeCounts reads the additive counts envelope field as raw JSON so the oracle remains
// independent of the model fields under test.
func TreeScopeCounts(t testing.TB, answer TreeAnswer) map[string]int {
	t.Helper()
	var body struct {
		Counts map[string]int `json:"counts"`
	}
	if err := json.Unmarshal(answer.Body, &body); err != nil {
		t.Fatal(err)
	}
	return body.Counts
}

// expectedScopeCounts are the visible filter totals of SeedTreeScopeFixture's issue, written from
// its seed rather than read from a tree: what each fixed scope and each filter view asked with
// frame=1 carries, with no plan total before view=plan is served.
var expectedScopeCounts = map[string]int{"spec": 3, "verification": 3, "decisions": 6}

// TreeHideNode reserves the stored node kind/id for its author bob, a visibility no legacy route
// writes, so every other reader loses the node.
func TreeHideNode(t testing.TB, database Database, kind, id string) {
	t.Helper()
	if _, err := database.Exec(context.Background(), `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = $1 and id = $2`, kind, id); err != nil {
		t.Fatal(err)
	}
}

func CheckTreeScopeMembers(t testing.TB, f TreeScopeFixture, send TreeSend, version, view string) {
	t.Helper()
	answer := TreeRequire(t, send, http.MethodGet, version+"/issues/"+f.Issue+"/tree?view="+view, nil, "", http.StatusOK)
	read := TreeJSON(t, answer)
	if read.View != view {
		t.Errorf("wrong-or-missing-scope-echo: got %q, want %q", read.View, view)
	}
	byID := map[string]model.IssueTreeNode{}
	for _, node := range read.Nodes {
		id := node.Kind + ":" + node.ID
		if _, held := byID[id]; held {
			t.Errorf("one canonical identity: %s", id)
		}
		byID[id] = node
	}
	members := []string{
		"block:" + f.SpecKey + "#memo",
		"ask:" + f.Open, "ask:" + f.Answered, "ask:" + f.Declined, "ask:" + f.Approval,
		"block:" + f.SpecKey + "#r1", "block:" + f.SpecKey + "#r2", "block:" + f.SpecKey + "#unserved",
		"block:" + f.SpecKey + "#d1", "block:" + f.SpecKey + "#g1",
		"block:" + f.Titled, "block:" + f.Untitled,
		"block:" + f.VerificationKey + "#c1",
		"issue:" + f.Child, "issue:" + f.Grandchild,
		"block:" + f.ChildVerificationKey + "#cx", "block:" + f.GrandchildCheck,
		"lens:" + f.Lens, "lens_block:" + f.Finding, "risk:" + f.Risk,
	}
	if view == "graph" {
		members = append(members,
			"issue:"+f.Issue,
			"block:"+f.SpecKey+"#not-memo",
			"block:"+f.SpecKey+"#outer",
			"block:"+f.Task,
			"block:"+f.ChildTask,
			"constraint:"+f.Constraint,
			"result:"+f.Result,
			"result:"+f.ChildResult,
		)
	}
	for _, id := range members {
		if node, ok := byID[id]; !ok || node.Role != "query" {
			t.Errorf("%s required query member %s: %+v", view, id, node)
		}
	}
	for _, id := range []string{f.ChildComment, f.ChildAsk, f.ChildMessage, f.ChildStatement, f.ChildDecision} {
		if bytes.Contains(answer.Body, []byte(`"id":"`+id+`"`)) {
			t.Errorf("no descendant conversation or statement: %s", id)
		}
	}
	if view == "conversation" {
		for _, node := range read.Nodes {
			if node.Kind == "result" || node.Supertag == "plan_task" || node.Supertag == "plan_role" {
				t.Errorf("conversation excludes results and plan nodes: %+v", node)
			}
		}
		if node := byID["constraint:"+f.Constraint]; node.Role != "context" {
			t.Errorf("constrained_by context: %+v", node)
		}
	}
	for _, owner := range []string{f.Child, f.Grandchild} {
		node, ok := byID["issue:"+owner]
		if !ok || len(node.Author) != 0 || node.Author == nil || node.Issue != owner || !node.ReadOnly {
			t.Errorf("child-issue-rows: %+v", node)
		}
		if node.Status != model.IssueStatusTriage {
			t.Errorf("child-issue-rows: lifecycle status for %s = %q, want %q", owner, node.Status, model.IssueStatusTriage)
		}
	}
	// Requested root keeps its own author and has no child status.
	if root := byID["issue:"+f.Issue]; len(root.Author) == 0 || root.Status != "" {
		t.Errorf("requested root keeps author and omits child status: %+v", root)
	}
	var marked []string
	for _, node := range read.Nodes {
		if node.Memo {
			marked = append(marked, node.ID)
		}
	}
	if !slices.Equal(marked, []string{f.SpecKey + "#memo"}) {
		t.Errorf("memo-marked-by-place: got %v", marked)
	}
	// Independent order oracle: spec source positions, not a filtered tree response.
	var statements []string
	for _, node := range read.Nodes {
		if slices.Contains([]string{f.SpecKey + "#r1", f.SpecKey + "#r2", f.SpecKey + "#unserved"}, node.ID) {
			statements = append(statements, node.ID)
		}
	}
	if !slices.Equal(statements, []string{f.SpecKey + "#r1", f.SpecKey + "#r2", f.SpecKey + "#unserved"}) {
		t.Errorf("source statement order: %v", statements)
	}
	if got := TreeScopeCounts(t, answer); !reflect.DeepEqual(got, expectedScopeCounts) {
		t.Errorf("filter-counts-across-pages independent totals: got %v, want %v and no plan", got, expectedScopeCounts)
	}
}

// CheckTreeServingCheckUnderTwoStatements reads f's issue under each fixed scope through version
// and fails unless the child's check that serves two of the issue's statements stands once, under
// its own issue, read-only with its check payload, and the answer's serves tuples name both
// statements.
func CheckTreeServingCheckUnderTwoStatements(t testing.TB, f TreeScopeFixture, send TreeSend, version string) {
	t.Helper()
	id := f.ChildVerificationKey + "#cx"
	want := []string{f.SpecKey + "#r1", f.SpecKey + "#r2"}
	slices.Sort(want)
	for _, view := range []string{"conversation", "graph"} {
		read := TreeJSON(t, TreeRequire(t, send, http.MethodGet, version+"/issues/"+f.Issue+"/tree?view="+view, nil, "", http.StatusOK))
		var held []model.IssueTreeNode
		for _, node := range read.Nodes {
			if node.Kind == "block" && node.ID == id {
				held = append(held, node)
			}
		}
		if len(held) != 1 {
			t.Errorf("serving-check-under-two-statements %s: %d nodes of %s, want 1", view, len(held), id)
			continue
		}
		check := held[0]
		if check.Parent == nil || check.Parent.ID != f.Child || check.Parent.Issue != f.Child || check.Issue != f.Child || !check.ReadOnly || check.Check == nil {
			t.Errorf("serving-check-under-two-statements %s: canonical owner/parent %+v", view, check)
		}
		var serves []string
		for _, tie := range read.Tuples {
			if tie.Kind == "serves" && tie.From.ID == id {
				serves = append(serves, tie.To.ID)
			}
		}
		slices.Sort(serves)
		if !slices.Equal(serves, want) {
			t.Errorf("serving-check-under-two-statements %s: %v, want %v", view, serves, want)
		}
	}
}

// treeFramedPage is one page of a filter view asked with frame=1, as sent and as decoded.
type treeFramedPage struct {
	answer TreeAnswer
	read   model.IssueTreeRead
}

// treeFramedPages is every page of f's issue under view asked with frame=1, read through version.
func treeFramedPages(t testing.TB, f TreeScopeFixture, send TreeSend, version, view string) []treeFramedPage {
	t.Helper()
	query := url.Values{"view": {view}, "frame": {"1"}}
	var pages []treeFramedPage
	for {
		answer := TreeRequire(t, send, http.MethodGet, version+"/issues/"+f.Issue+"/tree?"+query.Encode(), nil, "", http.StatusOK)
		page := treeFramedPage{answer: answer, read: TreeJSON(t, answer)}
		pages = append(pages, page)
		if page.read.Cursor == nil {
			return pages
		}
		query.Set("cursor", *page.read.Cursor)
	}
}

// eachColdFilter calls check for each filter view served before Plan, through both versions.
func eachColdFilter(check func(version, view string)) {
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, view := range []string{"spec", "verification", "decisions"} {
			check(version, view)
		}
	}
}

// CheckTreeColdFilterCounts walks every page of each served filter view of f's issue asked with
// frame=1, through both versions at a page cap of capNodes, and fails unless every page carries
// expectedScopeCounts.
func CheckTreeColdFilterCounts(t testing.TB, f TreeScopeFixture, send TreeSend, capNodes int) {
	t.Helper()
	eachColdFilter(func(version, view string) {
		for index, page := range treeFramedPages(t, f, send, version, view) {
			if got := TreeScopeCounts(t, page.answer); !reflect.DeepEqual(got, expectedScopeCounts) {
				t.Errorf("filter-counts-on-a-cold-filter %s/%s page %d: %v, want %v", version, view, index, got, expectedScopeCounts)
			}
			if len(page.read.Nodes) > capNodes {
				t.Errorf("filter-counts-on-a-cold-filter %s/%s page %d node bound: %d > %d", version, view, index, len(page.read.Nodes), capNodes)
			}
		}
	})
}

// CheckTreeColdFilterMemo walks the same pages and fails unless the first holds exactly one
// memo: true, on f's memo, a member in spec and context in the other filters, and no later page
// holds one.
func CheckTreeColdFilterMemo(t testing.TB, f TreeScopeFixture, send TreeSend) {
	t.Helper()
	eachColdFilter(func(version, view string) {
		role := "context"
		if view == "spec" {
			role = "query"
		}
		for index, page := range treeFramedPages(t, f, send, version, view) {
			marked := 0
			for _, node := range page.read.Nodes {
				if node.Memo {
					marked++
					if node.ID != f.SpecKey+"#memo" || node.Role != role {
						t.Errorf("memo-on-a-cold-filter %s/%s: %+v", version, view, node)
					}
				}
			}
			want := 0
			if index == 0 {
				want = 1
			}
			if marked != want {
				t.Errorf("memo-on-a-cold-filter %s/%s page %d: %d, want %d", version, view, index, marked, want)
			}
		}
	})
}

// CheckTreeUnframedFilters fails unless each served filter view of f's issue, asked through either
// version without frame, carries neither a memo mark nor counts.
func CheckTreeUnframedFilters(t testing.TB, f TreeScopeFixture, send TreeSend) {
	t.Helper()
	eachColdFilter(func(version, view string) {
		plain := TreeRequire(t, send, http.MethodGet, version+"/issues/"+f.Issue+"/tree?view="+view, nil, "", http.StatusOK)
		if strings.Contains(string(plain.Body), `"memo":`) || TreeScopeCounts(t, plain) != nil {
			t.Errorf("frame-byte-compatibility %s/%s: unframed filter gains frame fields", version, view)
		}
	})
}

// CheckTreeMemoMarkedByPlace exercises opening memo, top-level non-memo callout, nested callout,
// an issue whose spec opens with a requirement before a later callout, and a child whose spec opens
// with a callout.
func CheckTreeMemoMarkedByPlace(t testing.TB, database Database, send TreeSend, project string, capNodes int) {
	t.Helper()
	withMemo := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project,
		"title":   "Memo by place",
		"spec": ":::callout{#opening}\nNot worded as a summary.\n:::\n\n" +
			"::::callout{#later}\nTop-level non-memo callout.\n\n:::callout{#nested}\nNested callout.\n:::\n::::\n\n" +
			":::requirement{#r1}\nFirst statement.\n:::\n",
		"force": true,
	}, "", http.StatusCreated)
	issueA, specA := TreeCreatedIssue(t, withMemo)
	specAKey := TreeRefKey(t, database, specA)
	noMemo := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project,
		"title":   "Requirement first, callout second",
		"spec": ":::requirement{#r1}\nOpens with a requirement.\n:::\n\n" +
			":::callout{#memo}\nWorded as a memo, not first.\n:::\n",
		"force": true,
	}, "", http.StatusCreated)
	issueB, _ := TreeCreatedIssue(t, noMemo)
	TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project,
		"title":   "Child with opening callout",
		"parent":  issueA,
		"spec":    ":::callout{#child-memo}\nChild opening callout.\n:::\n",
		"force":   true,
	}, "", http.StatusCreated)

	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, view := range []string{"conversation", "graph"} {
			readA := TreeJSON(t, send(http.MethodGet, version+"/issues/"+issueA+"/tree?view="+view, nil, ""))
			var markedA []string
			for _, node := range readA.Nodes {
				if node.Memo {
					markedA = append(markedA, node.ID)
				}
			}
			if !slices.Equal(markedA, []string{specAKey + "#opening"}) {
				t.Errorf("memo-marked-by-place %s/%s issueA: got %v, want [%s#opening]", version, view, markedA, specAKey)
			}
			readB := TreeJSON(t, send(http.MethodGet, version+"/issues/"+issueB+"/tree?view="+view, nil, ""))
			for _, node := range readB.Nodes {
				if node.Memo {
					t.Errorf("memo-marked-by-place %s/%s issueB must have no memo mark: %+v", version, view, node)
				}
			}
		}
		for _, view := range []string{"spec", "verification", "decisions"} {
			query := url.Values{"view": {view}, "frame": {"1"}}
			pageIndex := 0
			for {
				answer := TreeRequire(t, send, http.MethodGet, version+"/issues/"+issueA+"/tree?"+query.Encode(), nil, "", http.StatusOK)
				page := TreeJSON(t, answer)
				if capNodes > 0 && len(page.Nodes) > capNodes {
					t.Errorf("cold filter page bound %s/%s: %d > %d", version, view, len(page.Nodes), capNodes)
				}
				var marked []string
				for _, node := range page.Nodes {
					if node.Memo {
						marked = append(marked, node.ID)
						wantRole := "context"
						if view == "spec" {
							wantRole = "query"
						}
						if node.Role != wantRole {
							t.Errorf("memo-on-a-cold-filter %s/%s role=%s, want %s", version, view, node.Role, wantRole)
						}
					}
				}
				if pageIndex == 0 {
					if !slices.Equal(marked, []string{specAKey + "#opening"}) {
						t.Errorf("memo-on-a-cold-filter %s/%s page 0: got %v, want [%s#opening]", version, view, marked, specAKey)
					}
				} else if len(marked) != 0 {
					t.Errorf("memo-on-a-cold-filter %s/%s page %d must carry no memo mark: %v", version, view, pageIndex, marked)
				}
				pageIndex++
				if page.Cursor == nil {
					break
				}
				query.Set("cursor", *page.Cursor)
			}
			// Issue without opening memo has no memo mark on any cold filter either.
			readB := TreeJSON(t, send(http.MethodGet, version+"/issues/"+issueB+"/tree?view="+view+"&frame=1", nil, ""))
			for _, node := range readB.Nodes {
				if node.Memo {
					t.Errorf("memo-on-a-cold-filter %s/%s issueB must carry no memo mark: %+v", version, view, node)
				}
			}
		}
	}
}

// CheckTreeDescendantResultStates verifies all six result states on a child check against
// GET /api/v1/issues/{child}/results: no result, current pass, failed, retracted, older words, and
// a result recorded by a grandchild (IssueKey != CheckIssueKey).
func CheckTreeDescendantResultStates(t *testing.T, database Database, send TreeSend, project string) {
	t.Helper()
	rootCreated := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Descendant result states root",
		"spec": ":::requirement{#r1}\nDescendant check proves this.\n:::\n", "force": true,
	}, "", http.StatusCreated)
	root, _ := TreeCreatedIssue(t, rootCreated)
	childCreated := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Child check owner", "parent": root,
		"spec": ":::callout{#m}\nChild spec.\n:::\n", "force": true,
	}, "", http.StatusCreated)
	child, _ := TreeCreatedIssue(t, childCreated)
	grandchildCreated := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Grandchild recorder", "parent": child,
		"spec": ":::callout{#m}\nGrandchild spec.\n:::\n", "force": true,
	}, "", http.StatusCreated)
	grandchild, _ := TreeCreatedIssue(t, grandchildCreated)
	checkDoc := TreeUploadedDocument(t, send, child, "verification.md",
		":::check{#cx serves=\"dispatch://"+root+"/spec#b-r1\" surface=\"api\" run=\"go test ./tree\"}\nOriginal check words.\n:::\n")
	checkID := TreeRefKey(t, database, checkDoc) + "#cx"

	compare := func(t *testing.T, label string) {
		t.Helper()
		resultsAnswer := TreeRequire(t, send, http.MethodGet, "/api/v1/issues/"+child+"/results", nil, "", http.StatusOK)
		var legacy struct {
			Checks []model.CheckBlock `json:"checks"`
		}
		if err := json.Unmarshal(resultsAnswer.Body, &legacy); err != nil {
			t.Fatal(err)
		}
		if len(legacy.Checks) != 1 {
			t.Fatalf("%s: expected 1 child check, got %d", label, len(legacy.Checks))
		}
		wantCheck := legacy.Checks[0]
		graph := TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+root+"/tree?view=graph", nil, ""))
		byID := map[string]model.IssueTreeNode{}
		for _, node := range graph.Nodes {
			byID[node.ID] = node
		}
		gotCheck, ok := byID[checkID]
		if !ok || gotCheck.Issue != child || !gotCheck.ReadOnly || gotCheck.Parent == nil || gotCheck.Parent.ID != child {
			t.Fatalf("%s: child check missing or wrong canonical parent: %+v", label, gotCheck)
		}
		if !reflect.DeepEqual(gotCheck.Check, TreeCheckOf(wantCheck)) {
			t.Errorf("%s: check payload mismatch:\ngot  %+v\nwant %+v", label, gotCheck.Check, TreeCheckOf(wantCheck))
		}
		gotResults := 0
		for _, node := range graph.Nodes {
			if node.Kind == "result" && node.Parent != nil && node.Parent.ID == checkID {
				gotResults++
			}
		}
		if gotResults != len(wantCheck.Results) {
			t.Errorf("%s: result node count %d, want %d", label, gotResults, len(wantCheck.Results))
		}
		for _, wantResult := range wantCheck.Results {
			gotNode, held := byID[wantResult.ID]
			if !held || gotNode.Result == nil || !reflect.DeepEqual(gotNode.Result, &wantResult) {
				t.Errorf("%s: result %s mismatch:\ngot  %+v\nwant %+v", label, wantResult.ID, gotNode.Result, wantResult)
			}
		}
	}

	t.Run("no-result", func(t *testing.T) { compare(t, "no-result") })

	pass := TreeRecordResult(t, send, child, "cx", "pass", strings.Repeat("1", 40))
	t.Run("current-pass", func(t *testing.T) { compare(t, "current-pass") })

	TreeRecordResult(t, send, child, "cx", "fail", strings.Repeat("2", 40))
	t.Run("failed", func(t *testing.T) { compare(t, "failed") })

	TreeRequire(t, send, http.MethodPost, "/api/v1/results/"+pass.ID+"/retract",
		map[string]any{"reason": "Superseded pass."}, "", http.StatusCreated)
	t.Run("retracted", func(t *testing.T) { compare(t, "retracted") })

	TreeRequire(t, send, http.MethodPost, "/api/v1/artifacts/"+checkDoc+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Original check words.", "with": "Updated check words."}},
	}, "", http.StatusOK)
	t.Run("older-words", func(t *testing.T) { compare(t, "older-words") })

	gcResult := TreeRecordResult(t, send, grandchild, "cx", "pass", strings.Repeat("3", 40))
	if gcResult.IssueKey != grandchild || gcResult.CheckIssueKey != child {
		t.Fatalf("grandchild recorded result must keep IssueKey=%s CheckIssueKey=%s, got %+v", grandchild, child, gcResult)
	}
	t.Run("grandchild-recorded", func(t *testing.T) { compare(t, "grandchild-recorded") })
}

// CheckTreeFilterCountsSeed builds an issue whose every filter exceeds capNodes (3) and includes
// proposed and overtaken statements, author-hidden requirement and check, a descendant check
// serving two statements, a proposed descendant check, question asks, an approval ask, decisions
// and readings. It asserts counts stability across pages, parity with filter views read to their
// last page, non-equality with remaining, absence on comments_before pages, and cursor refusal on
// write.
func CheckTreeFilterCountsSeed(t testing.TB, database Database, send TreeSend, project string, capNodes int) {
	t.Helper()
	spec := ":::callout{#memo}\nOpening memo.\n:::\n\n" +
		":::requirement{#r1}\nLive statement one.\n:::\n\n" +
		":::requirement{#r2}\nLive statement two.\n:::\n\n" +
		":::requirement{#r-prop}\nProposed statement.\n:::\n\n" +
		":::requirement{#r-over}\nOvertaken statement.\n:::\n\n" +
		":::requirement{#r-hidden}\nHidden statement.\n:::\n\n" +
		"::::decision{#d1 uncertainty=\"low\"}\nFirst decision.\n\n:::reading{#g1}\nFirst reading.\n:::\n::::\n\n" +
		":::decision{#d2 uncertainty=\"medium\"}\nSecond decision.\n:::\n"
	created := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Counts seed", "spec": spec, "force": true,
	}, "", http.StatusCreated)
	issue, specID := TreeCreatedIssue(t, created)
	specKey := TreeRefKey(t, database, specID)

	verDoc := TreeUploadedDocument(t, send, issue, "verification.md",
		":::check{#c1 serves=\"dispatch://"+issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./1\"}\nOwn check one.\n:::\n\n"+
			":::check{#c2 serves=\"dispatch://"+issue+"/spec#b-r2\" surface=\"api\" run=\"go test ./2\"}\nOwn check two.\n:::\n\n"+
			":::check{#c-prop serves=\"dispatch://"+issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./3\"}\nOwn proposed check.\n:::\n\n"+
			":::check{#c-hidden serves=\"dispatch://"+issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./4\"}\nHidden own check.\n:::\n")
	verKey := TreeRefKey(t, database, verDoc)

	childCreated := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Counts child", "parent": issue,
		"spec": ":::callout{#m}\nChild.\n:::\n", "force": true,
	}, "", http.StatusCreated)
	child, _ := TreeCreatedIssue(t, childCreated)
	childVerDoc := TreeUploadedDocument(t, send, child, "verification.md",
		":::check{#cx serves=\"dispatch://"+issue+"/spec#b-r1 dispatch://"+issue+"/spec#b-r2\" surface=\"api\" run=\"go test ./c\"}\nDescendant check serving two.\n:::\n\n"+
			":::check{#cx-prop serves=\"dispatch://"+issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./cp\"}\nProposed descendant check.\n:::\n")
	childVerKey := TreeRefKey(t, database, childVerDoc)

	// States: proposed + overtaken statements, proposed own + descendant checks; hidden requirement + check.
	setState := func(owner, id, state string) {
		TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+owner+"/nodes/"+url.PathEscape(id)+"/state",
			map[string]any{"state": state}, "", http.StatusOK)
	}
	setState(issue, specKey+"#r-prop", "proposed")
	setState(issue, specKey+"#r-over", "overtaken")
	setState(issue, verKey+"#c-prop", "proposed")
	setState(child, childVerKey+"#cx-prop", "proposed")
	for _, hiddenID := range []string{specKey + "#r-hidden", verKey + "#c-hidden"} {
		TreeHideNode(t, database, "block", hiddenID)
	}

	// Two question asks + one approval ask + two decisions (+ one reading) => decisions count = 4.
	for _, q := range []string{"Question one?", "Question two?"} {
		TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": q, "options": []map[string]string{{"label": "A"}, {"label": "B"}},
		}, "", http.StatusCreated)
	}
	TreeRequire(t, send, http.MethodPost, "/api/v1/artifacts/"+specID+"/approval-requests", map[string]any{}, "tree-agent", http.StatusCreated)

	// Oracle totals:
	// spec: r1, r2, r-prop, r-over = 4 (memo excluded, r-hidden excluded)
	// verification: own c1, c2, c-prop + descendant cx (serves 2, counted once) = 4 (c-hidden excluded, cx-prop excluded)
	// decisions: 2 question asks + d1 + d2 = 4 (approval ask excluded, g1 reading excluded)
	wantCounts := map[string]int{"spec": 4, "verification": 4, "decisions": 4}

	walkAll := func(version, view string, extra url.Values) []model.IssueTreeRead {
		q := url.Values{"view": {view}}
		for k, vs := range extra {
			q[k] = slices.Clone(vs)
		}
		var pages []model.IssueTreeRead
		for {
			ans := TreeRequire(t, send, http.MethodGet, version+"/issues/"+issue+"/tree?"+q.Encode(), nil, "", http.StatusOK)
			page := TreeJSON(t, ans)
			if len(page.Nodes) > capNodes {
				t.Errorf("%s/%s page cap exceeded: %d > %d", version, view, len(page.Nodes), capNodes)
			}
			if view == "conversation" || view == "graph" || q.Get("frame") == "1" {
				if got := TreeScopeCounts(t, ans); !reflect.DeepEqual(got, wantCounts) {
					t.Errorf("%s/%s page %d counts = %v, want %v", version, view, len(pages), got, wantCounts)
				}
			}
			pages = append(pages, page)
			if page.Cursor == nil {
				break
			}
			q.Set("cursor", *page.Cursor)
		}
		return pages
	}

	// Verify both scopes across pages and that counts never equal remaining on page 0.
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, view := range []string{"conversation", "graph"} {
			pages := walkAll(version, view, nil)
			if len(pages) < 2 {
				t.Fatalf("%s/%s must span multiple pages at cap %d", version, view, capNodes)
			}
			if pages[0].Remaining != nil {
				rem := *pages[0].Remaining
				if rem == wantCounts["spec"] || rem == wantCounts["verification"] || rem == wantCounts["decisions"] {
					t.Errorf("%s/%s remaining (%d) accidentally matched a filter count", version, view, rem)
				}
			}
		}
		// Verify each filter view read to its last page matches oracle counts (and with frame=1 carries them on every page).
		specPages := walkAll(version, "spec", url.Values{"frame": {"1"}})
		verPages := walkAll(version, "verification", url.Values{"frame": {"1"}})
		decPages := walkAll(version, "decisions", url.Values{"frame": {"1"}})

		specMembers := 0
		for _, n := range TreeJoinPages(specPages).Nodes {
			if n.Role == "query" && !n.Memo {
				specMembers++
			}
		}
		verChecks := 0
		for _, n := range TreeJoinPages(verPages).Nodes {
			if n.Supertag == "check" {
				verChecks++
			}
		}
		decMembers := 0
		for _, n := range TreeJoinPages(decPages).Nodes {
			if n.Role == "query" && (n.Kind == "ask" || n.Supertag == "decision") {
				decMembers++
			}
		}
		if specMembers != wantCounts["spec"] || verChecks != wantCounts["verification"] || decMembers != wantCounts["decisions"] {
			t.Errorf("%s filter page totals (%d, %d, %d) != oracle %v", version, specMembers, verChecks, decMembers, wantCounts)
		}
	}

	// Verify comments_before page carries no counts (need > contracts.TreeCommentPageSize comments).
	for n := range contracts.TreeCommentPageSize + 2 {
		TreeComment(t, send, issue, fmt.Sprintf("Comment %03d", n), nil)
	}
	firstScope := TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+issue+"/tree?view=conversation", nil, ""))
	if firstScope.CommentsBefore == nil {
		t.Fatal("expected comments_before cursor past comment page bound")
	}
	older := TreeRequire(t, send, http.MethodGet, "/api/v2/issues/"+issue+"/tree?"+url.Values{
		"view": {"conversation"}, "comments_before": {*firstScope.CommentsBefore},
	}.Encode(), nil, "", http.StatusOK)
	if TreeScopeCounts(t, older) != nil {
		t.Errorf("comments_before page must carry no counts: %s", older.Body)
	}

	// Writing a requirement between two pages invalidates old cursors (including on decisions&frame=1!).
	decFirst := TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+issue+"/tree?view=decisions&frame=1", nil, ""))
	if decFirst.Cursor == nil {
		t.Fatal("decisions&frame=1 must page at cap 3")
	}
	TreeRequire(t, send, http.MethodPost, "/api/v1/artifacts/"+specID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "\n:::requirement{#r-added}\nAdded between pages.\n:::\n"}},
	}, "", http.StatusOK)
	stale := send(http.MethodGet, "/api/v2/issues/"+issue+"/tree?"+url.Values{
		"view": {"decisions"}, "frame": {"1"}, "cursor": {*decFirst.Cursor},
	}.Encode(), nil, "")
	if stale.Status != http.StatusBadRequest || !bytes.Contains(stale.Body, []byte(`"INVALID_QUERY"`)) {
		t.Errorf("changed count between pages must refuse old cursor 400 INVALID_QUERY, got %d %s", stale.Status, stale.Body)
	}
}
