//go:build basebuild

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// treeBuildSender is treeBuildSenderAs as the harness's person, dispatchTestLogin.
func treeBuildSender(t *testing.T, run *namedBuildRun, role buildRole, trees bool) apitest.TreeSend {
	t.Helper()
	return treeBuildSenderAs(t, run, role, trees, dispatchTestLogin)
}

// treeBuildSenderAs sends as login, a person, through the named build's real HTTP process and
// saves both sides of every request, including writes and refusals. Its answers also enter the
// named-build manifest.
//
// It is bound to the process role runs when it is made, not to whichever runs later:
// namedBuildRun.start replaces build.process with a process scoped to the subtest that started
// it, which stops when that subtest ends. TestNodeReadTree's send is made before legacy-views,
// legacy-kind and query-errors start head again under a test page cap, and legacy-paging and the
// rows after it go on sending through it to the first head process, which still runs.
func treeBuildSenderAs(t *testing.T, run *namedBuildRun, role buildRole, trees bool, login string) apitest.TreeSend {
	t.Helper()
	build := run.build(t, role)
	process := build.process
	return func(method, path string, body any, session string) apitest.TreeAnswer {
		input := ""
		header := asUser(login)
		contentType := "application/json"
		if session != "" {
			body = apitest.TreeActorBody(t, body, session)
			header = http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
		}
		if upload, ok := body.(apitest.TreeUpload); ok {
			data, mime, err := apitest.MultipartUpload(map[string]string{"name": upload.Name}, upload.Name, upload.ContentType, upload.Content)
			if err != nil {
				t.Fatal(err)
			}
			input, contentType = data.String(), mime
			header.Set("Content-Type", contentType)
		} else if body != nil {
			input = encodeJSON(t, body)
		}
		if trees {
			header.Set("Dispatch-Trees", "1")
		}
		answer := process.send(t, method, path, input, header)
		sum := sha256.Sum256(answer.body)
		kept := namedAnswer{Sequence: len(run.answers) + 1, Role: role.name, Commit: build.Commit, Method: method, Path: path, Status: answer.status, ContentType: answer.header.Get("Content-Type"), BodySHA256: hex.EncodeToString(sum[:])}
		if run.evidence != "" {
			stem := fmt.Sprintf("%04d-%s", kept.Sequence, role.name)
			kept.File = filepath.Join("answers", stem+".http")
			if err := os.WriteFile(filepath.Join(run.evidence, kept.File), rawAnswer(answer), 0o644); err != nil {
				t.Fatal(err)
			}
			// The secret stand-in token authenticates this owned test process only. Evidence keeps
			// the author and body, never the Authorization header.
			var request bytes.Buffer
			fmt.Fprintf(&request, "%s %s HTTP/1.1\r\nContent-Type: %s\r\n", method, path, contentType)
			fmt.Fprintf(&request, "Host: 127.0.0.1:%d\r\n", process.port)
			if trees {
				request.WriteString("Dispatch-Trees: 1\r\n")
			}
			if session == "" {
				fmt.Fprintf(&request, "X-Dispatch-User: %s\r\n", login)
			}
			request.WriteString("\r\n")
			request.WriteString(input)
			if err := os.WriteFile(filepath.Join(run.evidence, "answers", stem+".request.http"), request.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		run.answers = append(run.answers, kept)
		return apitest.TreeAnswer{Status: answer.status, Header: answer.header, Body: answer.body}
	}
}

func keepTreeFixture(t *testing.T, builds *namedBuildRun, name string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if builds.evidence == "" {
		couldNotRun(t, "EVIDENCE_DIR is required for tree requests, responses and the fixture manifest")
	}
	if err := os.WriteFile(filepath.Join(builds.evidence, name+".json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestNodeReadTree checks the unswitched read. Its subtests use the named-build fixture,
// real Dispatch processes and an owned Postgres database. A missing build identity or baseline
// binary fails in prepareNamedBuilds; no prerequisite is skipped.
func TestNodeReadTree(t *testing.T) {
	builds := prepareNamedBuilds(t)
	if builds.evidence == "" {
		couldNotRun(t, "EVIDENCE_DIR is required")
	}
	databaseURL := storetest.Empty(t)
	builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour})
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	send := treeBuildSender(t, builds, headBuild, true)
	t.Run("legacy-skeleton", func(t *testing.T) {
		fixture := apitest.SeedTreeFixture(t, conn, send)
		workflow := apitest.TreeWorkflow(t, send, fixture.Issue)
		keepTreeFixture(t, builds, "legacy-skeleton-fixture", struct {
			Fixture  apitest.TreeFixture `json:"fixture"`
			Workflow []string            `json:"workflow_excluded"`
		}{fixture, workflow})
		answer := send(http.MethodGet, "/api/v1/issues/"+fixture.Issue+"/tree", nil, "")
		read := apitest.CheckTreeFixture(t, fixture, answer)
		for _, id := range workflow {
			if bytes.Contains(answer.Body, []byte(id)) {
				t.Errorf("workflow subtree excluded: %s leaked", id)
			}
		}
		stored := false
		for _, tuple := range read.Tuples {
			if tuple.Kind == "serves" && tuple.To.ID == fixture.SpecKey+"#r1" && tuple.From.ID != "same" {
				stored = true
			}
		}
		if !stored {
			t.Error("tuple endpoints use store ids: stored serves tuple missing")
		}
		t.Run("nearest-visible-ancestor", func(t *testing.T) {
			// A reply stands under the post it answers, so a deleted head keeps its reply; the
			// block the reply names, gone with the head's body, is answered nowhere.
			expected := apitest.TreeExpected{Kind: "comment", ID: fixture.BlockReply, ParentKind: "comment", ParentID: fixture.Head}
			keepTreeFixture(t, builds, "legacy-removed-parent-fixture", expected)
			deleted := send(http.MethodDelete, "/api/v1/comments/"+fixture.Head, nil, "")
			if deleted.Status != 200 && deleted.Status != 204 {
				t.Fatalf("remove parent fixture: %d %s", deleted.Status, deleted.Body)
			}
			answer := send(http.MethodGet, "/api/v1/issues/"+fixture.Issue+"/tree", nil, "")
			read := apitest.TreeJSON(t, answer)
			found := false
			for _, node := range read.Nodes {
				if node.ID == fixture.BlockReply {
					found = true
					if node.Parent == nil || node.Parent.Kind != expected.ParentKind || node.Parent.ID != expected.ParentID || node.RepliesToBlock != nil {
						t.Errorf("nearest visible ancestor: %+v re %+v, want %v and no block", node.Parent, node.RepliesToBlock, expected)
					}
				}
			}
			if !found || bytes.Contains(answer.Body, []byte("comment/"+fixture.Head+"#b1")) {
				t.Error("hidden parent must leave no marker, count, identity or position")
			}
			// Context never imports context: the context set is exactly the fixture's.
			apitest.CheckTreeContexts(t, fixture.Contexts, read)
			// A block the reader may not see between a visible child and a visible grandparent.
			// No route writes a block that only its author may see, so the store row is set here.
			created := send(http.MethodPost, "/api/v1/issues", map[string]any{"project": "RUONE", "title": "A hidden parent", "force": true,
				"spec": ":::::callout{#outer}\nVisible grandparent.\n\n::::callout{#hidden}\nHidden parent.\n\n:::requirement{#child}\nVisible child.\n:::\n::::\n:::::\n"}, "")
			key, document := apitest.TreeCreatedIssue(t, created)
			ref := apitest.TreeRefKey(t, conn, document)
			if _, err := conn.Exec(context.Background(), `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = 'block' and id = $1`, ref+"#hidden"); err != nil {
				t.Fatal(err)
			}
			keepTreeFixture(t, builds, "legacy-hidden-parent-fixture", apitest.TreeExpected{Kind: "block", ID: ref + "#child", ParentKind: "block", ParentID: ref + "#outer"})
			answer = send(http.MethodGet, "/api/v1/issues/"+key+"/tree", nil, "")
			read = apitest.TreeJSON(t, answer)
			if got := treePageIDs([]displaymodel.IssueTreeRead{read}, false); !reflect.DeepEqual(got, []string{"issue:" + key, "block:" + ref + "#outer", "block:" + ref + "#child"}) {
				t.Errorf("hidden block's tree: got %v", got)
			}
			for _, node := range read.Nodes {
				if node.ID == ref+"#child" && (node.Parent == nil || node.Parent.ID != ref+"#outer") {
					t.Errorf("nearest visible ancestor must be the grandparent, not the issue: %+v", node.Parent)
				}
			}
			for _, leaked := range []string{ref + "#hidden", "{#hidden}", "Hidden parent."} {
				if bytes.Contains(answer.Body, []byte(leaked)) {
					t.Errorf("hidden parent leaked %q", leaked)
				}
			}
		})
	})
	t.Run("legacy-views", func(t *testing.T) { nodeReadLegacyViews(t, builds, conn, databaseURL, send) })
	t.Run("legacy-kind", func(t *testing.T) { nodeReadLegacyKinds(t, builds, conn, databaseURL, send) })
	t.Run("query-errors", func(t *testing.T) { nodeReadTreeQueryErrors(t, builds, conn, databaseURL, send) })
	t.Run("legacy-paging", func(t *testing.T) {
		// Wide default-cap pages are byte-first, not a test-only count limit. A person's comment
		// on the spec makes the spec's document a context node, which every block's part_of and
		// in_document tuples name, so each page's bytes count context-bearing tuples.
		send(http.MethodPost, "/api/v1/projects", map[string]any{"key": "WIDE", "name": "Wide tree"}, "")
		var spec strings.Builder
		const blocks = 2600
		want := make([]string, 0, blocks+2)
		for index := range blocks {
			fmt.Fprintf(&spec, ":::requirement{#r%04d}\nRequirement %04d.\n%s\n:::\n\n", index, index, strings.Repeat("w", 300))
		}
		created := send(http.MethodPost, "/api/v1/issues", map[string]any{"project": "WIDE", "title": "Byte-first pages", "spec": spec.String(), "force": true}, "")
		issue, doc := apitest.TreeCreatedIssue(t, created)
		refKey := apitest.TreeRefKey(t, conn, doc)
		want = append(want, "issue:"+issue, "comment:"+treeAnchoredComment(t, send, issue, doc, "Requirement 0000."))
		for index := range blocks {
			want = append(want, fmt.Sprintf("block:%s#r%04d", refKey, index))
		}
		keepTreeFixture(t, builds, "legacy-wide-fixture", want)
		t.Run("wide-cap-first", func(t *testing.T) {
			pages := treeWalkPages(t, send, issue, "", contracts.TreePageMaxNodes)
			if len(pages) < 2 {
				t.Fatal("wide byte cap must cut before the full walk")
			}
			if got := treePageIDs(pages, true); !reflect.DeepEqual(got, want) {
				t.Fatalf("wide node pages are complete and stable: got %d nodes, want %d", len(got), len(want))
			}
			for _, page := range pages {
				if len(page.Nodes) >= contracts.TreePageMaxNodes {
					t.Error("wide page cut by node count instead of bytes")
				}
			}
		})
		// The second head process differs only in the declared test-only node cap.
		builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_TREE_PAGE_NODES": "7"}})
		small := treeBuildSender(t, builds, headBuild, false)
		t.Run("small-limit-node-first", func(t *testing.T) {
			// A separate small owner makes the cap, rather than parsing a wide document, the case.
			a := small(http.MethodPost, "/api/v1/issues", map[string]any{"project": "WIDE", "title": "Node-first pages", "spec": smallTreeSpec(22), "force": true}, "")
			key, document := apitest.TreeCreatedIssue(t, a)
			ref := apitest.TreeRefKey(t, conn, document)
			want := []string{"issue:" + key, "comment:" + treeAnchoredComment(t, small, key, document, "A requirement 0000.")}
			for index := range 22 {
				want = append(want, fmt.Sprintf("block:%s#r%04d", ref, index))
			}
			keepTreeFixture(t, builds, "legacy-small-fixture", want)
			pages := treeWalkPages(t, small, key, "", 7)
			if len(pages) < 2 || len(pages[0].Nodes) != 7 {
				t.Fatal("small-limit page must end at the node cap")
			}
			if got := treePageIDs(pages, true); !reflect.DeepEqual(got, want) {
				t.Fatalf("small node pages are complete and stable: got %v, want %v", got, want)
			}
		})
		t.Run("comment-cursors", func(t *testing.T) {
			created := small(http.MethodPost, "/api/v1/issues", map[string]any{"project": "WIDE", "title": "Comment pages", "spec": ":::requirement{#only}\nThe only requirement.\n:::\n", "force": true}, "")
			key, document := apitest.TreeCreatedIssue(t, created)
			ids, made := apitest.SeedTreeComments(t, small, key, 450)
			// A person's comment through the route, on the spec, written after the seed and so the
			// newest: its document is its parent, a context node, which the requirement's tuples
			// name too.
			anchored := treeAnchoredComment(t, small, key, document, "The only requirement.")
			ordered := append(slices.Clone(ids), anchored)
			keepTreeFixture(t, builds, "legacy-comments-fixture", ordered)
			before := ""
			for window := range 3 {
				pages := treeWalkPages(t, small, key, before, 7)
				var got []string
				for _, page := range pages {
					for _, node := range page.Nodes {
						if node.Kind == "comment" && node.Role == "tree" {
							got = append(got, node.ID)
						}
					}
				}
				slices.Sort(got)
				low, high := max(0, len(ordered)-(window+1)*200), len(ordered)-window*200
				if !reflect.DeepEqual(got, slices.Sorted(slices.Values(ordered[low:high]))) {
					t.Fatalf("newest-200 comment window %d is not complete", window)
				}
				if window > 0 {
					// The next comment page retains its comments' parent, the issue, as
					// context: once, on its first node page.
					held := 0
					for index, page := range pages {
						for _, node := range page.Nodes {
							switch {
							case node.Kind == "issue" && node.ID == key:
								held++
								if node.Role != "context" || index != 0 {
									t.Errorf("next page retains parent context: comment page %d answers the issue as %s on node page %d", window+1, node.Role, index+1)
								}
							case node.Kind == "comment" && (node.Parent == nil || node.Parent.Kind != "issue" || node.Parent.ID != key):
								t.Errorf("next page retains parent context: comment page %d names %+v as the parent of %s", window+1, node.Parent, node.ID)
							}
						}
					}
					if held != 1 {
						t.Errorf("next page retains parent context: comment page %d answers the issue %d times, want once", window+1, held)
					}
				}
				last := pages[len(pages)-1].CommentsBefore
				if low == 0 {
					if last != nil {
						t.Fatal("comment cursor must be null at the end")
					}
					break
				}
				want := apitest.TreePagePosition(made[low], ordered[low])
				if last == nil || *last != want {
					t.Fatalf("comments_before names the oldest returned: got %v, want %s", last, want)
				}
				before = *last
			}
		})
		// The large block remains below the shared 1 MiB stored Markdown bound. Its escaped
		// quotes exceed the JSON request limit, so the document upload route carries it.
		quotes := strings.Repeat("\"", 1_000_100)
		stored := ":::requirement{#before}\nBefore.\n:::\n\n:::callout{#large}\n" + quotes + "\n:::\n\n:::requirement{#after}\nAfter.\n:::\n"
		created = small(http.MethodPost, "/api/v1/issues", map[string]any{"project": "WIDE", "title": "An oversized encoded node", "spec": "", "force": true}, "")
		key, _ := apitest.TreeCreatedIssue(t, created)
		document := apitest.TreeUploadedDocument(t, small, key, "verification.md", stored)
		ref := apitest.TreeRefKey(t, conn, document)
		keepTreeFixture(t, builds, "legacy-large-fixture", []string{"issue:" + key, "block:" + ref + "#before", "block:" + ref + "#large", "block:" + ref + "#after"})
		first := small(http.MethodGet, "/api/v1/issues/"+key+"/tree", nil, "")
		page := apitest.TreeJSON(t, first)
		t.Run("page-before-large-node-ends-at-it", func(t *testing.T) {
			if len(first.Body) > 2_000_000 {
				t.Fatal("byte-cap assertion: page exceeds 2000000 bytes")
			}
			if got := treePageIDs([]displaymodel.IssueTreeRead{page}, true); !reflect.DeepEqual(got, []string{"issue:" + key, "block:" + ref + "#before"}) || page.Cursor == nil {
				t.Fatalf("page before large node must retain every earlier node once: %v", got)
			}
			if node := treeCursorNode(t, *page.Cursor); node != ref+"#large" {
				t.Fatalf("cursor must name large store id: %s", node)
			}
		})
		if page.Cursor == nil {
			t.Fatal("large-node fixture page has no cursor")
		}
		refused := small(http.MethodGet, "/api/v1/issues/"+key+"/tree?"+url.Values{"cursor": {*page.Cursor}}.Encode(), nil, "")
		var failure struct {
			Code   string                    `json:"code"`
			Node   displaymodel.IssueTreeEnd `json:"node"`
			Bytes  int                       `json:"encoded_bytes"`
			Bound  int                       `json:"bound"`
			Cursor *string                   `json:"cursor"`
		}
		if err := json.Unmarshal(refused.Body, &failure); err != nil {
			t.Fatal(err)
		}
		t.Run("large-node-page-is-413", func(t *testing.T) {
			if len(refused.Body) > 2_000_000 {
				t.Fatal("byte-cap assertion: oversized node was allowed through")
			}
			if refused.Status != 413 || failure.Code != "TREE_NODE_TOO_LARGE" || failure.Node.ID != ref+"#large" || failure.Bytes <= 2_000_000 || failure.Bound != 2_000_000 || failure.Cursor == nil {
				t.Fatalf("large node must get 413 with store id, encoded bytes, bound and continuation: %d %s", refused.Status, refused.Body)
			}
		})
		t.Run("refusal-cursor-continues-after-node", func(t *testing.T) {
			if failure.Cursor == nil {
				t.Fatal("413 must carry a continuation cursor")
			}
			if treeCursorNode(t, *failure.Cursor) != ref+"#after" {
				t.Fatal("413 cursor must name the node after the refused node")
			}
			pages := treeWalkPages(t, small, key, "", 7, *failure.Cursor)
			if got := treePageIDs(pages, true); !reflect.DeepEqual(got, []string{"block:" + ref + "#after"}) {
				t.Fatalf("refusal continuation lost or repeated later nodes: %v", got)
			}
		})
		t.Run("document-read-returns-text-whole", func(t *testing.T) {
			var storedMarkdown string
			if err := conn.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1::uuid and number = 1`, document).Scan(&storedMarkdown); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(storedMarkdown, quotes) {
				t.Fatal("fixture did not store all 1000100 quote characters")
			}
			for _, path := range []string{"/api/v1/artifacts/" + document + "/text", "/api/v1/artifacts/" + document + "/versions/1"} {
				a := small(http.MethodGet, path, nil, "")
				if a.Status != 200 {
					t.Fatalf("whole document read: %d %s", a.Status, a.Body)
				}
				var content struct {
					Markdown string `json:"markdown"`
				}
				if err := json.Unmarshal(a.Body, &content); err != nil {
					t.Fatal(err)
				}
				if content.Markdown != storedMarkdown {
					t.Fatalf("document/version text was shortened or changed at %s", path)
				}
			}
		})
		// A third head process holds a page to two nodes, context included. A person's comment on
		// the spec, written before the issue's one ask is answered, is the first node to name both
		// the spec's document, its parent, and the person who decided the ask, its author: with them
		// it holds three nodes, which no page of two holds.
		builds.start(t, headBuild, databaseURL, dispatchOptions{SettleDelay: time.Hour, Env: map[string]string{"DISPATCH_TEST_TREE_PAGE_NODES": "2"}})
		narrow := treeBuildSender(t, builds, headBuild, false)
		created = narrow(http.MethodPost, "/api/v1/issues", map[string]any{"project": "WIDE", "title": "A node past the node bound", "spec": ":::requirement{#r1}\nFirst requirement.\n:::\n", "force": true}, "")
		key, document = apitest.TreeCreatedIssue(t, created)
		ref = apitest.TreeRefKey(t, conn, document)
		over := treeAnchoredComment(t, narrow, key, document, "First requirement.")
		asked := narrow(http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{"question": "Keep the bound?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, "")
		var ask struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(asked.Body, &ask); err != nil || asked.Status != 201 || ask.ID == "" {
			t.Fatalf("fixture ask: %v: %d %s", err, asked.Status, asked.Body)
		}
		if answered := narrow(http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{"selected": []string{"Yes"}, "text": "Keep it.", "expected_edited_at": nil}, ""); answered.Status != 200 {
			t.Fatalf("fixture answer: %d %s", answered.Status, answered.Body)
		}
		keepTreeFixture(t, builds, "legacy-node-bound-fixture", []string{"issue:" + key, "comment:" + over, "ask:" + ask.ID, "block:" + ref + "#r1"})
		bounded := apitest.TreeJSON(t, narrow(http.MethodGet, "/api/v1/issues/"+key+"/tree", nil, ""))
		t.Run("page-before-over-cap-node-ends-at-it", func(t *testing.T) {
			if got := treePageIDs([]displaymodel.IssueTreeRead{bounded}, false); !reflect.DeepEqual(got, []string{"issue:" + key}) || bounded.Cursor == nil {
				t.Fatalf("page before the over-cap node must retain every earlier node once: %v", got)
			}
			if node := treeCursorNode(t, *bounded.Cursor); node != over {
				t.Fatalf("cursor must name the over-cap node's store id %s: %s", over, node)
			}
		})
		if bounded.Cursor == nil {
			t.Fatal("node-bound fixture page has no cursor")
		}
		overCap := narrow(http.MethodGet, "/api/v1/issues/"+key+"/tree?"+url.Values{"cursor": {*bounded.Cursor}}.Encode(), nil, "")
		var capped struct {
			Code   string                    `json:"code"`
			Node   displaymodel.IssueTreeEnd `json:"node"`
			Count  int                       `json:"node_count"`
			Bound  int                       `json:"bound"`
			Cursor *string                   `json:"cursor"`
		}
		if err := json.Unmarshal(overCap.Body, &capped); err != nil {
			t.Fatal(err)
		}
		t.Run("over-cap-node-page-is-413", func(t *testing.T) {
			if overCap.Status != 413 || capped.Code != "TREE_NODE_CONTEXT_TOO_LARGE" || capped.Node != (displaymodel.IssueTreeEnd{Kind: "comment", ID: over}) || capped.Count != 3 || capped.Bound != 2 || capped.Cursor == nil {
				t.Fatalf("over-cap node must get 413 TREE_NODE_CONTEXT_TOO_LARGE with store id, node count, bound and continuation: %d %s", overCap.Status, overCap.Body)
			}
		})
		t.Run("context-refusal-cursor-continues-after-node", func(t *testing.T) {
			if capped.Cursor == nil {
				t.Fatal("413 must carry a continuation cursor")
			}
			if treeCursorNode(t, *capped.Cursor) != ask.ID {
				t.Fatal("413 cursor must name the node after the over-cap node")
			}
			pages := treeWalkPages(t, narrow, key, "", 2, *capped.Cursor)
			if got := treePageIDs(pages, true); !reflect.DeepEqual(got, []string{"ask:" + ask.ID, "block:" + ref + "#r1"}) {
				t.Fatalf("refusal continuation lost or repeated later nodes: %v", got)
			}
			// The first page's remaining counts the refused node and every node the pages after the
			// refusal answer, the context the refused node would have brought among them.
			answered := 1
			for _, later := range pages {
				answered += len(later.Nodes)
			}
			if bounded.Remaining == nil || *bounded.Remaining != answered {
				t.Errorf("exact remaining across the refusal: got %v, want %d", bounded.Remaining, answered)
			}
			contexts := map[string]bool{}
			for _, id := range treePageIDs(pages, false) {
				contexts[id] = true
			}
			if !contexts["artifact:"+ref] || !contexts["person:alice"] {
				t.Errorf("the context the refused node would have brought arrives on a later page: %v", treePageIDs(pages, false))
			}
		})
	})
}

// treeAnchoredComment writes a person's comment through the route, anchored on quote in document,
// and returns its write-receipt id. The tree stands it under its document, a context node.
func treeAnchoredComment(t *testing.T, send apitest.TreeSend, issue, document, quote string) string {
	t.Helper()
	return apitest.TreeComment(t, send, issue, "On "+quote, map[string]any{"anchor": map[string]any{"artifact": document, "quote": quote}})
}

// smallTreeSpec is a spec of count requirements, each with words of its own, so a comment can
// quote one of them.
func smallTreeSpec(count int) string {
	var spec strings.Builder
	for index := range count {
		fmt.Fprintf(&spec, ":::requirement{#r%04d}\nA requirement %04d.\n:::\n\n", index, index)
	}
	return spec.String()
}

func treeCursorNode(t *testing.T, cursor string) string {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		t.Fatal(err)
	}
	var position struct {
		ID string `json:"i"`
	}
	if err := json.Unmarshal(raw, &position); err != nil {
		t.Fatal(err)
	}
	return position.ID
}

func treePageIDs(pages []displaymodel.IssueTreeRead, treeOnly bool) []string {
	var ids []string
	for _, page := range pages {
		for _, node := range page.Nodes {
			if !treeOnly || node.Role == "tree" {
				ids = append(ids, node.Kind+":"+node.ID)
			}
		}
	}
	return ids
}

func treeWalkPages(t *testing.T, send apitest.TreeSend, issue, before string, cap int, resume ...string) []displaymodel.IssueTreeRead {
	t.Helper()
	cursor := ""
	if len(resume) > 0 {
		cursor = resume[0]
	}
	var pages []displaymodel.IssueTreeRead
	seen, cursors := map[string]bool{}, map[string]bool{}
	for {
		q := url.Values{}
		if before != "" {
			q.Set("comments_before", before)
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		answer := send(http.MethodGet, "/api/v1/issues/"+issue+"/tree?"+q.Encode(), nil, "")
		if len(answer.Body) > contracts.TreePageMaxBytes {
			t.Fatal("byte-cap assertion: tree page exceeds 2000000 bytes")
		}
		page := apitest.TreeJSON(t, answer)
		if len(page.Nodes) > cap {
			t.Fatalf("node cap: got %d, bound %d", len(page.Nodes), cap)
		}
		for _, node := range page.Nodes {
			id := node.Kind + ":" + node.ID
			if seen[id] {
				t.Fatalf("node returned twice within one comment window: %s", id)
			}
			seen[id] = true
		}
		for _, tuple := range page.Tuples {
			to := tuple.To.Kind + ":" + tuple.To.ID
			// Far ends that belong to later tree nodes may be named before their tree page. A
			// context node, however, must be present by its first tuple-reference page.
			if tuple.To.Kind == "artifact" || tuple.To.Kind == "person" || tuple.To.Kind == "session" || strings.HasSuffix(tuple.To.Kind, "_block") {
				if !seen[to] {
					t.Errorf("context must be on first tuple-reference page: %s", to)
				}
			}
		}
		if len(pages) > 0 && !reflect.DeepEqual(pages[0].CommentsBefore, page.CommentsBefore) {
			t.Fatal("node pages changed comments_before")
		}
		pages = append(pages, page)
		if page.Cursor == nil {
			if page.Remaining != nil {
				t.Fatal("remaining must be null with final cursor")
			}
			break
		}
		if page.Remaining == nil || *page.Remaining <= 0 || cursors[*page.Cursor] {
			t.Fatal("cursor must advance with positive visible remaining")
		}
		cursors[*page.Cursor] = true
		cursor = *page.Cursor
	}
	remaining := 0
	for index := len(pages) - 1; index >= 0; index-- {
		if pages[index].Cursor != nil && *pages[index].Remaining != remaining {
			t.Fatalf("exact visible remaining: got %d, want %d", *pages[index].Remaining, remaining)
		}
		remaining += len(pages[index].Nodes)
	}
	return pages
}
