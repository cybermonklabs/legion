package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// earlierPageBuild is the build an earlier page names, one of a release before the
// document-delete capability (contracts.DispatchWebBuildHeader).
const earlierPageBuild = "/assets/index-earlier.js"

// pageRequest is dispatchRequest from a page: build is the build it names, "" for a caller that
// names none, as an agent and the command line do, and capable is whether it names the
// document-delete capability.
func pageRequest(t *testing.T, handler http.Handler, method, target string, body any, build string, capable bool) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, "alice")
	if build != "" {
		request.Header.Set(contracts.DispatchWebBuildHeader, build)
	}
	if capable {
		request.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilityDocumentDelete)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// newBrokenTestHookServer is newBrokenTestServer with the safe delete's test hooks mounted, so a
// row marks and clears a document's delete (POST /api/v1/artifacts/{id}/_test/delete-mark) and
// then rebuilds a history that does not load.
func newBrokenTestHookServer(t *testing.T) (http.Handler, *store.Store, *invalidLoadOnceStore) {
	t.Helper()
	var broken *invalidLoadOnceStore
	handler, database, _ := newTestServer(t, testServerOptions{
		settle:    time.Hour,
		testHooks: true,
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return broken
		},
	})
	return handler, database, broken
}

// A document deleted and restored stands live with a count of deletes above 0, and an earlier
// page can hold text it typed before that delete. Its write of document text is refused 409
// EARLIER_PAGE_REFUSED and stores nothing: here the rebuild from markdown the caller supplied,
// which writes the markdown it is given as the whole document, at /api/v1 and at /api/v2, whose
// operation in the committed document lists the code. The same request from a page that names
// the document-delete capability, and one that names no build at all, as an agent and the
// command line send, are stored.
func TestAnEarlierPagesTextWriteIsRefused409(t *testing.T) {
	t.Parallel()
	handler, database, broken := newBrokenTestHookServer(t)
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	markDeletedAndRestored(t, handler, database, document.ID)

	rebuild := "/api/v1/artifacts/" + document.ID + "/rebuild"
	storedText := func(t *testing.T) string {
		t.Helper()
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read the document: %d %s, want 200", read.Code, read.Body.String())
		}
		return decodeBody[struct {
			Markdown string `json:"markdown"`
		}](t, read).Markdown
	}
	versions := func(t *testing.T) int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from artifact_versions where artifact_id = $1`, document.ID).Scan(&count); err != nil {
			t.Fatalf("count the document's versions: %v", err)
		}
		return count
	}

	before, beforeVersions := storedText(t), versions(t)
	for _, path := range []string{rebuild, "/api/v2/artifacts/" + document.ID + "/rebuilds"} {
		broken.failNextLoad(document.ID)
		refused := pageRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": "Notes, rewritten by an earlier page.\n"}, earlierPageBuild, false)
		if code, text := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "EARLIER_PAGE_REFUSED" || text != docs.EarlierPageRefusedMessage {
			t.Fatalf("an earlier page's rebuild at %s answered %d %s, want 409 EARLIER_PAGE_REFUSED with the words the page shows", path, refused.Code, refused.Body.String())
		}
		if after, afterVersions := storedText(t), versions(t); after != before || afterVersions != beforeVersions {
			t.Fatalf("the refused rebuild at %s left %q in %d versions, want %q in %d as they stood", path, after, afterVersions, before, beforeVersions)
		}
	}
	var committed openAPIDocumentForTest
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &committed); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	if listed := committed.Paths["/api/v2/artifacts/{id}/rebuilds"]["post"].RefusalCodes["EARLIER_PAGE_REFUSED"]; listed != float64(http.StatusConflict) {
		t.Fatalf("POST /api/v2/artifacts/{id}/rebuilds lists EARLIER_PAGE_REFUSED at %v in its x-refusal-codes, want 409", listed)
	}

	for _, stored := range []struct {
		what     string
		build    string
		capable  bool
		markdown string
	}{
		{what: "a page that names the capability", build: "/assets/index-current.js", capable: true, markdown: "Notes, rewritten by a page with the capability.\n"},
		{what: "a caller that names no build", markdown: "Notes, rewritten by an agent.\n"},
	} {
		broken.failNextLoad(document.ID)
		rebuilt := pageRequest(t, handler, http.MethodPost, rebuild, map[string]any{"markdown": stored.markdown}, stored.build, stored.capable)
		if rebuilt.Code != http.StatusOK {
			t.Fatalf("the rebuild of %s answered %d %s, want 200", stored.what, rebuilt.Code, rebuilt.Body.String())
		}
		if after := storedText(t); !strings.Contains(after, strings.TrimSpace(stored.markdown)) {
			t.Fatalf("after the rebuild of %s the document reads %q, want the markdown it sent", stored.what, after)
		}
	}
}

// pageWriteState is what a document's stored history holds: the version its updates stand at and
// how many updates it holds. Every write of document text appends an update, so two reads of it
// tell whether a write landed. A version is left out: the settlement a write leaves owed writes
// one of its own, at any time after that write, and would read as the next write's.
type pageWriteState struct {
	head    int64
	updates int
}

func readPageWriteState(t *testing.T, database *store.Store, artifactID string) pageWriteState {
	t.Helper()
	var state pageWriteState
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0), count(*) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&state.head, &state.updates); err != nil {
		t.Fatalf("read the stored document %s: %v", artifactID, err)
	}
	return state
}

// markDeletedAndRestored deletes and restores the document through the safe delete's hook, which
// leaves it live at one delete.
func markDeletedAndRestored(t *testing.T, handler http.Handler, database *store.Store, artifactID string) {
	t.Helper()
	for _, action := range []string{"mark", "clear"} {
		path := "/api/v1/artifacts/" + artifactID + "/_test/delete-mark"
		if answer := dispatchRequest(t, handler, http.MethodPost, path, map[string]string{"action": action}, "alice"); answer.Code != http.StatusNoContent {
			t.Fatalf("the delete hook's %s of %s answered %d %s, want 204", action, artifactID, answer.Code, answer.Body.String())
		}
	}
	if mark := readDeleteMark(t, database, artifactID); mark.count != 1 || mark.deletedAt != "" {
		t.Fatalf("after the delete and the restore %s's mark is %+v, want the live document at one delete", artifactID, mark)
	}
}

// Every route but the rebuild whose write takes text a page sent - an edit batch, an upload over a
// document, an ask's reword and an accepted suggestion - answers an earlier page's write to a
// document deleted and restored 409 EARLIER_PAGE_REFUSED, at /api/v1 and at /api/v2, and stores
// nothing; each /api/v2 operation lists the code in the committed document. The same write from a
// page that names the document-delete capability is stored.
func TestEveryRouteOfAPagesTextRefusesAnEarlierPage(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	const askBlock = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"
	issue, askID := seedBlockAsk(t, handler, "An earlier page's writes", "a1", askBlock, "Which one?")
	spec := issue.PrimaryArtifactID
	notes := createIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n").ID
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]string{
		"name": "project-notes.md", "content": "Project notes.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the project document: status=%d body=%s", created.Code, created.Body.String())
	}
	projectNotes := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
	markDeletedAndRestored(t, handler, database, spec)
	markDeletedAndRestored(t, handler, database, notes)
	markDeletedAndRestored(t, handler, database, projectNotes)
	var committed openAPIDocumentForTest
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &committed); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	// suggest anchors a suggestion on quote in the spec, from a caller that names no build, whose
	// write to the deleted and restored document is taken, and answers the comment's id.
	suggest := func(t *testing.T, quote, replaceWith string) string {
		t.Helper()
		created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": quote},
			"suggestion": map[string]string{"replace_with": replaceWith}, "actor": sessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("suggest a replacement of %q: status=%d body=%s", quote, created.Code, created.Body.String())
		}
		return decodeBody[model.Comment](t, created).ID
	}

	for _, route := range []struct {
		name, method, path, operation, document string
		body                                    func(t *testing.T) any
		stored                                  int
	}{
		{
			name: "an edit batch at /api/v1", method: http.MethodPost, path: "/api/v1/artifacts/" + spec + "/edits", document: spec,
			body: func(*testing.T) any {
				return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Added at v1."}}}
			},
			stored: http.StatusOK,
		},
		{
			name: "an edit batch at /api/v2", method: http.MethodPost, path: "/api/v2/artifacts/" + spec + "/edits", document: spec,
			operation: "/api/v2/artifacts/{id}/edits",
			body: func(*testing.T) any {
				return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Added at v2."}}}
			},
			stored: http.StatusOK,
		},
		{
			name: "an upload over a document at /api/v1", method: http.MethodPost, path: "/api/v1/issues/" + issue.Key + "/artifacts", document: notes,
			body: func(*testing.T) any {
				return map[string]string{"name": "notes.md", "content": "Notes, uploaded at v1.\n"}
			},
			stored: http.StatusCreated,
		},
		{
			name: "an upload over a document at /api/v2", method: http.MethodPost, path: "/api/v2/issues/" + issue.Key + "/artifacts", document: notes,
			operation: "/api/v2/issues/{key}/artifacts",
			body: func(*testing.T) any {
				return map[string]string{"name": "notes.md", "content": "Notes, uploaded at v2.\n"}
			},
			stored: http.StatusCreated,
		},
		{
			name: "an upload over a project document at /api/v1", method: http.MethodPost, path: "/api/v1/projects/TEST/artifacts", document: projectNotes,
			body: func(*testing.T) any {
				return map[string]string{"name": "project-notes.md", "content": "Project notes, uploaded at v1.\n"}
			},
			stored: http.StatusCreated,
		},
		{
			name: "an upload over a project document at /api/v2", method: http.MethodPost, path: "/api/v2/projects/TEST/artifacts", document: projectNotes,
			operation: "/api/v2/projects/{key}/artifacts",
			body: func(*testing.T) any {
				return map[string]string{"name": "project-notes.md", "content": "Project notes, uploaded at v2.\n"}
			},
			stored: http.StatusCreated,
		},
		{
			name: "an ask's reword at /api/v1", method: http.MethodPatch, path: "/api/v1/asks/" + askID, document: spec,
			body:   func(*testing.T) any { return map[string]string{"question": "Which one, at v1?"} },
			stored: http.StatusOK,
		},
		{
			name: "an ask's reword at /api/v2", method: http.MethodPatch, path: "/api/v2/asks/" + askID, document: spec,
			operation: "/api/v2/asks/{id}",
			body:      func(*testing.T) any { return map[string]string{"question": "Which one, at v2?"} },
			stored:    http.StatusOK,
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			before := readPageWriteState(t, database, route.document)
			refused := pageRequest(t, handler, route.method, route.path, route.body(t), earlierPageBuild, false)
			if code, text := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "EARLIER_PAGE_REFUSED" || text != docs.EarlierPageRefusedMessage {
				t.Fatalf("the earlier page's write answered %d %s, want 409 EARLIER_PAGE_REFUSED with the words the page shows", refused.Code, refused.Body.String())
			}
			if after := readPageWriteState(t, database, route.document); after != before {
				t.Fatalf("the refused write left the document at %+v, want %+v as it stood", after, before)
			}
			if route.operation != "" {
				if listed := committed.Paths[route.operation][strings.ToLower(route.method)].RefusalCodes["EARLIER_PAGE_REFUSED"]; listed != float64(http.StatusConflict) {
					t.Fatalf("%s %s lists EARLIER_PAGE_REFUSED at %v in its x-refusal-codes, want 409", route.method, route.operation, listed)
				}
			}
			written := pageRequest(t, handler, route.method, route.path, route.body(t), "/assets/index-current.js", true)
			if written.Code != route.stored {
				t.Fatalf("the current page's write answered %d %s, want %d", written.Code, written.Body.String(), route.stored)
			}
			if after := readPageWriteState(t, database, route.document); after == before {
				t.Fatalf("the current page's write left the document at %+v, want it stored", after)
			}
		})
	}

	// An accepted suggestion: each version's accept of its own suggestion, refused for the earlier
	// page, then taken from the current page. The v2 suggestion quotes the text the v1 accept wrote.
	for _, accept := range []struct {
		name, quote, replaceWith, operation, method string
		path                                        func(comment string) string
		body                                        any
	}{
		{
			name: "a suggestion's accept at /api/v1", quote: "Context", replaceWith: "Background", method: http.MethodPost,
			path: func(comment string) string { return "/api/v1/comments/" + comment + "/accept" }, body: map[string]any{},
		},
		{
			name: "a suggestion's accept at /api/v2", quote: "Background", replaceWith: "Setting", method: http.MethodPut,
			operation: "/api/v2/comments/{id}/state",
			path:      func(comment string) string { return "/api/v2/comments/" + comment + "/state" }, body: map[string]string{"state": "accepted"},
		},
	} {
		t.Run(accept.name, func(t *testing.T) {
			comment := suggest(t, accept.quote, accept.replaceWith)
			before := readPageWriteState(t, database, spec)
			refused := pageRequest(t, handler, accept.method, accept.path(comment), accept.body, earlierPageBuild, false)
			if code, text := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "EARLIER_PAGE_REFUSED" || text != docs.EarlierPageRefusedMessage {
				t.Fatalf("the earlier page's accept answered %d %s, want 409 EARLIER_PAGE_REFUSED with the words the page shows", refused.Code, refused.Body.String())
			}
			if after := readPageWriteState(t, database, spec); after != before {
				t.Fatalf("the refused accept left the document at %+v, want %+v as it stood", after, before)
			}
			if accept.operation != "" {
				if listed := committed.Paths[accept.operation][strings.ToLower(accept.method)].RefusalCodes["EARLIER_PAGE_REFUSED"]; listed != float64(http.StatusConflict) {
					t.Fatalf("%s %s lists EARLIER_PAGE_REFUSED at %v in its x-refusal-codes, want 409", accept.method, accept.operation, listed)
				}
			}
			written := pageRequest(t, handler, accept.method, accept.path(comment), accept.body, "/assets/index-current.js", true)
			if written.Code != http.StatusOK {
				t.Fatalf("the current page's accept answered %d %s, want 200", written.Code, written.Body.String())
			}
			if after := readPageWriteState(t, database, spec); after == before {
				t.Fatalf("the current page's accept left the document at %+v, want it stored", after)
			}
		})
	}
}
