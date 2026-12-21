package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A page offers the repair of a document outside the schema only for a DOC_SCHEMA answer marked
// with its own build's schema version: in a rolling release the answer can come from the other
// build, whose refusal may be of content this build reads, which a replacement would delete. So
// both reads a page makes of a document, /api/v1's /text and /api/v2's read with its text, mark the
// answer with this build's version, and the /api/v2 answer holds to the committed document.
func TestThisReleasesDocSchemaAnswerCarriesItsVersion(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createArtifactIssue(t, handler)
	artifact := createCorruptedDocument(t, handler, database, deps, issue.Key, "outside.md", docs.OutsideSchemaCorruptionsForTest[0].Corrupt)
	marked := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		answer := decodeBody[struct {
			Code          string `json:"code"`
			SchemaVersion *int   `json:"schema_version"`
		}](t, response)
		if response.Code != http.StatusConflict || answer.Code != "DOC_SCHEMA" {
			t.Fatalf("GET %s: status=%d body=%s, want 409 DOC_SCHEMA", path, response.Code, response.Body.String())
		}
		if answer.SchemaVersion == nil || *answer.SchemaVersion != pmdoc.SchemaVersion() {
			t.Fatalf("GET %s: body=%s, want schema_version %d, this build's", path, response.Body.String(), pmdoc.SchemaVersion())
		}
		return response
	}
	marked("/api/v1/artifacts/" + artifact.ID + "/text")
	answer := marked("/api/v2/artifacts/" + artifact.ID + "?include=text")
	for _, route := range served.routes() {
		if route.v2Bound() && route.Method == http.MethodGet && route.Pattern == "/api/v2/artifacts/{id}" {
			newTourContract(t).hold(t, route, answer)
			return
		}
	}
	t.Fatal("the server mounts no GET /api/v2/artifacts/{id}")
}
