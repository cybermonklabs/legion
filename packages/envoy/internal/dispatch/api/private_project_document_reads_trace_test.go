// private_project_document_reads_trace_test.go holds a hidden document whose id the document
// check's mark cannot read to never reaching the handler at all.
package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAHiddenDocumentWhoseIDPostgresDoesNotReadAnswersAsAMissingOne: on each route whose handler
// reads the document its path names by its id (readsDocumentByID), a request the document check
// hands to the hidden document's answer (hiddenDocumentAnswer) with an {id} Postgres reads as no
// uuid (postgresUUID) does not reach the handler and is answered 404, as that route answers a
// missing document (missingDocumentAnswer). The check fails closed rather than hand the handler a
// mark that names no id (markedByID), whose read by id would then find the document. The
// by-id text read answers 404 ARTIFACT_TEXT_NOT_FOUND in a removed document's words, never the
// ARTIFACT_NOT_FOUND on which a page of the release before deletes its saved edits, and GET
// /api/v1/artifacts/{id} keeps its own ARTIFACT_NOT_FOUND.
// If this test fails because it is brittle, delete it.
func TestAHiddenDocumentWhoseIDPostgresDoesNotReadAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	s := &server{}
	answered := map[string]string{}
	for _, route := range s.routes() {
		of := documentPathOf(route)
		if !readsDocumentByID(route, of) {
			continue
		}
		ran := 0
		hidden := withMountedRoute(route, loneCRWarner{}, s.hiddenDocumentAnswer(route, of, func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}))
		request := httptest.NewRequest(route.Method, "/", nil)
		request.SetPathValue("id", "no-document-id")
		response := httptest.NewRecorder()
		hidden(response, request)
		answered[route.Method+" "+route.Pattern] = strings.TrimSpace(response.Body.String())
		if body := response.Body.String(); ran != 0 || response.Code != http.StatusNotFound {
			t.Errorf("%s %s: an {id} Postgres reads as no uuid ran the handler %d times and answered %d %s, want no run and a 404",
				route.Method, route.Pattern, ran, response.Code, strings.TrimSpace(body))
		}
	}
	for route, want := range map[string]string{
		"GET /api/v1/artifacts/{id}/text": `{"code":"ARTIFACT_TEXT_NOT_FOUND","error":"` + textNotFoundMessage + `"}`,
		"GET /api/v1/artifacts/{id}":      `{"code":"ARTIFACT_NOT_FOUND","error":"artifact not found"}`,
	} {
		if got := answered[route]; got != want {
			t.Errorf("%s: an {id} Postgres reads as no uuid answered %s, want %s", route, got, want)
		}
	}
	if len(answered) == 0 {
		t.Fatal("walked no route whose handler reads a document by its id")
	}
	t.Logf("sent %d routes whose handler reads a document by its id an {id} Postgres reads as no uuid", len(answered))
}
