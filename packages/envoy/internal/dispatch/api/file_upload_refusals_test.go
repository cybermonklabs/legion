package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// (refuseUploadBeforeItsObject) only where a store stands, and its comment says that check makes
func forEachFileStore(t *testing.T, check func(t *testing.T, handler http.Handler, database *store.Store, issueKey string, memory *filestest.Memory)) {
	t.Helper()
	for _, withStore := range []bool{false, true} {
		name := "in its row"
		if withStore {
			name = "in a file store"
		}
		t.Run(name, func(t *testing.T) {
			options := testServerOptions{settle: time.Hour}
			var memory *filestest.Memory
			if withStore {
				memory = filestest.NewMemory()
				options.files = memory
			}
			handler, database, _ := newTestServer(t, options)
			createReferenceAPIProject(t, handler, "CORE")
			issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
			check(t, handler, database, issue.Key, memory)
		})
	}
}

func TestAFileUploadUnderARetiredDocumentsNameIsRefusedAsRetiredWithOrWithoutAFileStore(t *testing.T) {
	t.Parallel()
	forEachFileStore(t, func(t *testing.T, handler http.Handler, database *store.Store, issueKey string, memory *filestest.Memory) {
		notes := uploadIssueDocument(t, handler, issueKey, "notes.md", "Notes on the census.\n")
		retireTestDocument(t, database, notes.ID)

		refused := multipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts",
			map[string]string{"name": "notes.md"}, "notes.md", "text/plain", []byte("plain text\n"), "alice")
		if refused.Code != http.StatusConflict || responseCode(t, refused) != "DOCUMENT_RETIRED" {
			t.Errorf("a file upload under the name of the retired notes.md: status=%d body=%s, want 409 DOCUMENT_RETIRED, as the upload route's words say",
				refused.Code, refused.Body.String())
		}
		if memory != nil && memory.Len() != 0 {
			t.Errorf("the file store holds %d objects after the refused upload, want none", memory.Len())
		}
	})
}

// before its object is written (refuseUploadBeforeItsObject), so no object is left that no row
func TestAFileNamedDecisionsMdOnAnIssueIsRefusedBeforeItsObjectIsWritten(t *testing.T) {
	t.Parallel()
	forEachFileStore(t, func(t *testing.T, handler http.Handler, _ *store.Store, issueKey string, memory *filestest.Memory) {
		refused := multipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts",
			map[string]string{"name": "decisions.md"}, "decisions.md", "text/plain", []byte("We chose Postgres.\n"), "alice")
		if refused.Code != http.StatusConflict || responseCode(t, refused) != apicode.DecisionsAreNodes.V1Name() {
			t.Errorf("a file upload named decisions.md on %s: status=%d body=%s, want 409 %s",
				issueKey, refused.Code, refused.Body.String(), apicode.DecisionsAreNodes.V1Name())
		}
		if memory != nil && memory.Len() != 0 {
			t.Errorf("the file store holds %d objects after the refused upload of decisions.md, want none: no row names them", memory.Len())
		}
	})
}
