package api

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
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// setTreePageNodes sets the test server's tree page cap to nodes until t ends, and then puts back
// the cap it held (testcleanup.Add), so an assertion that stops t leaks no cap into later tests.
func setTreePageNodes(t *testing.T, served *server, nodes int) {
	t.Helper()
	held := served.deps.TreePageNodes
	served.deps.TreePageNodes = nodes
	testcleanup.Add(t, func() { served.deps.TreePageNodes = held })
}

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
		setTreePageNodes(t, served, 5)
		pages, _ := apitest.TreeVerificationPages(t, f, send, 5)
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
	t.Run("hidden-text-stays-cut-on-evidence-reread", func(t *testing.T) {
		// A visible check serves a requirement alice may not see, so the evidence read asks the
		// spec for that requirement again. The other requirement she may not see, held by the same
		// visible callout, must stay cut out of every text the read answers.
		const other = "Other hidden words."
		created := apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": f.Project, "title": "Hidden blocks stay cut", "force": true,
			"spec": "::::callout{#holder}\nVisible holder words.\n\n:::requirement{#served}\nServed hidden words.\n:::\n\n" +
				":::requirement{#other}\n" + other + "\n:::\n::::\n",
		}, "", http.StatusCreated)
		issue, spec := apitest.TreeCreatedIssue(t, created)
		specKey := apitest.TreeRefKey(t, database.Pool, spec)
		apitest.TreeUploadedDocument(t, send, issue, "verification.md", checkServing("serving", "dispatch://"+issue+"/spec#b-served"))
		// Visibility is a node fact that no legacy document route can write.
		hidden, err := database.Pool.Exec(context.Background(), `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = 'block' and id = any($1)`,
			[]string{specKey + "#served", specKey + "#other"})
		if err != nil {
			t.Fatal(err)
		}
		if hidden.RowsAffected() != 2 {
			t.Fatalf("hide both nested requirements from alice: %d rows, want 2", hidden.RowsAffected())
		}
		target := "/api/v1/issues/" + issue + "/tree?view=spec"
		drawn := treesRequest(t, handler, target, true)
		for name, read := range map[string]model.IssueTreeRead{
			"plain":      apitest.TreeJSON(t, send(http.MethodGet, target, nil, "")),
			"with trees": apitest.TreeJSON(t, apitest.TreeAnswer{Status: drawn.Code, Body: drawn.Body.Bytes()}),
		} {
			holder := false
			for _, node := range read.Nodes {
				if node.ID == specKey+"#holder" && strings.Contains(node.Text, "Visible holder words.") {
					holder = true
				}
				if strings.Contains(node.Text, other) {
					t.Errorf("T06 %s read: a hidden block's words came back in the text of %s: %q", name, node.ID, node.Text)
				}
				if bytes.Contains(node.TextTree, []byte(other)) {
					t.Errorf("T06 %s read: a hidden block's words came back in the text tree of %s: %s", name, node.ID, node.TextTree)
				}
			}
			if !holder {
				t.Errorf("T06 %s read: the visible callout holding both hidden requirements must be answered with its own words: %+v", name, read.Nodes)
			}
		}
	})
}

func TestVerificationViewIncludesUnservedRequirements(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	send := treeTestSender(t, handler)
	f := apitest.SeedTreeViewFixture(t, database.Pool, send, "UNSERVED")
	setTreePageNodes(t, served, 5)
	read := apitest.TreeJoinPages(apitest.TreeViewPages(t, send, f.Issue, url.Values{"view": {"verification"}}, 5))
	if err := apitest.TreeUnservedRequirementError(read, f.SpecKey+"#unserved"); err != nil {
		t.Fatal(err)
	}
	t.Run("zero-check-requirements-page-as-context", func(t *testing.T) {
		setTreePageNodes(t, served, 1)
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
		apitest.CheckTreeUnservedControl(t, f, read)
	})
	t.Run("legacy-proposed-check-exclusion", func(t *testing.T) {
		// CheckTreeDescendantScope reads each verification view as one page, so it runs at the route's default page size.
		setTreePageNodes(t, served, 0)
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
	// countZero is the round trips one warm read of f's zero-check issue under query sends.
	countZero := func(t *testing.T, query string) int {
		t.Helper()
		countedGet(t, handler, "/api/v1/issues/"+f.Zero+"/tree?"+query) // Warm document/display sources outside the count.
		counter.take()
		answer := countedGet(t, handler, "/api/v1/issues/"+f.Zero+"/tree?"+query)
		if answer.Code != 200 {
			t.Fatalf("measured read of %q: %d %s", query, answer.Code, answer.Body.String())
		}
		return len(counter.take())
	}
	t.Run("ask-uuid-and-human-selected-text-thread", func(t *testing.T) {
		apitest.CheckTreeKindIdentitiesAndThreads(t, database.Pool, send, f.Project)
	})
	t.Run("kind-answer-names-its-filter", func(t *testing.T) {
		// A server that reads no kind answers the whole walk with no view, so a kind read names
		// the kinds it applied, sorted and each once as its cursor binds them, and a read with no
		// kind names none.
		for _, row := range []struct {
			query string
			kinds []string
		}{
			{"kind=result&kind=check&kind=result", []string{"check", "result"}},
			{"kind=constraint", []string{"constraint"}},
			{"", nil},
			{"view=verification", nil},
		} {
			answer := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+row.query, nil, "")
			var named struct {
				Kinds *[]string `json:"kinds"`
			}
			if err := json.Unmarshal(answer.Body, &named); err != nil || answer.Status != http.StatusOK {
				t.Fatalf("read of %q: %d %s (%v)", row.query, answer.Status, answer.Body, err)
			}
			var got []string
			if named.Kinds != nil {
				got = *named.Kinds
			}
			if (named.Kinds != nil) != (row.kinds != nil) || !slices.Equal(got, row.kinds) {
				t.Errorf("T07 a read of %q names the kinds %q (member present: %t), want %q", row.query, got, named.Kinds != nil, row.kinds)
			}
		}
	})
	t.Run("equivalent-cursors-and-pages", func(t *testing.T) {
		setTreePageNodes(t, served, 5)
		apitest.CheckTreeEquivalentKindCursors(t, f, send, 5)
	})
	t.Run("one-evidence-pass", func(t *testing.T) {
		// kind=check&kind=result asks for the Verification view's members, and this issue holds
		// no check and no result, so it selects none. The view reads the same walk with the same
		// one evidence pass, and keeps the issue's requirements and their shaping context besides,
		// so the kind read sends no more round trips than the view. A second pass sends more.
		kinds, view := countZero(t, "kind=check&kind=result"), countZero(t, "view=verification")
		if kinds > view {
			t.Errorf("T03 a kind read makes one evidence pass: %d round trips for kind=check&kind=result, which selects nothing here, versus %d for view=verification of the same issue", kinds, view)
		}
	})
	t.Run("no-per-kind-or-per-node-database-walk", func(t *testing.T) {
		small := countZero(t, "kind=requirement")
		if duplicate := countZero(t, "kind=requirement&kind=requirement"); duplicate != small {
			t.Errorf("T03 repeated equivalent kind starts no extra source walk: %d versus %d", duplicate, small)
		}
		var more strings.Builder
		for index := range 64 {
			fmt.Fprintf(&more, "\n:::requirement{#more%02d}\nAdditional requirement %02d.\n:::\n", index, index)
		}
		apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/artifacts/"+f.ZeroSpec+"/edits", map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": more.String()}}}, "", 200)
		if large := countZero(t, "kind=requirement"); large > small {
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
		t.Run(row.Name, func(t *testing.T) { apitest.CheckTreeQueryError(t, send, "/api/v1", f.Issue, row) })
	}
	setTreePageNodes(t, served, 5)
	cursor := apitest.TreeKindCursor(t, f, send)
	for _, row := range apitest.TreeCursorQueryErrors(f, cursor) {
		t.Run(row.Name, func(t *testing.T) { apitest.CheckTreeQueryError(t, send, "/api/v1", f.Issue, row) })
	}
	t.Run("wrong-reader", func(t *testing.T) {
		query := url.Values{"kind": {"check", "result"}, "cursor": {cursor}}
		answer := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+query.Encode(), nil, "bob")
		if answer.Code != 400 || !strings.Contains(answer.Body.String(), `"INVALID_QUERY"`) || !strings.Contains(answer.Body.String(), "cursor") {
			t.Errorf("wrong reader must refuse cursor: %d %s", answer.Code, answer.Body.String())
		}
	})
	t.Run("wrong-issue", func(t *testing.T) {
		apitest.CheckTreeQueryError(t, send, "/api/v1", f.Zero, apitest.TreeKindCursorError("wrong-issue", cursor))
	})
	t.Run("cursor-node-kind-is-not-filter", func(t *testing.T) {
		apitest.CheckTreeKindCursor(t, cursor)
	})
	t.Run("changed-selected-source", func(t *testing.T) {
		apitest.CheckTreeChangedSourceCursor(t, f, send, cursor)
	})
	t.Run("scopes-frame-and-v2-query", func(t *testing.T) {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, query := range []string{"view=conversation", "view=graph", "view=spec&frame=1", "view=spec&frame=0", "view=spec&frame=true", "view=verification&frame=1", "view=decisions&frame=1", "view=conversation&frame=1", "view=graph&frame=1"} {
				apitest.TreeRequire(t, send, http.MethodGet, version+"/issues/"+f.Issue+"/tree?"+query, nil, "", http.StatusOK)
			}
			for _, row := range []apitest.TreeQueryError{
				{Name: "frame-without-view", Query: "frame=1", Parameter: "frame"},
				{Name: "frame-with-kind", Query: "kind=check&frame=1", Parameter: "frame"},
				{Name: "frame-invalid", Query: "view=spec&frame=yes", Parameter: "frame"},
				{Name: "frame-empty", Query: "view=spec&frame=", Parameter: "frame"},
				{Name: "duplicate-frame", Query: "view=spec&frame=1&frame=1", Parameter: "frame"},
				{Name: "unknown-view", Query: "view=plan", Parameter: "view"},
				{Name: "historical-conversation", Query: "view=conversation&v=1", Parameter: "v"},
				{Name: "historical-graph", Query: "view=graph&v=1", Parameter: "v"},
			} {
				apitest.CheckTreeQueryError(t, send, version, f.Issue, row)
			}
		}
		for _, query := range []string{"version=1", "view=graph&undeclared=1"} {
			answer := send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?"+query, nil, "")
			if answer.Status != http.StatusBadRequest || !bytes.Contains(answer.Body, []byte(`"QUERY_KEY_UNKNOWN"`)) {
				t.Errorf("/api/v2 %s: got %d %s, want 400 QUERY_KEY_UNKNOWN", query, answer.Status, answer.Body)
			}
		}
		setTreePageNodes(t, served, 3)
		framed := apitest.TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view=spec&frame=1", nil, ""))
		if framed.Cursor == nil {
			t.Fatal("framed spec fixture must page at cap 3")
		}
		mismatch := send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?"+url.Values{"view": {"spec"}, "cursor": {*framed.Cursor}}.Encode(), nil, "")
		if mismatch.Status != http.StatusBadRequest || !bytes.Contains(mismatch.Body, []byte(`"INVALID_QUERY"`)) {
			t.Errorf("frame cursor mismatch must refuse: %d %s", mismatch.Status, mismatch.Body)
		}
	})
}
