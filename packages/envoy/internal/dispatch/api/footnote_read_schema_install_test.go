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

//nolint:paralleltest // It installs the process-wide block schema during a document read.
func TestAFootnoteDocumentReadRetriesOnceBeforePublishingItsTree(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	createReferenceAPIProject(t, handler, "FNONE")
	issue := createReferenceAPIIssue(t, handler, "FNONE")
	const paragraph = "One complete read calls this note[^one]."
	notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "A lead.\n\n"+paragraph+"\n\n[^one]: A definition outside the block.\n")
	paragraphID := blockIDsByText(t, handler, notes.ID)[paragraph]
	if paragraphID == "" {
		t.Fatal("the document lists no footnote-calling paragraph")
	}
	service := deps.Docs.(*docs.Service)
	peer := connectBrowserPeer(t, service, notes.ID)
	testcleanup.Add(t, peer.close)
	if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set renderer_version = null where artifact_id = $1`, notes.ID); err != nil {
		t.Fatal(err)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	builds := 0
	service.OnResidentBuildForTest(func(room string) {
		if room != notes.ID {
			return
		}
		builds++
		if builds == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Error(err)
			}
		}
	})
	testcleanup.Add(t, func() { service.OnResidentBuildForTest(nil) })
	target := "/api/v1/references?" + url.Values{
		"to": {refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+notes.Slug, paragraphID)}, "view": {"node"},
	}.Encode()
	response := listRead(t, handler, target, listReadOptions{trees: true})
	if response.Code != http.StatusOK || builds != 2 {
		t.Fatalf("one install: builds=%d status=%d body=%s, want two builds and one complete response", builds, response.Code, response.Body.Bytes())
	}
	tree, held := valueAt(t, response, "node.text_tree")
	if !held {
		t.Fatal("the accepted read carries no node.text_tree")
	}
	requireFootnotedTree(t, "the accepted node tree", tree,
		&footnotedReference{label: "one", follows: "One complete read calls this note"}, "One complete read calls this note", ".")
	service.OnResidentBuildForTest(nil)
	if again := listRead(t, handler, target, listReadOptions{trees: true}); again.Code != http.StatusOK {
		t.Fatalf("unchanged read: %d %s, want 200", again.Code, again.Body.Bytes())
	} else if next, held := valueAt(t, again, "node.text_tree"); !held || string(next) != string(tree) || builds != 2 {
		t.Fatalf("unchanged read: builds=%d tree=%s, want the accepted tree without another build", builds, next)
	}
}
