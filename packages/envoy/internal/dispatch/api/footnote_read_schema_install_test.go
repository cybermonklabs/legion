package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAFootnoteDocumentReadTwoInstallsOvertakeAnswers503InsteadOfAPartial200(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	const paragraph = "A plain paragraph reads the note[^k1] too."
	notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "Intro paragraph.\n\n"+paragraph+"\n\n"+footnoteDefinedOutside)
	paragraphID := blockIDsByText(t, handler, notes.ID)[paragraph]
	if paragraphID == "" {
		t.Fatal("the uploaded document lists no footnote-calling paragraph")
	}
	service := deps.Docs.(*docs.Service)
	peer := connectBrowserPeer(t, service, notes.ID)
	testcleanup.Add(t, peer.close)
	if _, err := database.Pool.Exec(t.Context(), `
		update artifact_versions set renderer_version = null where artifact_id = $1
	`, notes.ID); err != nil {
		t.Fatalf("leave the document's text to its checked resident read: %v", err)
	}
	target := "/api/v1/references?" + url.Values{
		"to": {refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+notes.Slug, paragraphID)}, "view": {"node"},
	}.Encode()
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("invalidate the resident entry before the footnote read: %v", err)
	}
	read := func() *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Dispatch-Trees", "1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	builds := 0
	service.OnResidentBuildForTest(func(room string) {
		if room != notes.ID {
			return
		}
		builds++
		since := pmdoc.BuiltSchemaVersion() + 1
		if builds%2 == 0 {
			since = 1
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
			t.Errorf("install during footnote document read %d: %v", builds, err)
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	response := read()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), docs.ErrSchemaChangedDuringRead.Error()) {
		t.Fatalf("the footnote document read two installs overtook answered %d %q, want the retryable read 503, never a partial 200", response.Code, response.Body.String())
	}
	if builds != 2 {
		t.Fatalf("the footnote document read built %d times, want its two schema attempts", builds)
	}
	service.OnResidentBuildForTest(nil)
	response = read()
	if response.Code != http.StatusOK {
		t.Fatalf("the same footnote read with no install answered %d %s, want 200", response.Code, response.Body.String())
	}
	tree, held := valueAt(t, response, "node.text_tree")
	if !held {
		t.Fatal("the successful read carries no node.text_tree")
	}
	requireFootnotedTree(t, "the unchanged retry's node.text_tree", tree,
		&footnotedReference{label: "k1", follows: "A plain paragraph reads the note"}, "A plain paragraph reads the note", " too.")
}
