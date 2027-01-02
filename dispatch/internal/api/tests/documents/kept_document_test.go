//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type agentDocument struct {
	handler    http.Handler
	database   *store.Store
	documents  *docs.Service
	artifactID string
	deletes    int64
}

func newAgentDocument(t *testing.T) agentDocument {
	t.Helper()
	return newAgentDocumentTo(t, testserver.TestServerOptions{
		DocumentClock: clocktest.New(time.Now()), DocumentTestHooks: true,
	})
}

func newAgentDocumentTo(t *testing.T, options testserver.TestServerOptions) agentDocument {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, options)
	artifactID := apitest.CreateInteractionIssue(t, handler, "KEEP", "A document that agents edit", agentDocumentText()).PrimaryArtifactID
	testserver.AwaitSettledDocuments(t, database)
	return agentDocument{handler: handler, database: database, documents: deps.Docs.(*docs.Service), artifactID: artifactID}
}

func agentDocumentText() string {
	var text strings.Builder
	for paragraph := 1; text.Len() < 30<<10; paragraph++ {
		fmt.Fprintf(&text, "Paragraph %d holds the place that nobody edits.\n\n", paragraph)
	}
	return text.String() + "One place is open.\n"
}

func (d agentDocument) edit(t *testing.T, session, find, with string, precondition map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{
		"actor": map[string]any{"kind": "session", "id": session},
		"ops":   []map[string]string{{"op": "replace", "find": find, "with": with}},
	}
	if precondition != nil {
		body["precondition"] = precondition
	}
	if d.deletes != 0 {
		body["delete_count"] = d.deletes
	}
	return apitest.SessionRequest(t, d.handler, http.MethodPost, "/api/v1/artifacts/"+d.artifactID+"/edits", body)
}

func (d agentDocument) mustEdit(t *testing.T, session, find, with string) {
	t.Helper()
	if response := d.edit(t, session, find, with, nil); response.Code != http.StatusOK {
		t.Fatalf("the edit %q to %q: status=%d body=%s", find, with, response.Code, response.Body.String())
	}
}

func (d agentDocument) storedHead(t *testing.T) (head int64) {
	t.Helper()
	if err := d.database.Pool.QueryRow(context.Background(),
		`select max(version) from doc_updates where artifact_id = $1`, d.artifactID).Scan(&head); err != nil {
		t.Fatalf("read the stored head: %v", err)
	}
	return head
}

func (d agentDocument) storedBytesAfter(t *testing.T, version int64) (stored int64) {
	t.Helper()
	if err := d.database.Pool.QueryRow(context.Background(),
		`select coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = $1 and version > $2`,
		d.artifactID, version).Scan(&stored); err != nil {
		t.Fatalf("read the bytes stored after version %d: %v", version, err)
	}
	return stored
}

func (d agentDocument) closeUnusedAfter(t *testing.T, step time.Duration) {
	t.Helper()
	before := slices.Contains(d.documents.ResidentRooms(), d.artifactID)
	if err := d.documents.CloseUnusedAfter(step); err != nil {
		t.Fatalf("run the pass that closes unused documents as of %v from now: %v", step, err)
	}
	t.Logf("the document was open before the pass as of %v from now: %t, and after it: %t",
		step, before, slices.Contains(d.documents.ResidentRooms(), d.artifactID))
}

func decodedDuring(act func()) int64 {
	var decoded atomic.Int64
	defer docs.CountStoredWorkForTest(func(work docs.StoredWork) {
		if work.Kind == docs.StoredDecode {
			decoded.Add(int64(work.Bytes))
		}
	})()
	act()
	return decoded.Load()
}

func readDocumentText(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	return readTextFrom(t, handler, "/api/v1/artifacts/"+artifactID+"/text?blocks=true")
}

func readTextFrom(t *testing.T, handler http.Handler, target string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the document: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, response).Markdown
}

func requireReadsWhatIsStored(t *testing.T, handler http.Handler, database *store.Store, artifactID string, holds ...string) {
	t.Helper()
	stored := apitest.StoredDocumentText(t, database, artifactID)
	if read := readDocumentText(t, handler, artifactID); read != stored {
		t.Errorf("a read with the blocks answers %q, and the store holds %q", read, stored)
	}
	if read := readTextFrom(t, handler, "/api/v1/artifacts/"+artifactID+"/text"); read != stored {
		t.Errorf("a read answers %q, and the store holds %q", read, stored)
	}
	for _, text := range holds {
		if !strings.Contains(stored, text) {
			t.Errorf("the store does not hold %q", text)
		}
	}
}

//nolint:paralleltest // CountStoredWorkForTest counts the decodes of the whole process.
func TestTheNextAgentsEditFindsItsDocumentOpen(t *testing.T) {
	const first, second = "session-0123456789abcdef", "session-fedcba9876543210"
	for _, wait := range []struct {
		name    string
		refused bool
		after   time.Duration
		open    bool
	}{
		{name: "after_29_minutes", after: 29 * time.Minute, open: true},
		{name: "after_a_refused_edit", refused: true, after: 29 * time.Minute, open: true},
		{name: "after_31_minutes", after: 31 * time.Minute},
		{name: "after_31_minutes_with_a_refused_edit", refused: true, after: 31 * time.Minute},
	} {
		t.Run(wait.name, func(t *testing.T) {
			idle := clocktest.New(time.Now())
			document := newAgentDocumentTo(t, testserver.TestServerOptions{DocumentClock: clocktest.New(time.Now()), RoomIdleClock: idle, DocumentTestHooks: true})
			document.mustEdit(t, first, "One place is open.", "One place holds the first edit.")
			head := document.storedHead(t)
			testserver.AwaitSettledDocuments(t, document.database)
			remains := wait.after
			if wait.refused {
				const refusedAfter = 10 * time.Minute
				idle.Advance(refusedAfter)
				remains -= refusedAfter
				if response := document.edit(t, second, "first edit", "refused edit", map[string]string{"document": "no-token-of-it"}); response.Code != http.StatusConflict {
					t.Fatalf("the edit on another text: status=%d body=%s, want 409", response.Code, response.Body.String())
				}
			}
			document.closeUnusedAfter(t, remains)

			history := document.storedBytesAfter(t, 0)
			decoded := decodedDuring(func() { document.mustEdit(t, second, "the first edit", "the first edit and the second") })
			since := document.storedBytesAfter(t, head)
			t.Logf("the second edit decoded %d bytes; the stored history held %d before it, and %d are stored since the first edit", decoded, history, since)
			switch {
			case wait.open && decoded > since:
				t.Errorf("the second edit decoded %d bytes, want at most the %d stored since the first edit: it loaded the document again", decoded, since)
			case !wait.open && decoded != history:
				t.Errorf("the second edit decoded %d bytes, want the whole stored history of %d once: the document closes 30 minutes after the last edit", decoded, history)
			}
			testserver.AwaitSettledDocuments(t, document.database)
			requireReadsWhatIsStored(t, document.handler, document.database, document.artifactID, "One place holds the first edit and the second.")
		})
	}
}
