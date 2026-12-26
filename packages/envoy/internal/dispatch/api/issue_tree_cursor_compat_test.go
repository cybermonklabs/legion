package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func precursorCursorFields(t *testing.T, token string) map[string]any {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func precursorCursorToken(t *testing.T, fields map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func requirePrecursorCursorShape(t *testing.T, token *string) map[string]any {
	t.Helper()
	if token == nil {
		t.Fatal("the page has no continuation cursor")
	}
	fields := precursorCursorFields(t, *token)
	for _, name := range []string{"BranchDigest", "SourceArtifact"} {
		if value, present := fields[name]; present {
			t.Errorf("reader-only encoder minted %s=%v", name, value)
		}
	}
	for _, name := range []string{"Issue", "Branch", "Kind", "Reader", "Source", "Before"} {
		if _, ok := fields[name].(string); !ok {
			t.Errorf("preceding cursor field %s is missing or not a string: %v", name, fields[name])
		}
	}
	return fields
}

func TestTreePrecursorReadsCompactRootCheckpoint(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name   string
		legacy bool
	}{
		{name: "current-bound"},
		{name: "legacy-5000-character-slug", legacy: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			createTestProject(t, handler, "TRPR")
			issue := createAtCutIssue(t, handler, "TRPR", "Reader-only root checkpoints", nil)
			name := strings.Repeat("d", maxNewArtifactKeyBytes-len(issue+"/-md")) + ".md"
			if fixture.legacy {
				name = strings.Repeat("d", 5000) + ".md"
				seedExec(t, database, "store a legacy long checkpoint document", `
					insert into artifacts (issue_key,project_key,slug,name,kind,created_by)
					values ($1,'TRPR',$2,$3,'doc','{"kind":"user","id":"alice"}')`,
					issue, strings.Repeat("d", 5000)+"-md", name)
			}
			checkpoint := createIssueDocument(t, handler, issue, name, "The checkpoint document.\n")
			checkpointRef := qmArtifactRefKey(t, database, checkpoint.ID)
			if !fixture.legacy && len(checkpointRef) != maxNewArtifactKeyBytes {
				t.Fatalf("current reference has %d bytes, want %d", len(checkpointRef), maxNewArtifactKeyBytes)
			}
			tail := createIssueDocument(t, handler, issue, "z-tail.md", "The remaining document.\n")
			tailRef := qmArtifactRefKey(t, database, tail.ID)
			seedExec(t, database, "tie document timestamps at the compact checkpoint", `
				update artifacts set created_at='2026-01-02'::timestamptz
				where id=any(array[$1::uuid,$2::uuid])`, checkpoint.ID, tail.ID)
			var before []string
			for n := 1; n <= 49; n++ {
				before = append(before, fmt.Sprintf("before-%02d", n))
			}
			seedExec(t, database, "place 49 ordinary documents before the checkpoint", `
				insert into artifacts (issue_key,project_key,slug,name,kind,created_by,created_at)
				select $1,'TRPR',slug,slug,'doc','{"kind":"user","id":"alice"}','2026-01-01'::timestamptz
				from unnest($2::text[]) slug`, issue, before)
			seedExec(t, database, "populate tied root comment windows", `
				insert into comments (id,issue_key,author,body,created_at)
				select ('00000000-0000-4000-8000-'||lpad(n::text,12,'0'))::uuid,
					$1,'{"kind":"user","id":"alice"}','Comment '||n,'2025-01-01'::timestamptz
				from generate_series(1,255) n`, issue)
			other := createAtCutIssue(t, handler, "TRPR", "Another checkpoint owner", nil)
			foreign := emptyDocument(t, handler, other, "foreign.md")
			root := "/api/v2/issues/" + issue + "/tree"
			commentID := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
			window := func(first, last int, older bool) map[string]any {
				position := func(n int) map[string]any {
					return map[string]any{"MadeAt": "2025-01-01T00:00:00Z", "ID": commentID(n)}
				}
				return map[string]any{"Oldest": position(first), "Newest": position(last), "HasOlder": older}
			}
			for _, trees := range []bool{false, true} {
				t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
					first := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root, trees))
					old := requirePrecursorCursorShape(t, first.Cursor)
					cutoff := "2025-01-01T00:00:00.000000Z," + commentID(56)
					if first.CommentsBefore == nil || *first.CommentsBefore != cutoff {
						t.Fatalf("root comment cutoff=%v, want %s", first.CommentsBefore, cutoff)
					}
					compact := map[string]any{
						"Issue": issue, "Branch": issue, "Kind": "", "Reader": old["Reader"],
						"Source": "", "Before": "", "SourceArtifact": checkpoint.ID, "Window": window(56, 255, true),
					}
					token := precursorCursorToken(t, compact)
					if len(token) > 4096 {
						t.Fatalf("independent compact root token has %d bytes, want at most 4096", len(token))
					}
					t.Run("source-artifact-progress", func(t *testing.T) {
						params := url.Values{"cursor": {token}}
						answer := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root+"?"+params.Encode(), trees))
						if len(answer.Nodes) != 1 || answer.Nodes[0].ID != tailRef || answer.Nodes[0].Kind != "artifact" ||
							answer.Nodes[0].Parent == nil || answer.Nodes[0].Parent.ID != issue || answer.Cursor != nil || answer.Remaining != nil {
							var ids []string
							for _, node := range answer.Nodes {
								ids = append(ids, node.ID)
							}
							t.Fatalf("compact root checkpoint replayed or skipped children: got IDs=%v cursor=%v remaining=%v, want only %s", ids, answer.Cursor, answer.Remaining, tailRef)
						}
						if answer.CommentsBefore == nil || *answer.CommentsBefore != cutoff {
							t.Fatalf("compact checkpoint changed its comment window cutoff: %v", answer.CommentsBefore)
						}
					})
					t.Run("emitted-document-checkpoint", func(t *testing.T) {
						var windowSource string
						if err := database.Pool.QueryRow(t.Context(), `select created_at::text from comments where issue_key=$1 limit 1`, issue).Scan(&windowSource); err != nil {
							t.Fatal(err)
						}
						afterComments := maps.Clone(compact)
						delete(afterComments, "SourceArtifact")
						afterComments["Source"] = "1" + windowSource + "/" + commentID(255)
						params := url.Values{"cursor": {precursorCursorToken(t, afterComments)}}
						page := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root+"?"+params.Encode(), trees))
						var got []string
						var want []string
						for _, slug := range before {
							want = append(want, issue+"/"+slug)
						}
						want = append(want, checkpointRef)
						for _, node := range page.Nodes {
							if node.Kind != "artifact" || node.Parent == nil || node.Parent.ID != issue {
								t.Fatalf("document checkpoint page returned another child: %+v", node)
							}
							got = append(got, node.ID)
						}
						if !slices.Equal(got, want) || page.Remaining == nil || *page.Remaining != 1 {
							t.Fatalf("document checkpoint page IDs=%v remaining=%v, want 49 documents, the checkpoint and one remaining", got, page.Remaining)
						}
						emitted := requirePrecursorCursorShape(t, page.Cursor)
						var stamp string
						if err := database.Pool.QueryRow(t.Context(), `select created_at::text from artifacts where id=$1::uuid`, checkpoint.ID).Scan(&stamp); err != nil {
							t.Fatal(err)
						}
						if emitted["Branch"] != issue || emitted["Source"] != "3"+stamp+"/"+checkpointRef {
							t.Fatalf("emitted checkpoint branch=%v source=%v, want the preceding document order", emitted["Branch"], emitted["Source"])
						}
						params.Set("cursor", token)
						last := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root+"?"+params.Encode(), trees))
						if len(last.Nodes) != 1 || last.Nodes[0].ID != tailRef || last.Cursor != nil || last.Remaining != nil {
							t.Fatalf("compact form of the emitted checkpoint returned %+v, want only %s", last, tailRef)
						}
					})
					t.Run("preceding-cursors-and-comment-windows", func(t *testing.T) {
						var got []string
						page := first
						ended := false
						for range 7 {
							for _, node := range page.Nodes {
								if node.Parent == nil || node.Parent.ID != issue {
									continue
								}
								if node.Kind != "comment" && node.Kind != "artifact" {
									t.Fatalf("root continuation returned another child: %+v", node)
								}
								got = append(got, node.ID)
							}
							if page.Cursor == nil {
								ended = true
								break
							}
							fields := requirePrecursorCursorShape(t, page.Cursor)
							next := *page.Cursor
							if len(next) > 4096 {
								var stamp string
								if err := database.Pool.QueryRow(t.Context(), `select created_at::text from artifacts where id=$1::uuid`, checkpoint.ID).Scan(&stamp); err != nil {
									t.Fatal(err)
								}
								if fields["Branch"] != issue || fields["Source"] != "3"+stamp+"/"+checkpointRef {
									t.Fatalf("oversized preceding checkpoint branch=%v source=%v, want the long document checkpoint", fields["Branch"], fields["Source"])
								}
								fields["Source"], fields["SourceArtifact"] = "", checkpoint.ID
								next = precursorCursorToken(t, fields)
								if len(next) > 4096 {
									t.Fatalf("compact equivalent has %d bytes, want at most 4096", len(next))
								}
							}
							params := url.Values{"cursor": {next}}
							page = decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root+"?"+params.Encode(), trees))
						}
						var want []string
						for n := 56; n <= 255; n++ {
							want = append(want, commentID(n))
						}
						for _, slug := range before {
							want = append(want, issue+"/"+slug)
						}
						want = append(want, checkpointRef, tailRef)
						if !ended || !slices.Equal(got, want) {
							t.Fatalf("root cursors ended=%t IDs=%v, want every current-window comment and document once: %v", ended, got, want)
						}
						params := url.Values{"comments_before": {cutoff}}
						older := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root+"?"+params.Encode(), trees))
						olderFields := requirePrecursorCursorShape(t, older.Cursor)
						olderFields["Branch"] = ""
						digest := sha256.Sum256([]byte(issue))
						olderFields["BranchDigest"] = hex.EncodeToString(digest[:])
						olderFields["Window"] = window(1, 55, false)
						params.Set("cursor", precursorCursorToken(t, olderFields))
						last := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root+"?"+params.Encode(), trees))
						got = nil
						for _, page := range []displaymodel.IssueTreeRead{older, last} {
							for _, node := range page.Nodes {
								if node.Kind != "comment" || node.Parent == nil || node.Parent.ID != issue {
									t.Fatalf("older comment window returned another child: %+v", node)
								}
								got = append(got, node.ID)
							}
						}
						want = nil
						for n := 1; n <= 55; n++ {
							want = append(want, commentID(n))
						}
						if last.Cursor != nil || last.Remaining != nil || older.CommentsBefore != nil || last.CommentsBefore != nil || !slices.Equal(got, want) {
							t.Fatalf("compact branch checkpoint changed older comment membership: IDs=%v cursor=%v remaining=%v, want %v", got, last.Cursor, last.Remaining, want)
						}
					})
					t.Run("bindings-and-bound", func(t *testing.T) {
						for _, bad := range []struct {
							name, field string
							value       any
						}{
							{name: "foreign-artifact", field: "SourceArtifact", value: foreign.ID},
							{name: "missing-artifact", field: "SourceArtifact", value: "ffffffff-ffff-4fff-8fff-ffffffffffff"},
							{name: "malformed-artifact", field: "SourceArtifact", value: "not-a-uuid"},
							{name: "two-source-forms", field: "Source", value: "1already-read"},
							{name: "reader", field: "Reader", value: "another-reader"},
							{name: "issue", field: "Issue", value: other},
							{name: "kind", field: "Kind", value: "issue"},
							{name: "view", field: "View", value: "plan"},
							{name: "before", field: "Before", value: cutoff},
							{name: "window", field: "Window", value: window(255, 56, true)},
						} {
							t.Run(bad.name, func(t *testing.T) {
								fields := maps.Clone(compact)
								fields[bad.field] = bad.value
								params := url.Values{"cursor": {precursorCursorToken(t, fields)}}
								response := httptest.NewRecorder()
								request := newDispatchRequest(t, http.MethodGet, root+"?"+params.Encode(), nil, "alice")
								if trees {
									request.Header.Set("Dispatch-Trees", "1")
								}
								handler.ServeHTTP(response, request)
								code, _ := refusalOf(t, response)
								if response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
									t.Fatalf("%s token returned %d %s, want 400 INVALID_QUERY", bad.name, response.Code, response.Body.String())
								}
							})
						}
						params := url.Values{"cursor": {strings.Repeat("A", 4097)}}
						response := dispatchRequest(t, handler, http.MethodGet, root+"?"+params.Encode(), nil, "alice")
						code, _ := refusalOf(t, response)
						if response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
							t.Fatalf("4097-byte token returned %d %s, want 400 INVALID_QUERY", response.Code, response.Body.String())
						}
					})
				})
			}
		})
	}
}

func TestTreePrecursorReadsCompactDocumentBranch(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name   string
		legacy bool
	}{
		{name: "current-bound"},
		{name: "legacy-5000-character-slug", legacy: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			createTestProject(t, handler, "TRPD")
			issue := createAtCutIssue(t, handler, "TRPD", "Reader-only document checkpoints", nil)
			name := strings.Repeat("d", maxNewArtifactKeyBytes-len(issue+"/-md")) + ".md"
			if fixture.legacy {
				name = strings.Repeat("d", 5000) + ".md"
				seedExec(t, database, "store a legacy long branch document", `
					insert into artifacts (issue_key,project_key,slug,name,kind,created_by)
					values ($1,'TRPD',$2,$3,'doc','{"kind":"user","id":"alice"}')`,
					issue, strings.Repeat("d", 5000)+"-md", name)
			}
			document := createIssueDocument(t, handler, issue, name, "The document branch.\n")
			ref := qmArtifactRefKey(t, database, document.ID)
			other := emptyDocument(t, handler, issue, "another.md")
			otherRef := qmArtifactRefKey(t, database, other.ID)
			var want []string
			for range 51 {
				created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/lenses", map[string]any{
					"on": "dispatch://" + issue + "/artifact/" + document.Slug, "kind": "trade-off",
				}, "alice")
				requireTaken(t, "invoke a lens on the long document", created, http.StatusCreated)
				want = append(want, decodeBody[lensInvoked](t, created).ID)
			}
			slices.Sort(want)
			seedExec(t, database, "tie document child timestamps", `
				update graph_nodes set made_at='2026-01-03'::timestamptz
				where kind='lens' and id=any($1::text[])`, want)
			root := "/api/v2/issues/" + issue + "/tree"
			for _, trees := range []bool{false, true} {
				t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
					params := url.Values{"branch": {ref}}
					first := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root+"?"+params.Encode(), trees))
					fields := requirePrecursorCursorShape(t, first.Cursor)
					if fields["Branch"] != ref || first.Remaining == nil || *first.Remaining != 1 {
						t.Fatalf("document checkpoint branch=%v remaining=%v, want its complete reference and one remaining lens", fields["Branch"], first.Remaining)
					}
					var got []string
					for _, node := range first.Nodes {
						if node.Kind != "lens" || node.Parent == nil || node.Parent.ID != ref {
							t.Fatalf("document branch returned another child: %+v", node)
						}
						got = append(got, node.ID)
					}
					if !slices.Equal(got, want[:50]) {
						t.Fatalf("tied document children=%v, want first 50 IDs in order: %v", got, want[:50])
					}
					compact := maps.Clone(fields)
					compact["Branch"] = ""
					digest := sha256.Sum256([]byte(ref))
					compact["BranchDigest"] = hex.EncodeToString(digest[:])
					token := precursorCursorToken(t, compact)
					if len(token) > 4096 {
						t.Fatalf("independent compact document token has %d bytes, want at most 4096", len(token))
					}
					t.Run("branch-digest-progress", func(t *testing.T) {
						params := url.Values{"branch": {ref}, "cursor": {token}}
						last := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root+"?"+params.Encode(), trees))
						if len(last.Nodes) != 1 || last.Nodes[0].ID != want[50] || last.Nodes[0].Kind != "lens" ||
							last.Nodes[0].Parent == nil || last.Nodes[0].Parent.ID != ref || last.Cursor != nil || last.Remaining != nil {
							t.Fatalf("compact document checkpoint did not return its last lens exactly once: %+v", last)
						}
						all := append(slices.Clone(got), last.Nodes[0].ID)
						if !slices.Equal(all, want) {
							t.Fatalf("document continuation IDs=%v, want %v", all, want)
						}
					})
					t.Run("bindings", func(t *testing.T) {
						for _, bad := range []struct {
							name, branch, login string
							field               string
							value               any
						}{
							{name: "another-branch", branch: otherRef, login: "alice"},
							{name: "another-reader", branch: ref, login: "bob"},
							{name: "two-branch-forms", branch: ref, login: "alice", field: "Branch", value: ref},
							{name: "wrong-digest", branch: ref, login: "alice", field: "BranchDigest", value: strings.Repeat("0", 64)},
							{name: "source-artifact-on-document", branch: ref, login: "alice", field: "SourceArtifact", value: document.ID},
						} {
							t.Run(bad.name, func(t *testing.T) {
								fields := maps.Clone(compact)
								if bad.field != "" {
									fields[bad.field] = bad.value
								}
								params := url.Values{"branch": {bad.branch}, "cursor": {precursorCursorToken(t, fields)}}
								request := newDispatchRequest(t, http.MethodGet, root+"?"+params.Encode(), nil, bad.login)
								if trees {
									request.Header.Set("Dispatch-Trees", "1")
								}
								response := httptest.NewRecorder()
								handler.ServeHTTP(response, request)
								code, _ := refusalOf(t, response)
								if response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
									t.Fatalf("%s token returned %d %s, want 400 INVALID_QUERY", bad.name, response.Code, response.Body.String())
								}
							})
						}
					})
				})
			}
		})
	}
}

func TestTreePrecursorKeepsShortCursorOrder(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "TRPS")
	issue := createAtCutIssue(t, handler, "TRPS", "Preceding document cursor order", nil)
	seedExec(t, database, "store same-time documents in reverse UUID order", `
		insert into artifacts (id,issue_key,project_key,slug,name,kind,created_by,created_at)
		select ('00000000-0000-4000-8000-'||lpad((51-n)::text,12,'0'))::uuid,
			$1,'TRPS','equal-'||lpad(n::text,2,'0'),'Equal '||n,'doc',
			'{"kind":"user","id":"alice"}','2026-01-01'::timestamptz
		from generate_series(0,50) n`, issue)
	var want []string
	for n := range 51 {
		want = append(want, issue+"/equal-"+fmt.Sprintf("%02d", n))
	}
	root := "/api/v2/issues/" + issue + "/tree"
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
			first := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root, trees))
			var got []string
			for _, node := range first.Nodes {
				if node.Parent != nil && node.Parent.ID == issue {
					got = append(got, node.ID)
				}
			}
			if !slices.Equal(got, want[:50]) || first.Remaining == nil || *first.Remaining != 1 {
				t.Fatalf("same-time root IDs=%v remaining=%v, want first 50 reference keys and one remaining", got, first.Remaining)
			}
			fields := requirePrecursorCursorShape(t, first.Cursor)
			var stamp string
			if err := database.Pool.QueryRow(t.Context(), `select created_at::text from artifacts where issue_key=$1 and slug='equal-49'`, issue).Scan(&stamp); err != nil {
				t.Fatal(err)
			}
			if fields["Branch"] != issue || fields["Source"] != "3"+stamp+"/"+want[49] {
				t.Fatalf("short cursor branch=%v source=%v, want preceding reference-key order", fields["Branch"], fields["Source"])
			}
			for _, token := range []string{*first.Cursor, precursorCursorToken(t, fields)} {
				params := url.Values{"cursor": {token}}
				last := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root+"?"+params.Encode(), trees))
				if len(last.Nodes) != 1 || last.Nodes[0].ID != want[50] || last.Cursor != nil || last.Remaining != nil {
					t.Fatalf("preceding short cursor returned %+v, want only %s", last, want[50])
				}
			}
		})
	}
}

func TestTreePrecursorKeepsOrdinaryDocumentsAndSpecialRoles(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "TRPM")
	issue := createAtCutIssue(t, handler, "TRPM", "Ordinary document membership", map[string]any{
		"spec": ":::requirement{#primary}\nThe primary requirement.\n:::\n",
	})
	verification := createIssueDocument(t, handler, issue, "verification.md", ":::check{#verify}\nVerify the release.\n:::\n")
	plan := createIssueDocument(t, handler, issue, "plan.md", ":::plan_task{#implement}\nImplement the release.\n:::\n")
	ordinary := createIssueDocument(t, handler, issue, "notes.md", "Ordinary notes.\n")
	var ordinaryRole *string
	if err := database.Pool.QueryRow(t.Context(), `select role from artifacts where id=$1::uuid`, ordinary.ID).Scan(&ordinaryRole); err != nil {
		t.Fatal(err)
	}
	if ordinaryRole != nil {
		t.Fatalf("ordinary fixture role=%q, want NULL", *ordinaryRole)
	}
	ref := qmArtifactRefKey(t, database, ordinary.ID)
	root := "/api/v2/issues/" + issue + "/tree"
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
			answer := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root, trees))
			if answer.Documents == nil || answer.Documents.Spec == nil ||
				answer.Documents.Verification == nil || *answer.Documents.Verification != verification.ID ||
				answer.Documents.Plan == nil || *answer.Documents.Plan != plan.ID {
				t.Fatalf("special-role document classification changed: %+v", answer.Documents)
			}
			var ordinaryIDs, rootIDs []string
			roots := 0
			for _, document := range answer.DocumentNodes {
				ordinaryIDs = append(ordinaryIDs, document.ArtifactID)
			}
			for _, node := range answer.Nodes {
				if node.Kind == "issue" && node.ID == issue {
					roots++
					if node.ChildCount != 4 {
						t.Errorf("root child count=%d, want the three role blocks and ordinary document", node.ChildCount)
					}
				}
				if node.Parent == nil || node.Parent.ID != issue {
					continue
				}
				if node.Kind == "artifact" {
					rootIDs = append(rootIDs, node.ID)
				}
			}
			if roots != 1 {
				t.Fatalf("root node appeared %d times, want exactly once", roots)
			}
			if !slices.Equal(ordinaryIDs, []string{ordinary.ID}) || !slices.Equal(rootIDs, []string{ref}) {
				t.Fatalf("ordinary NULL-role membership: listed IDs=%v root artifact IDs=%v, want %s and %s only", ordinaryIDs, rootIDs, ordinary.ID, ref)
			}
			if answer.Cursor != nil || answer.Remaining != nil {
				t.Fatalf("four root children unexpectedly continue: cursor=%v remaining=%v", answer.Cursor, answer.Remaining)
			}
		})
	}
}
