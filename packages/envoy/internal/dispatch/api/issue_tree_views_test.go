package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTreeViewsKeepEveryRequiredContext(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	send := treeTestSender(t, handler)
	f := apitest.SeedTreeViewFixture(t, database.Pool, send, "VIEWS")
	t.Run("spec-root-role", func(t *testing.T) {
		apitest.CheckTreeViews(t, f, send)
	})
	t.Run("view-text-comment-roles", func(t *testing.T) {
		apitest.CheckTreeKindIdentitiesAndThreads(t, database.Pool, send, f.Project)
	})
	t.Run("first-reference-pages", func(t *testing.T) {
		served.deps.TreePageNodes = 5
		pages := apitest.TreeViewPages(t, send, f.Issue, url.Values{"view": {"verification"}}, 5)
		read := apitest.TreeJoinPages(pages)
		if len(pages) < 2 {
			t.Fatal("fixture must exercise selected-context pagination")
		}
		if err := apitest.TreeUnservedRequirementError(read, f.SpecKey+"#unserved"); err != nil {
			t.Error(err)
		}
		apitest.TreeCheckViewPayloads(t, f, send, read)
		seen := map[string]bool{}
		for _, page := range pages {
			for _, node := range page.Nodes {
				seen[node.ID] = true
			}
			for _, node := range page.Nodes {
				if node.ID == f.SpecKey+"#r1" && (!seen[f.SpecKey+"#d1"] || !seen[f.Constraint]) {
					t.Error("T06 shaped and constraint context must arrive on the first requirement page")
				}
			}
		}
		served.deps.TreePageNodes = 0
	})
	t.Run("non-role-descendant-document-reuses-results", func(t *testing.T) {
		id := apitest.TreeUploadedDocument(t, send, f.Child, "other-evidence.md", checkServing("outside", "dispatch://"+f.Issue+"/spec#b-r1"))
		refKey := apitest.TreeRefKey(t, database.Pool, id)
		// This is retained legacy data in a non-role document, not a claim that today's record
		// route permits a new result there. The fixture copies an actual recorded result and
		// retraction, retaining their complete fields while naming the new check's real words.
		var resultID string
		if err := database.Pool.QueryRow(context.Background(), `insert into check_results
			(issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			 role, surface, run, observed, commit_sha, negative_control, failed, skipped, excluded,
			 verdict, screenshots, session, actor, created_at, event_seq)
			select r.issue_key, r.check_issue_key, d.artifact_id, d.block_id, d.changed_version, d.text_sha256,
			 r.role, r.surface, r.run, r.observed, r.commit_sha, r.negative_control, r.failed, r.skipped, r.excluded,
			 r.verdict, r.screenshots, r.session, r.actor, r.created_at, r.event_seq
			from check_results r cross join document_blocks d
			where r.id = $1::uuid and d.artifact_id = $2::uuid and d.block_id = 'outside' returning id::text`, f.ChildResult, id).Scan(&resultID); err != nil {
			t.Fatal(err)
		}
		apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/results/"+resultID+"/retract", map[string]any{"reason": "The retained run was wrong."}, "", 201)
		legacy, _, err := served.readDocumentChecks(context.Background(), f.Child, model.Artifact{ID: id, Slug: "other-evidence-md", Kind: "doc", RefKey: refKey, IssueKey: &f.Child}, noCommitNamed, nil)
		if err != nil || len(legacy.Checks) != 1 || len(legacy.Checks[0].Results) != 1 {
			t.Fatalf("non-role legacy result source: %+v: %v", legacy, err)
		}
		answerCompatibilityCurrency(legacy.Checks, noCommitNamed)
		read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=verification", nil, ""))
		checks, results := 0, 0
		for _, node := range read.Nodes {
			if node.ID == refKey+"#outside" {
				checks++
				check := legacy.Checks[0]
				if node.Issue != f.Child || !node.ReadOnly || node.Role != "context" || node.Check == nil || node.Check.TextSHA256 != check.SHA256 || node.Check.ChangedVersion != check.Version || !reflect.DeepEqual(node.Check.PassStands, check.PassStands) || !reflect.DeepEqual(node.Check.ComparedWith, check.ComparedWith) || node.Check.ComparedNothing != check.ComparedNothing {
					t.Errorf("non-role descendant preserves comparison/identity semantics: %+v versus %+v", node, check)
				}
			}
			if node.ID == resultID {
				results++
				if node.Result == nil || !reflect.DeepEqual(node.Result, &legacy.Checks[0].Results[0]) || node.Result.Retracted == nil {
					t.Errorf("non-role descendant preserves complete result/retraction: %+v", node.Result)
				}
			}
		}
		if checks != 1 || results != 1 {
			t.Errorf("C02 non-role descendant one identity/result set: checks=%d results=%d", checks, results)
		}
	})
	t.Run("nearest-visible-ancestor-and-own-spec", func(t *testing.T) {
		// Visibility is a node fact that no legacy document route can write.
		if _, err := database.Pool.Exec(context.Background(), `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = 'block' and id = $1`, f.SpecKey+"#outer"); err != nil {
			t.Fatal(err)
		}
		answer := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=spec", nil, "")
		read := apitest.TreeJSON(t, answer)
		for _, node := range read.Nodes {
			if node.ID == f.SpecKey+"#r1" && (node.Parent == nil || node.Parent.ID != f.Issue) {
				t.Errorf("T06 selected node's nearest visible ancestor: %+v", node.Parent)
			}
		}
		for _, hidden := range []string{f.SpecKey + "#outer", "Requirement context."} {
			if bytes.Contains(answer.Body, []byte(hidden)) {
				t.Errorf("T06 hidden marker/text leaked %q", hidden)
			}
		}
		apitest.TreeRequire(t, send, http.MethodPatch, "/api/v1/issues/"+f.Child, map[string]any{"parent": nil}, "", 200)
		child := apitest.TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Child+"/tree?view=spec", nil, ""))
		apitest.TreeSelection(t, child, "query", []string{"block:" + f.ChildSpecKey + "#child-memo"}, []string{"issue:" + f.Child})
	})
}

func TestVerificationViewIncludesUnservedRequirements(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	send := treeTestSender(t, handler)
	f := apitest.SeedTreeViewFixture(t, database.Pool, send, "UNSERVED")
	served.deps.TreePageNodes = 5
	read := apitest.TreeJoinPages(apitest.TreeViewPages(t, send, f.Issue, url.Values{"view": {"verification"}}, 5))
	if err := apitest.TreeUnservedRequirementError(read, f.SpecKey+"#unserved"); err != nil {
		t.Fatal(err)
	}
	t.Run("zero-check-requirements-page-as-context", func(t *testing.T) {
		served.deps.TreePageNodes = 1
		pages := apitest.TreeViewPages(t, send, f.Zero, url.Values{"view": {"verification"}}, 1)
		if len(pages) != 3 {
			t.Fatalf("T03 zero-check view is three pageable entries, got %d pages", len(pages))
		}
		got := apitest.TreeJoinPages(pages)
		var ids []string
		for _, node := range got.Nodes {
			ids = append(ids, node.ID)
		}
		if !slices.Equal(ids, []string{f.Zero, f.ZeroSpecKey + "#z1", f.ZeroSpecKey + "#z2"}) {
			t.Errorf("T03 zero-check exact context order: %v", ids)
		}
		for _, id := range []string{f.ZeroSpecKey + "#z1", f.ZeroSpecKey + "#z2"} {
			if err := apitest.TreeUnservedRequirementError(got, id); err != nil {
				t.Error(err)
			}
		}
	})
	t.Run("control-drop-unserved-requirement", func(t *testing.T) {
		fault := read
		fault.Nodes = slices.DeleteFunc(slices.Clone(read.Nodes), func(node model.IssueTreeNode) bool { return node.ID == f.SpecKey+"#unserved" })
		err := apitest.TreeUnservedRequirementError(fault, f.SpecKey+"#unserved")
		if err == nil || !strings.Contains(err.Error(), "T03 compulsory unserved requirement") {
			t.Fatalf("omission control must fail the independent named assertion, got %v", err)
		}
	})
	t.Run("legacy-proposed-check-exclusion", func(t *testing.T) {
		// CheckTreeDescendantScope reads each verification view as one page, so it runs at the route's default page size.
		pageNodes := served.deps.TreePageNodes
		served.deps.TreePageNodes = 0
		t.Cleanup(func() { served.deps.TreePageNodes = pageNodes })
		apitest.CheckTreeDescendantScope(t, database.Pool, send, f.Project)
	})
}

func TestTreeKindFilterUsesOneWalk(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	options, database := tracedIssueReadOptions(t, counter)
	handler, _, _, served := newRegisteredTestServer(t, options)
	send := treeTestSender(t, handler)
	f := apitest.SeedTreeViewFixture(t, database.Pool, send, "KINDS")
	apitest.CheckTreeKinds(t, f, send)
	t.Run("ask-uuid-and-human-selected-text-thread", func(t *testing.T) {
		apitest.CheckTreeKindIdentitiesAndThreads(t, database.Pool, send, f.Project)
	})
	t.Run("equivalent-cursors-and-pages", func(t *testing.T) {
		served.deps.TreePageNodes = 5
		first := apitest.TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=check&kind=result", nil, ""))
		if first.Cursor == nil {
			t.Fatal("kind fixture needs a continuation")
		}
		left := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+url.Values{"kind": {"check", "result"}, "cursor": {*first.Cursor}}.Encode(), nil, "")
		right := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+url.Values{"kind": {"result", "check", "result"}, "cursor": {*first.Cursor}}.Encode(), nil, "")
		if left.Status != 200 || right.Status != 200 || !bytes.Equal(left.Body, right.Body) {
			t.Errorf("canonical OR filters must share a cursor: %d %s / %d %s", left.Status, left.Body, right.Status, right.Body)
		}
		pages := apitest.TreeViewPages(t, send, f.Issue, url.Values{"kind": {"check", "result"}}, 5)
		apitest.TreeSelection(t, apitest.TreeJoinPages(pages), "tree", []string{"block:" + f.VerificationKey + "#c1", "result:" + f.Result, "block:" + f.ChildVerificationKey + "#cx", "result:" + f.ChildResult},
			[]string{"issue:" + f.Issue, "issue:" + f.Child, "block:" + f.SpecKey + "#r1", "block:" + f.SpecKey + "#r2", "comment:" + f.OnRequirement, "comment:" + f.OnCheck})
		served.deps.TreePageNodes = 0
	})
	t.Run("no-per-kind-or-per-node-database-walk", func(t *testing.T) {
		measure := func(query string) int {
			t.Helper()
			countedGet(t, handler, "/api/v1/issues/"+f.Zero+"/tree?"+query) // Warm document/display sources outside the count.
			counter.take()
			answer := countedGet(t, handler, "/api/v1/issues/"+f.Zero+"/tree?"+query)
			if answer.Code != 200 {
				t.Fatalf("measured read: %d %s", answer.Code, answer.Body.String())
			}
			return len(counter.take())
		}
		small := measure("kind=requirement")
		if duplicate := measure("kind=requirement&kind=requirement"); duplicate != small {
			t.Errorf("T03 repeated equivalent kind starts no extra source walk: %d versus %d", duplicate, small)
		}
		var more strings.Builder
		for index := range 64 {
			fmt.Fprintf(&more, "\n:::requirement{#more%02d}\nAdditional requirement %02d.\n:::\n", index, index)
		}
		apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/artifacts/"+f.ZeroSpec+"/edits", map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": more.String()}}}, "", 200)
		if large := measure("kind=requirement"); large > small {
			t.Errorf("T03 selection must batch database work, not query each node: %d for 66 requirements versus %d for two", large, small)
		}
	})
	t.Run("default-does-not-load-view-candidates", func(t *testing.T) {
		target := "/api/v1/issues/" + f.Issue + "/tree"
		measure := func() int {
			t.Helper()
			warm := countedGet(t, handler, target)
			if warm.Code != http.StatusOK {
				t.Fatalf("warm default read: %d %s", warm.Code, warm.Body.String())
			}
			counter.take()
			answer := countedGet(t, handler, target)
			statements := counter.take()
			if answer.Code != http.StatusOK {
				t.Fatalf("measured default read: %d %s", answer.Code, answer.Body.String())
			}
			return len(statements)
		}
		before := measure()
		// Separate owners exercise the per-issue results readers if the evidence gate is removed.
		candidates := map[string]string{}
		for index := range 4 {
			created := apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": f.Project, "title": fmt.Sprintf("Default-cost evidence owner %d", index),
				"parent": f.Issue, "spec": ":::callout{#memo}\nDescendant's own spec.\n:::\n", "force": true,
			}, "", http.StatusCreated)
			owner, _ := apitest.TreeCreatedIssue(t, created)
			document := apitest.TreeUploadedDocument(t, send, owner, "verification.md",
				":::check{#candidate serves=\"dispatch://"+f.Issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./tree\"}\nDescendant evidence.\n:::\n")
			check := apitest.TreeRefKey(t, database.Pool, document) + "#candidate"
			result := apitest.TreeRecordResult(t, send, owner, "candidate", "pass", strings.Repeat("c", 40))
			candidates["block:"+check] = owner
			candidates["result:"+result.ID] = owner
		}
		if after := measure(); after > before {
			t.Errorf("T03 default read must not load extra view candidates: %d round trips after four descendant check/result owners versus %d before", after, before)
		}
		verification := apitest.TreeJSON(t, send(http.MethodGet, target+"?view=verification", nil, ""))
		for _, node := range verification.Nodes {
			identity := node.Kind + ":" + node.ID
			if owner, expected := candidates[identity]; expected {
				if node.Issue != owner || !node.ReadOnly || node.Role != "context" {
					t.Errorf("descendant candidate must retain its real owner and context role: %+v, want owner %s", node, owner)
				}
				delete(candidates, identity)
			}
		}
		if len(candidates) != 0 {
			t.Fatalf("fixture must supply real descendant check/result candidates: missing %v", candidates)
		}
	})
}

func TestTreeQueryKeysAreValidated(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	send := treeTestSender(t, handler)
	f := apitest.SeedTreeViewFixture(t, database.Pool, send, "QUERYKEYS")
	for _, row := range apitest.TreeQueryErrors() {
		t.Run(row.Name, func(t *testing.T) { apitest.CheckTreeQueryError(t, send, f.Issue, row) })
	}
	served.deps.TreePageNodes = 5
	first := apitest.TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=check&kind=result", nil, ""))
	if first.Cursor == nil {
		t.Fatal("cursor query fixtures require a continuation")
	}
	cursor := *first.Cursor
	for _, row := range []apitest.TreeQueryError{
		{Name: "wrong-filter", Query: url.Values{"kind": {"ask"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"},
		{Name: "wrong-view", Query: url.Values{"view": {"spec"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"},
		{Name: "wrong-comment-window", Query: url.Values{"kind": {"check", "result"}, "cursor": {cursor}, "comments_before": {apitest.TreePagePosition(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), f.OnRequirement)}}.Encode(), Parameter: "cursor"},
	} {
		t.Run(row.Name, func(t *testing.T) { apitest.CheckTreeQueryError(t, send, f.Issue, row) })
	}
	t.Run("wrong-reader", func(t *testing.T) {
		query := url.Values{"kind": {"check", "result"}, "cursor": {cursor}}
		answer := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+query.Encode(), nil, "bob")
		if answer.Code != 400 || !strings.Contains(answer.Body.String(), `"INVALID_QUERY"`) || !strings.Contains(answer.Body.String(), "cursor") {
			t.Errorf("wrong reader must refuse cursor: %d %s", answer.Code, answer.Body.String())
		}
	})
	t.Run("wrong-issue", func(t *testing.T) {
		apitest.CheckTreeQueryError(t, send, f.Zero, apitest.TreeQueryError{Name: "wrong-issue", Query: url.Values{"kind": {"check", "result"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"})
	})
	t.Run("cursor-node-kind-is-not-filter", func(t *testing.T) {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		var held struct {
			Kind  string   `json:"k"`
			Kinds []string `json:"kinds"`
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &held); err != nil {
			t.Fatal(err)
		}
		if held.Kind != "block" || !slices.Equal(held.Kinds, []string{"check", "result"}) {
			t.Errorf("continuation node kind and canonical filter must be separate: %s", raw)
		}
	})
	t.Run("changed-selected-source", func(t *testing.T) {
		apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/artifacts/"+f.Verification+"/edits", map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Own check.", "with": "Own check changed."}}}, "", 200)
		apitest.CheckTreeQueryError(t, send, f.Issue, apitest.TreeQueryError{Name: "changed-source", Query: url.Values{"kind": {"check", "result"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"})
	})
}
