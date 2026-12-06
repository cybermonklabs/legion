package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// askStates is every ask row as the store holds it, in id order: its question, its options, its
// anchor, its state and its answer.
func askStates(t *testing.T, database *store.Store) string {
	t.Helper()
	var states string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(row(id, question, options, anchor, state, answer)::text, E'\n' order by id), '')
		from asks
	`).Scan(&states); err != nil {
		t.Fatalf("read the asks: %v", err)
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

// A /api/v2 comment or ask write that puts new text into a retired document is refused as an edit
// of that document is (retiredDocumentRefusal), and the refusal is one the mounted route declares.
// A new anchor, on a quote the document holds or on a mark_id it holds, is refused through POST
// /api/v2/artifacts/{id}/comments and /api/v2/artifacts/{id}/asks as 409 DOCUMENT_RETIRED naming
// the retired project document, and through POST /api/v2/issues/{key}/comments and
// /api/v2/issues/{key}/asks as 409 DOCUMENT_RETIRED in the issue's retired notes.md and 409
// DECISIONS_ARE_NODES naming the issue's spec in its retired decisions.md. Each mark_id is held:
// the mark a comment or an ask, of the kind the route verifies, wrote through the same route on a
// quote of that document before its retirement. A person's accept and reject through PUT
// /api/v2/comments/{id}/state of a suggestion written in notes.md and in decisions.md before their
// retirement, each on a quote of its own, answer the same codes. Each refused write leaves its
// document the versions and the live history it held, stores no comment and no ask, and leaves
// every comment and every ask as it stood: each suggestion still pending.
func TestAV2CommentOrAskWriteIntoARetiredDocumentIsRefusedWithACodeItsRouteDeclares(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "The census counts the corpus into the ledger.\n")
	decisions := seedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key,
		"# Decisions\n\n## Transport\n\nHTTP it is.\n\n## Storage\n\nPostgres it is.\n\n## Queue\n\nNATS it is.\n")
	design := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n\nThe queue drains first.\n")
	issueComments, issueAsks := "/api/v2/issues/"+issue.Key+"/comments", "/api/v2/issues/"+issue.Key+"/asks"
	designComments, designAsks := "/api/v2/artifacts/"+design.ID+"/comments", "/api/v2/artifacts/"+design.ID+"/asks"
	onQuote := func(document, quote string) map[string]any {
		return map[string]any{"artifact": document, "quote": quote}
	}
	onMark := func(document, mark string) map[string]any {
		return map[string]any{"artifact": document, "mark_id": mark}
	}

	suggestion := func(document, quote string) string {
		t.Helper()
		comment := createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Say it otherwise.", "anchor": onQuote(document, quote),
			"suggestion": map[string]string{"replace_with": "something else"},
		}, "alice")
		if comment.Anchor == nil || comment.Anchor.ArtifactID != document || comment.Suggestion == nil || !suggestionPending(t, database, comment.ID) {
			t.Fatalf("the suggestion on %q was created as %#v, want it anchored in %s and pending", quote, comment, document)
		}
		return comment.ID
	}
	// held writes input, a comment or an ask, through path on a quote of document, and answers the id
	// of the mark it wrote there: its own, of the kind path's anchor verifies.
	held := func(path, document, quote string, input map[string]any) string {
		t.Helper()
		input["anchor"] = onQuote(document, quote)
		response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s on %q: status=%d body=%s, want 201", path, quote, response.Code, response.Body.String())
		}
		row := decodeBody[struct {
			ID     string        `json:"id"`
			Anchor *model.Anchor `json:"anchor"`
		}](t, response)
		if row.Anchor == nil || row.Anchor.ArtifactID != document || row.Anchor.MarkID != row.ID {
			t.Fatalf("POST %s on %q answered %s, want it anchored in %s under a mark of its own id", path, quote, response.Body.String(), document)
		}
		return row.ID
	}
	notesAccepted, notesRejected := suggestion(notes.ID, "census"), suggestion(notes.ID, "corpus")
	decisionsAccepted, decisionsRejected := suggestion(decisions, "HTTP it is"), suggestion(decisions, "Postgres it is")
	notesComment := held(issueComments, notes.ID, "counts", map[string]any{"body": "Counts how?"})
	decisionsComment := held(issueComments, decisions, "Storage", map[string]any{"body": "Why Postgres?"})
	designComment := held(designComments, design.ID, "queue", map[string]any{"body": "Which queue?"})
	notesAsk := held(issueAsks, notes.ID, "into", map[string]any{"question": "Into which ledger?"})
	decisionsAsk := held(issueAsks, decisions, "Queue", map[string]any{"question": "Which queue?"})
	designAsk := held(designAsks, design.ID, "drains", map[string]any{"question": "Drains when?"})
	for _, document := range []string{notes.ID, decisions, design.ID} {
		retireTestDocument(t, database, document)
	}

	mounted := map[string]apiRoute{}
	for _, route := range servedAt(apiV2, (&server{}).routes()) {
		mounted[route.Method+" "+route.Pattern] = route
	}
	spec := "dispatch://" + issue.Key + "/spec"
	artifactCommentsRoute, issueCommentsRoute := "/api/v2/artifacts/{id}/comments", "/api/v2/issues/{key}/comments"
	artifactAsksRoute, issueAsksRoute := "/api/v2/artifacts/{id}/asks", "/api/v2/issues/{key}/asks"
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
			what: "a comment on a quote of the retired project document", method: http.MethodPost,
			route: artifactCommentsRoute, path: designComments,
			body:     map[string]any{"body": "Which design?", "anchor": onQuote(design.ID, "notes")},
			document: design.ID, code: apicode.DocumentRetired, names: design.ID,
		},
		{
			what: "a comment on a mark the retired project document holds", method: http.MethodPost,
			route: artifactCommentsRoute, path: designComments,
			body:     map[string]any{"body": "Which queue again?", "anchor": onMark(design.ID, designComment)},
			document: design.ID, code: apicode.DocumentRetired, names: design.ID,
		},
		{
			what: "a comment on a quote of the retired notes.md", method: http.MethodPost,
			route: issueCommentsRoute, path: issueComments,
			body:     map[string]any{"body": "Which ledger?", "anchor": onQuote(notes.ID, "ledger")},
			document: notes.ID, code: apicode.DocumentRetired, names: notes.ID,
		},
		{
			what: "a comment on a mark the retired notes.md holds", method: http.MethodPost,
			route: issueCommentsRoute, path: issueComments,
			body:     map[string]any{"body": "Counts how again?", "anchor": onMark(notes.ID, notesComment)},
			document: notes.ID, code: apicode.DocumentRetired, names: notes.ID,
		},
		{
			what: "a comment on a quote of the retired decisions.md", method: http.MethodPost,
			route: issueCommentsRoute, path: issueComments,
			body:     map[string]any{"body": "Why NATS?", "anchor": onQuote(decisions, "NATS it is")},
			document: decisions, code: apicode.DecisionsAreNodes, names: spec,
		},
		{
			what: "a comment on a mark the retired decisions.md holds", method: http.MethodPost,
			route: issueCommentsRoute, path: issueComments,
			body:     map[string]any{"body": "Why Postgres again?", "anchor": onMark(decisions, decisionsComment)},
			document: decisions, code: apicode.DecisionsAreNodes, names: spec,
		},
		{
			what: "an ask on a quote of the retired project document", method: http.MethodPost,
			route: artifactAsksRoute, path: designAsks,
			body:     map[string]any{"question": "Which design?", "anchor": onQuote(design.ID, "Design")},
			document: design.ID, code: apicode.DocumentRetired, names: design.ID,
		},
		{
			what: "an ask on a mark the retired project document holds", method: http.MethodPost,
			route: artifactAsksRoute, path: designAsks,
			body:     map[string]any{"question": "Drains when again?", "anchor": onMark(design.ID, designAsk)},
			document: design.ID, code: apicode.DocumentRetired, names: design.ID,
		},
		{
			what: "an ask on a quote of the retired notes.md", method: http.MethodPost,
			route: issueAsksRoute, path: issueAsks,
			body:     map[string]any{"question": "Which ledger?", "anchor": onQuote(notes.ID, "ledger")},
			document: notes.ID, code: apicode.DocumentRetired, names: notes.ID,
		},
		{
			what: "an ask on a mark the retired notes.md holds", method: http.MethodPost,
			route: issueAsksRoute, path: issueAsks,
			body:     map[string]any{"question": "Into which ledger again?", "anchor": onMark(notes.ID, notesAsk)},
			document: notes.ID, code: apicode.DocumentRetired, names: notes.ID,
		},
		{
			what: "an ask on a quote of the retired decisions.md", method: http.MethodPost,
			route: issueAsksRoute, path: issueAsks,
			body:     map[string]any{"question": "Why NATS?", "anchor": onQuote(decisions, "NATS it is")},
			document: decisions, code: apicode.DecisionsAreNodes, names: spec,
		},
		{
			what: "an ask on a mark the retired decisions.md holds", method: http.MethodPost,
			route: issueAsksRoute, path: issueAsks,
			body:     map[string]any{"question": "Which queue again?", "anchor": onMark(decisions, decisionsAsk)},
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
			written, comments, asks := readDocumentWrites(t, database, refusal.document), commentStates(t, database), askStates(t, database)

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
			unwritten(t, database, refusal.document, refusal.what, written)
			if after := commentStates(t, database); after != comments {
				t.Errorf("%s left the comments\n%s\nwant them as they stood:\n%s", refusal.what, after, comments)
			}
			if after := askStates(t, database); after != asks {
				t.Errorf("%s left the asks\n%s\nwant them as they stood:\n%s", refusal.what, after, asks)
			}
		})
	}
}
