//go:build basebuild

package main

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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	treeScopesRU1          = "47c4815299d1bc7a5828dbde03ce914e2ce0fe32"
	treeScopesRU2          = "3c97ce0624a3c3fb2cbbc164b173aa3fcb5f4b63"
	treeScopesRU2KindsEcho = "09ed2cd354c3d349776d686321d7ae7f8ffafd90"
)

// scopeBuildSender adds a fixed selection to the existing page walker without replacing its
// bounded-page, cursor, duplicate-identity or exact-remaining assertions.
func scopeBuildSender(send apitest.TreeSend, version, view string) apitest.TreeSend {
	return func(method, path string, body any, session string) apitest.TreeAnswer {
		if method == http.MethodGet && strings.Contains(path, "/tree") {
			u, err := url.Parse(path)
			if err != nil {
				panic(err)
			}
			u.Path = strings.Replace(u.Path, "/api/v1/", version+"/", 1)
			q := u.Query()
			q.Set("view", view)
			u.RawQuery = q.Encode()
			path = u.String()
		}
		return send(method, path, body, session)
	}
}

func TestNodeReadTreeScopes(t *testing.T) {
	builds := prepareNamedBuilds(t)
	if baseline := builds.build(t, baselineBuild).Commit; baseline != treeScopesRU1 {
		couldNotRun(t, "BASELINE_SHA must name RU1 "+treeScopesRU1+", got "+baseline)
	}
	if builds.evidence == "" {
		couldNotRun(t, "EVIDENCE_DIR is required")
	}
	dsn := storetest.Empty(t)
	builds.start(t, baselineBuild, dsn, dispatchOptions{SettleDelay: time.Hour})
	// The staged writer seeds the readable-but-not-yet-creatable plan_role through the real API.
	builds.start(t, headBuild, dsn, dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_CREATE_STAGED": "1"}})
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	send := treeBuildSender(t, builds, headBuild, false)
	f := apitest.SeedTreeScopeFixture(t, conn, send, "NSCOPES")
	// Prove the stored role through an ordinary reader, not a process that enables staged writes.
	builds.start(t, headBuild, dsn, dispatchOptions{SettleDelay: time.Hour})
	send = treeBuildSender(t, builds, headBuild, false)
	keepTreeFixture(t, builds, "scopes-source-oracle", f)

	t.Run("conversation-scope", func(t *testing.T) {
		apitest.CheckTreeScopeMembers(t, f, send, "/api/v2", "conversation")
	})
	t.Run("graph-scope-holds-every-member", func(t *testing.T) {
		apitest.CheckTreeScopeMembers(t, f, send, "/api/v2", "graph")
	})
	t.Run("serving-check-under-two-statements", func(t *testing.T) {
		apitest.CheckTreeServingCheckUnderTwoStatements(t, f, send, "/api/v2")
	})
	t.Run("one-block-id-in-two-issues", func(t *testing.T) {
		read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view=graph", nil, ""))
		var same []string
		for _, node := range read.Nodes {
			if node.BlockID == "same" {
				same = append(same, node.ID)
			}
		}
		slices.Sort(same)
		want := []string{f.Task, f.ChildTask}
		slices.Sort(want)
		if !slices.Equal(same, want) {
			t.Errorf("one-block-id-in-two-issues: got %v, want %v", same, want)
		}
	})
	t.Run("child-issue-rows", func(t *testing.T) {
		for _, status := range model.IssueStatuses {
			if _, err := conn.Exec(context.Background(), `update issues set status = $2 where key = $1`, f.Child, status); err != nil {
				t.Fatal(err)
			}
			read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view=graph", nil, ""))
			found := false
			for _, node := range read.Nodes {
				if node.ID == f.Child {
					found = true
					if node.Status != status || node.Author == nil || len(node.Author) != 0 || node.State != "live" {
						t.Errorf("child-issue-rows lifecycle %s: %+v", status, node)
					}
				}
			}
			if !found {
				t.Fatalf("child-issue-rows missing %s at status %s", f.Child, status)
			}
		}
		if _, err := conn.Exec(context.Background(), `update issues set status = $2 where key = $1`, f.Child, model.IssueStatusTriage); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("descendant-result-states", func(t *testing.T) {
		apitest.CheckTreeDescendantResultStates(t, conn, send, f.Project)
	})
	t.Run("cross-project-child", func(t *testing.T) {
		apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/projects", map[string]any{"key": "OTHERP", "name": "Other project"}, "", http.StatusCreated)
		created := apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "OTHERP", "title": "Cross-project child", "parent": f.Issue, "force": true,
		}, "", http.StatusCreated)
		foreignKey, _ := apitest.TreeCreatedIssue(t, created)
		read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view=graph", nil, ""))
		found := false
		for _, node := range read.Nodes {
			if node.Kind == "issue" && node.ID == foreignKey && node.Parent != nil && node.Parent.ID == f.Issue && len(node.Author) == 0 && node.Status == model.IssueStatusTriage {
				found = true
			}
		}
		if !found {
			t.Errorf("cross-project-child %s missing or wrong shape", foreignKey)
		}
		// Unlink so the remaining subtests see the original fixture set.
		apitest.TreeRequire(t, send, http.MethodPatch, "/api/v1/issues/"+foreignKey, map[string]any{"parent": nil}, "", http.StatusOK)
	})
	t.Run("v2-answers-as-v1", func(t *testing.T) {
		for _, view := range []string{"conversation", "graph"} {
			left := apitest.TreeRequire(t, send, http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view="+view, nil, "", http.StatusOK)
			right := apitest.TreeRequire(t, send, http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view="+view, nil, "", http.StatusOK)
			if !bytes.Equal(left.Body, right.Body) {
				t.Errorf("scope %s version bytes differ", view)
			}
		}
		answer := send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view=graph&unknown=1", nil, "")
		if answer.Status != http.StatusBadRequest || !bytes.Contains(answer.Body, []byte(`"QUERY_KEY_UNKNOWN"`)) {
			t.Errorf("unknown query: %d %s", answer.Status, answer.Body)
		}
	})
	t.Run("wrong-or-missing-scope-echo", func(t *testing.T) {
		old := treeBuildSender(t, builds, baselineBuild, false)
		v1 := apitest.TreeRequire(t, old, http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?view=graph", nil, "", http.StatusOK)
		var body map[string]json.RawMessage
		if err := json.Unmarshal(v1.Body, &body); err != nil {
			t.Fatal(err)
		}
		if _, ok := body["view"]; ok {
			t.Error("RU1 unsupported scope must have no view echo")
		}
		apitest.TreeRequire(t, old, http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view=graph", nil, "", http.StatusNotFound)
	})
	t.Run("deeper-than-32", func(t *testing.T) {
		root := apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{"project": f.Project, "title": "Deep booted root", "force": true}, "", http.StatusCreated)
		key, _ := apitest.TreeCreatedIssue(t, root)
		if _, err := conn.Exec(context.Background(), `insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			select $1 || '-' || n, $1, n, 'Deep row ' || n, case when n = 200 then $2 else $1 || '-' || (n - 1) end,
			'{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
			from generate_series(200, 239) n order by n`, f.Project, key); err != nil {
			t.Fatal(err)
		}
		read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+key+"/tree?view=graph", nil, ""))
		found := map[string]bool{}
		for _, node := range read.Nodes {
			if node.Kind == "issue" {
				found[node.ID] = true
			}
		}
		for n := 200; n < 240; n++ {
			if !found[fmt.Sprintf("%s-%d", f.Project, n)] {
				t.Errorf("deeper-than-32: missing issue %d", n)
			}
		}
		if _, err := conn.Exec(context.Background(), `update issues set parent_key = $2 where key = $1`, key, f.Project+"-239"); err != nil {
			t.Fatal(err)
		}
		t.Run("cycle-through-root", func(t *testing.T) {
			read := apitest.TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+key+"/tree?view=graph", nil, ""))
			seen := map[string]bool{}
			for _, node := range read.Nodes {
				id := node.Kind + ":" + node.ID
				if seen[id] {
					t.Errorf("cycle repeats %s", id)
				}
				seen[id] = true
				if node.ID == key && node.Parent != nil {
					t.Errorf("cycle overwrites requested root: %+v", node)
				}
			}
			if len(seen) != 41 {
				t.Errorf("cycle distinct membership: %d, want 41", len(seen))
			}
		})
	})
	t.Run("descendant-node-over-the-byte-bound", func(t *testing.T) {
		root := apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": f.Project, "title": "Oversized descendant root",
			"spec": ":::requirement{#r1}\nOversized check serves this.\n:::\n", "force": true,
		}, "", http.StatusCreated)
		rootKey, _ := apitest.TreeCreatedIssue(t, root)
		child := apitest.TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": f.Project, "title": "Oversized child", "parent": rootKey,
			"spec": ":::callout{#m}\nChild.\n:::\n", "force": true,
		}, "", http.StatusCreated)
		childKey, _ := apitest.TreeCreatedIssue(t, child)
		// Stay below the 1 MiB stored Markdown bound while exceeding the 2,000,000-byte JSON bound via escaped quotes.
		bigText := strings.Repeat("\"", 1_000_100)
		docID := apitest.TreeUploadedDocument(t, send, childKey, "verification.md",
			":::check{#a-huge serves=\"dispatch://"+rootKey+"/spec#b-r1\" surface=\"api\" run=\"go test ./big\"}\n"+bigText+"\n:::\n\n"+
				":::check{#b-after serves=\"dispatch://"+rootKey+"/spec#b-r1\" surface=\"api\" run=\"go test ./small\"}\nAfter huge.\n:::\n")
		docKey := apitest.TreeRefKey(t, conn, docID)
		hugeID, afterID := docKey+"#a-huge", docKey+"#b-after"
		cursor := ""
		refusedHuge, sawAfter := false, false
		for {
			q := url.Values{"view": {"graph"}}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			ans := send(http.MethodGet, "/api/v2/issues/"+rootKey+"/tree?"+q.Encode(), nil, "")
			if ans.Status == http.StatusRequestEntityTooLarge {
				var refusal struct {
					Code   string             `json:"code"`
					Node   model.IssueTreeEnd `json:"node"`
					Cursor *string            `json:"cursor"`
				}
				if err := json.Unmarshal(ans.Body, &refusal); err != nil {
					t.Fatal(err)
				}
				if refusal.Code != "TREE_NODE_TOO_LARGE" || refusal.Node.ID != hugeID || refusal.Cursor == nil {
					t.Fatalf("descendant-node-over-the-byte-bound refusal: %+v", refusal)
				}
				refusedHuge = true
				cursor = *refusal.Cursor
				continue
			}
			page := apitest.TreeJSON(t, ans)
			for _, node := range page.Nodes {
				if node.ID == afterID {
					sawAfter = true
				}
			}
			if page.Cursor == nil {
				break
			}
			cursor = *page.Cursor
		}
		if !refusedHuge || !sawAfter {
			t.Errorf("descendant-node-over-the-byte-bound: refusedHuge=%v sawAfter=%v", refusedHuge, sawAfter)
		}
	})

	uncapped := map[string]model.IssueTreeRead{}
	for _, view := range []string{"conversation", "graph"} {
		uncapped[view] = apitest.TreeJSON(t, send(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view="+view, nil, ""))
	}
	builds.start(t, headBuild, dsn, dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_TREE_PAGE_NODES": "3"}})
	narrow := treeBuildSender(t, builds, headBuild, false)

	t.Run("pages-across-descendant-boundaries", func(t *testing.T) {
		for _, view := range []string{"conversation", "graph"} {
			pages := treeWalkPages(t, scopeBuildSender(narrow, "/api/v2", view), f.Issue, "", 3)
			got, want := treePageIDs(pages, false), treePageIDs([]model.IssueTreeRead{uncapped[view]}, false)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s page identities differ: %v / %v", view, got, want)
			}
			queryIDs := func(pages []model.IssueTreeRead) []string {
				var ids []string
				for _, page := range pages {
					for _, node := range page.Nodes {
						if node.Role == "query" {
							ids = append(ids, node.Kind+":"+node.ID)
						}
					}
				}
				return ids
			}
			if !slices.Equal(queryIDs(pages), queryIDs([]model.IssueTreeRead{uncapped[view]})) {
				t.Errorf("%s query order changes across pages", view)
			}
		}
		// Child document edit between two pages refuses old cursor 400 INVALID_QUERY.
		first := apitest.TreeJSON(t, narrow(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?view=graph", nil, ""))
		if first.Cursor == nil {
			t.Fatal("graph fixture must page at cap 3")
		}
		apitest.TreeRequire(t, narrow, http.MethodPost, "/api/v1/artifacts/"+f.ChildSpec+"/edits",
			map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "\nChild edit.\n"}}}, "", http.StatusOK)
		// Child's check doc edit changes graph walk digest.
		childDocs := apitest.TreeRequire(t, narrow, http.MethodGet, "/api/v1/issues/"+f.Child+"/artifacts", nil, "", http.StatusOK)
		var listed []model.Artifact
		if err := json.Unmarshal(childDocs.Body, &listed); err != nil {
			t.Fatal(err)
		}
		for _, a := range listed {
			if a.Slug == "verification-md" {
				apitest.TreeRequire(t, narrow, http.MethodPost, "/api/v1/artifacts/"+a.ID+"/edits",
					map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Child check.", "with": "Edited child check."}}}, "", http.StatusOK)
			}
		}
		stale := narrow(http.MethodGet, "/api/v2/issues/"+f.Issue+"/tree?"+url.Values{"view": {"graph"}, "cursor": {*first.Cursor}}.Encode(), nil, "")
		if stale.Status != http.StatusBadRequest || !bytes.Contains(stale.Body, []byte(`"INVALID_QUERY"`)) {
			t.Errorf("child document edit between pages must refuse cursor 400 INVALID_QUERY: %d %s", stale.Status, stale.Body)
		}
	})
	t.Run("memo-marked-by-place", func(t *testing.T) {
		apitest.CheckTreeMemoMarkedByPlace(t, conn, narrow, f.Project, 3)
	})
	t.Run("filter-counts-across-pages", func(t *testing.T) {
		apitest.CheckTreeFilterCountsSeed(t, conn, narrow, f.Project, 3)
	})
	t.Run("comment-windows-hold-no-descendant", func(t *testing.T) {
		wRoot := apitest.TreeRequire(t, narrow, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": f.Project, "title": "Comment window root",
			"spec": ":::requirement{#r1}\nComment window requirement.\n:::\n", "force": true,
		}, "", http.StatusCreated)
		wKey, _ := apitest.TreeCreatedIssue(t, wRoot)
		wChild := apitest.TreeRequire(t, narrow, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": f.Project, "title": "Comment window child", "parent": wKey,
			"spec": ":::callout{#m}\nChild.\n:::\n", "force": true,
		}, "", http.StatusCreated)
		wChildKey, _ := apitest.TreeCreatedIssue(t, wChild)
		for n := range contracts.TreeCommentPageSize + 2 {
			apitest.TreeComment(t, narrow, wKey, fmt.Sprintf("Window comment %03d", n), nil)
		}
		first := apitest.TreeJSON(t, narrow(http.MethodGet, "/api/v2/issues/"+wKey+"/tree?view=graph", nil, ""))
		if first.CommentsBefore == nil {
			t.Fatal("expected comments_before past comment window")
		}
		olderAns := apitest.TreeRequire(t, narrow, http.MethodGet, "/api/v2/issues/"+wKey+"/tree?"+url.Values{
			"view": {"graph"}, "comments_before": {*first.CommentsBefore},
		}.Encode(), nil, "", http.StatusOK)
		if apitest.TreeScopeCounts(t, olderAns) != nil {
			t.Error("comments_before page must carry no counts")
		}
		older := apitest.TreeJSON(t, olderAns)
		for _, node := range older.Nodes {
			if node.Issue != "" || node.ID == wChildKey {
				t.Errorf("comment-windows-hold-no-descendant leaked %+v", node)
			}
		}
	})
	t.Run("filter-counts-on-a-cold-filter", func(t *testing.T) {
		apitest.CheckTreeColdFilterCounts(t, f, narrow, 3)
	})
	t.Run("memo-on-a-cold-filter", func(t *testing.T) {
		apitest.CheckTreeColdFilterMemo(t, f, narrow)
	})
	t.Run("frame-byte-compatibility", func(t *testing.T) {
		apitest.CheckTreeUnframedFilters(t, f, narrow)
	})
	t.Run("hidden-intermediate", func(t *testing.T) {
		apitest.TreeHideNode(t, conn, "issue", f.Child)
		pages := treeWalkPages(t, scopeBuildSender(narrow, "/api/v2", "graph"), f.Issue, "", 3)
		joined := apitest.TreeJoinPages(pages)
		foundGrandchild := false
		for _, node := range joined.Nodes {
			if node.ID == f.Child {
				t.Errorf("hidden-intermediate leaked hidden child %+v", node)
			}
			if node.ID == f.Grandchild {
				foundGrandchild = true
				if node.Parent == nil || node.Parent.ID != f.Issue {
					t.Errorf("hidden-intermediate grandchild must stand under root: %+v", node.Parent)
				}
			}
			if node.ID == f.GrandchildCheck && (node.Parent == nil || node.Parent.ID != f.Grandchild) {
				t.Errorf("hidden-intermediate grandchild check must keep canonical parent: %+v", node.Parent)
			}
		}
		if !foundGrandchild {
			t.Error("hidden-intermediate pruned visible grandchild")
		}
	})
}

// compareRU2UnframedAnswer compares one bound-RU2 answer with this head's answer on the same
// database. On this seed (no hidden, cyclic, deep or serving-task entries), the only permitted
// differences from bound RU2 (treeScopesRU2) are descendant-issue author/status and, on kind-filter
// requests, the top-level "kinds" echo added by supplier commit treeScopesRU2KindsEcho (sorted and
// deduplicated from the request's kind= parameters). Requests without kind= must carry no "kinds"
// key and must equal RU2 field for field.
func compareRU2UnframedAnswer(issueKey, query string, beforeBody, afterBody []byte) error {
	values, err := url.ParseQuery(query)
	if err != nil {
		return fmt.Errorf("parse query %q: %w", query, err)
	}
	askedKinds := slices.Clone(values["kind"])
	slices.Sort(askedKinds)
	askedKinds = slices.Compact(askedKinds)

	var bodies [2]map[string]json.RawMessage
	for i, raw := range [][]byte{beforeBody, afterBody} {
		if err := json.Unmarshal(raw, &bodies[i]); err != nil {
			return fmt.Errorf("unmarshal body %d: %w", i, err)
		}
	}
	if len(askedKinds) > 0 {
		if _, had := bodies[0]["kinds"]; had {
			return fmt.Errorf("RU2 baseline unexpectedly carried kinds: %s", beforeBody)
		}
		rawKinds, ok := bodies[1]["kinds"]
		if !ok {
			return fmt.Errorf("head omitted kinds echo (%s) for %q: %s", treeScopesRU2KindsEcho, query, afterBody)
		}
		var gotKinds []string
		if err := json.Unmarshal(rawKinds, &gotKinds); err != nil {
			return fmt.Errorf("unmarshal head kinds %s: %w", rawKinds, err)
		}
		if !slices.Equal(gotKinds, askedKinds) {
			return fmt.Errorf("head kinds echo = %v, want %v (%s)", gotKinds, askedKinds, treeScopesRU2KindsEcho)
		}
		delete(bodies[1], "kinds")
	} else if rawKinds, ok := bodies[1]["kinds"]; ok {
		return fmt.Errorf("head unexpectedly echoed kinds=%s on non-kind query %q", rawKinds, query)
	}

	var nodes [2][]map[string]json.RawMessage
	for i := range nodes {
		if err := json.Unmarshal(bodies[i]["nodes"], &nodes[i]); err != nil {
			return fmt.Errorf("unmarshal nodes %d: %w", i, err)
		}
	}
	if len(nodes[0]) != len(nodes[1]) {
		return fmt.Errorf("unframed membership changed: %s / %s", beforeBody, afterBody)
	}
	for i, n := range nodes[0] {
		if string(n["kind"]) == `"issue"` && string(n["id"]) != `"`+issueKey+`"` {
			nodes[1][i]["author"] = n["author"]
			delete(nodes[1][i], "status")
		}
	}
	for i := range bodies {
		bodies[i]["nodes"], err = json.Marshal(nodes[i])
		if err != nil {
			return fmt.Errorf("marshal normalized nodes %d: %w", i, err)
		}
	}
	if !reflect.DeepEqual(bodies[0], bodies[1]) {
		return fmt.Errorf("RU2 unframed answer changed beyond child author/status and %s kinds echo: %s / %s", treeScopesRU2KindsEcho, beforeBody, afterBody)
	}
	return nil
}

// TestNodeReadTreeScopesKeepRU2Answers compares every RU2 view and kind selector on one database
// between the bound RU2 baseline and this head. Only child author/status and supplier commit
// treeScopesRU2KindsEcho's exact top-level kinds echo on kind-filter queries may differ.
func TestNodeReadTreeScopesKeepRU2Answers(t *testing.T) {
	t.Run("controls", func(t *testing.T) {
		base := []byte(`{"issue":"RU2BYTES-1","nodes":[{"id":"RU2BYTES-1","kind":"issue"}]}`)
		if err := compareRU2UnframedAnswer("RU2BYTES-1", "kind=check&kind=result&kind=check", base,
			[]byte(`{"issue":"RU2BYTES-1","kinds":["check"],"nodes":[{"id":"RU2BYTES-1","kind":"issue"}]}`)); err == nil {
			t.Fatal("mismatched kinds echo passed; want failure")
		}
		if err := compareRU2UnframedAnswer("RU2BYTES-1", "view=spec", base,
			[]byte(`{"issue":"RU2BYTES-1","kinds":["requirement"],"nodes":[{"id":"RU2BYTES-1","kind":"issue"}]}`)); err == nil {
			t.Fatal("unexpected kinds key on non-kind query passed; want failure")
		}
		if err := compareRU2UnframedAnswer("RU2BYTES-1", "kind=check&kind=result&kind=check", base,
			[]byte(`{"issue":"RU2BYTES-1","kinds":["check","result"],"extra":true,"nodes":[{"id":"RU2BYTES-1","kind":"issue"}]}`)); err == nil {
			t.Fatal("extra top-level field passed; want failure")
		}
		if err := compareRU2UnframedAnswer("RU2BYTES-1", "kind=check&kind=result&kind=check", base,
			[]byte(`{"issue":"RU2BYTES-1","kinds":["check","result"],"nodes":[{"id":"RU2BYTES-1","kind":"issue","title":"changed"}]}`)); err == nil {
			t.Fatal("changed node field passed; want failure")
		}
	})
	builds := prepareNamedBuilds(t)
	if baseline := builds.build(t, baselineBuild).Commit; baseline != treeScopesRU2 {
		couldNotRun(t, "BASELINE_SHA must name bound RU2 "+treeScopesRU2+", got "+baseline)
	}
	if builds.evidence == "" {
		couldNotRun(t, "EVIDENCE_DIR is required")
	}
	dsn := storetest.Empty(t)
	builds.start(t, baselineBuild, dsn, dispatchOptions{SettleDelay: time.Hour})
	builds.start(t, headBuild, dsn, dispatchOptions{SettleDelay: time.Hour})
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	old, now := treeBuildSender(t, builds, baselineBuild, false), treeBuildSender(t, builds, headBuild, false)
	f := apitest.SeedTreeViewFixture(t, conn, old, "RU2BYTES")
	keepTreeFixture(t, builds, "ru2-byte-fixture", f)
	queries := []string{"", "view=spec", "view=verification", "view=decisions", "kind=check&kind=result&kind=check"}
	for _, kind := range append(pmdoc.TypedBlockNames(), "comment", "message", "issue", "lens", "risk", "constraint", "result", "finding", "prose") {
		queries = append(queries, "kind="+url.QueryEscape(kind))
	}
	for _, query := range queries {
		t.Run(query, func(t *testing.T) {
			path := "/api/v1/issues/" + f.Issue + "/tree"
			if query != "" {
				path += "?" + query
			}
			before := apitest.TreeRequire(t, old, http.MethodGet, path, nil, "", http.StatusOK)
			after := apitest.TreeRequire(t, now, http.MethodGet, path, nil, "", http.StatusOK)
			if err := compareRU2UnframedAnswer(f.Issue, query, before.Body, after.Body); err != nil {
				t.Error(err)
			}
		})
	}
}

// Descendant Plan integration waits for RU3's head, which serves view=plan.
