package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// commentStates is every comment row as the store holds it, in id order: its body, its thread's
// resolution, its anchor, its suggestion and its delete.
func commentStates(t *testing.T, database *store.Store) string {
	t.Helper()
	var states string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(row(id, body, resolved, resolved_by, resolved_at, anchor, suggestion, deleted_at)::text, E'\n' order by id), '')
		from comments
	`).Scan(&states); err != nil {
		t.Fatalf("read the comments: %v", err)
	}
	return states
}

// suggestionPending reports whether the comment id holds a suggestion nobody accepted or rejected,
// in an open thread, whose anchor is not orphaned.
func suggestionPending(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	var pending bool
	if err := database.Pool.QueryRow(context.Background(), `
		select suggestion is not null and suggestion->>'accepted' is null and not resolved
			and not coalesce((anchor->>'orphaned')::boolean, false)
		from comments where id = $1
	`, id).Scan(&pending); err != nil {
		t.Fatalf("read the suggestion %s: %v", id, err)
	}
	return pending
}

// A /api/v2 comment write that puts new text into a retired document is refused as an edit of that
// document is (retiredDocumentRefusal), and the refusal is one the mounted route declares and its
// operation in the committed /api/v2 document lists. A new anchor on a quote of a retired project
// document, through POST /api/v2/artifacts/{id}/comments, is 409 DOCUMENT_RETIRED naming the
// document. A new anchor through POST /api/v2/issues/{key}/comments is 409 DOCUMENT_RETIRED in
// the issue's retired notes.md, and 409 DECISIONS_ARE_NODES naming the issue's spec in its retired
// decisions.md. A person's accept and reject through PUT /api/v2/comments/{id}/state of a
// suggestion written in each of those two before its retirement, each on a quote of its own,
// answer the same codes. Each refused write leaves its document the versions and the live history
// it held, stores no comment, and leaves every comment as it stood: each suggestion still pending.
func TestAV2CommentWriteIntoARetiredDocumentIsRefusedWithACodeItsRouteDeclares(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "The census counts the corpus into the ledger.\n")
	decisions := seedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key,
		"# Decisions\n\n## Transport\n\nHTTP it is.\n\n## Storage\n\nPostgres it is.\n\n## Queue\n\nNATS it is.\n")
	design := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	suggestion := func(document, quote string) string {
		t.Helper()
		comment := createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Say it otherwise.", "anchor": map[string]any{"artifact": document, "quote": quote},
			"suggestion": map[string]string{"replace_with": "something else"},
		}, "alice")
		if comment.Anchor == nil || comment.Anchor.ArtifactID != document || comment.Suggestion == nil || !suggestionPending(t, database, comment.ID) {
			t.Fatalf("the suggestion on %q was created as %#v, want it anchored in %s and pending", quote, comment, document)
		}
		return comment.ID
	}
	notesAccepted, notesRejected := suggestion(notes.ID, "census"), suggestion(notes.ID, "corpus")
	decisionsAccepted, decisionsRejected := suggestion(decisions, "HTTP it is"), suggestion(decisions, "Postgres it is")
	for _, document := range []string{notes.ID, decisions, design.ID} {
		retireTestDocument(t, database, document)
	}

	mounted := map[string]apiRoute{}
	for _, route := range servedAt(apiV2, (&server{}).routes()) {
		mounted[route.Method+" "+route.Pattern] = route
	}
	var published openAPIDocumentForTest
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &published); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	spec := "dispatch://" + issue.Key + "/spec"
	artifactComments, issueComments := "/api/v2/artifacts/{id}/comments", "/api/v2/issues/{key}/comments"
	state := "/api/v2/comments/{id}/state"
	accept, reject := map[string]any{"state": "accepted"}, map[string]any{"state": "rejected"}
	for _, refusal := range []struct {
		what, method, route, path string
		body                      map[string]any
		document                  string
		// suggestion is the comment a state write moves, which is pending when it is sent.
		suggestion string
		code       apicode.Code
		names      string
	}{
		{
			what: "a new anchor on a quote of the retired project document", method: http.MethodPost,
			route: artifactComments, path: "/api/v2/artifacts/" + design.ID + "/comments",
			body:     map[string]any{"body": "Which design?", "anchor": map[string]any{"artifact": design.ID, "quote": "notes"}},
			document: design.ID, code: apicode.DocumentRetired, names: design.ID,
		},
		{
			what: "a new anchor on a quote of the retired notes.md", method: http.MethodPost,
			route: issueComments, path: "/api/v2/issues/" + issue.Key + "/comments",
			body:     map[string]any{"body": "Which ledger?", "anchor": map[string]any{"artifact": notes.ID, "quote": "ledger"}},
			document: notes.ID, code: apicode.DocumentRetired, names: notes.ID,
		},
		{
			what: "a new anchor on a quote of the retired decisions.md", method: http.MethodPost,
			route: issueComments, path: "/api/v2/issues/" + issue.Key + "/comments",
			body:     map[string]any{"body": "Why NATS?", "anchor": map[string]any{"artifact": decisions, "quote": "NATS it is"}},
			document: decisions, code: apicode.DecisionsAreNodes, names: spec,
		},
		{
			what: "the accept of a suggestion in the retired notes.md", method: http.MethodPut,
			route: state, path: "/api/v2/comments/" + notesAccepted + "/state", body: accept,
			document: notes.ID, suggestion: notesAccepted, code: apicode.DocumentRetired, names: notes.ID,
		},
		{
			what: "the reject of a suggestion in the retired notes.md", method: http.MethodPut,
			route: state, path: "/api/v2/comments/" + notesRejected + "/state", body: reject,
			document: notes.ID, suggestion: notesRejected, code: apicode.DocumentRetired, names: notes.ID,
		},
		{
			what: "the accept of a suggestion in the retired decisions.md", method: http.MethodPut,
			route: state, path: "/api/v2/comments/" + decisionsAccepted + "/state", body: accept,
			document: decisions, suggestion: decisionsAccepted, code: apicode.DecisionsAreNodes, names: spec,
		},
		{
			what: "the reject of a suggestion in the retired decisions.md", method: http.MethodPut,
			route: state, path: "/api/v2/comments/" + decisionsRejected + "/state", body: reject,
			document: decisions, suggestion: decisionsRejected, code: apicode.DecisionsAreNodes, names: spec,
		},
	} {
		t.Run(refusal.what, func(t *testing.T) {
			name := refusal.method + " " + refusal.route
			route, served := mounted[name]
			if !served {
				t.Fatalf("%s is no route /api/v2 mounts", name)
			}
			if refusal.suggestion != "" && !suggestionPending(t, database, refusal.suggestion) {
				t.Fatalf("the suggestion %s is no longer pending before %s", refusal.suggestion, refusal.what)
			}
			written, comments := readDocumentWrites(t, database, refusal.document), commentStates(t, database)

			response := dispatchRequest(t, handler, refusal.method, refusal.path, refusal.body, "alice")
			body, code := response.Body.String(), responseCode(t, response)
			if response.Code != refusal.code.Status() || code != refusal.code.Name() || !strings.Contains(body, refusal.names) {
				t.Errorf("%s %s: status=%d body=%s, want %d %s naming %s",
					refusal.method, refusal.path, response.Code, body, refusal.code.Status(), refusal.code.Name(), refusal.names)
			}
			if !slices.ContainsFunc(route.Refusals, func(declared apicode.Refusal) bool {
				return declared.Code.Name() == code && declared.Code.Status() == response.Code
			}) {
				t.Errorf("%s answered %d %s, which its row does not declare", name, response.Code, code)
			}
			if listed := published.Paths[refusal.route][strings.ToLower(refusal.method)].RefusalCodes[code]; listed != float64(response.Code) {
				t.Errorf("%s answered %d %s, which its operation's x-refusal-codes in the committed /api/v2 document lists at %v",
					name, response.Code, code, listed)
			}
			unwritten(t, database, refusal.document, refusal.what, written)
			if after := commentStates(t, database); after != comments {
				t.Errorf("%s left the comments\n%s\nwant them as they stood:\n%s", refusal.what, after, comments)
			}
		})
	}
}
