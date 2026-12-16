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
	markPath := "/api/v1/artifacts/" + document.ID + "/_test/delete-mark"
	for _, action := range []string{"mark", "clear"} {
		if answer := dispatchRequest(t, handler, http.MethodPost, markPath, map[string]string{"action": action}, "alice"); answer.Code != http.StatusNoContent {
			t.Fatalf("the delete hook's %s answered %d %s, want 204", action, answer.Code, answer.Body.String())
		}
	}
	if mark := readDeleteMark(t, database, document.ID); mark.count != 1 || mark.deletedAt != "" {
		t.Fatalf("after the delete and the restore the mark is %+v, want the live document at one delete", mark)
	}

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
