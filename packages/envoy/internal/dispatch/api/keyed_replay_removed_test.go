package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (c *statementCounter) containing(since int, texts ...string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var found []string
	for _, statement := range c.sent[since:] {
		for _, text := range texts {
			if strings.Contains(statement.sql, text) {
				found = append(found, statement.sql)
				break
			}
		}
	}
	return found
}

func TestARepeatedWriteWhoseItemIsGoneAnswersAsOnMain(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name      string
		open      func(*testing.T) *store.Store
		emptyKeys bool
	}{
		{"a key row of this build", func(t *testing.T) *store.Store { return storetest.Open(t) }, false},
		{"a key row of the build before", openStoreWithEmptyRowKeys, true},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			database := state.open(t)
			statements := &statementCounter{}
			handler, _, _ := newTestServer(t, testServerOptions{store: database, tracer: statements})
			issue := createPlainIssue(t, handler, "OPEN")
			untouched := func(name string) string {
				document := emptyDocument(t, handler, issue, name).ID
				awaitSettled(t, database, document)
				return document
			}
			send := func(method, path string, body any) func(string) *httptest.ResponseRecorder {
				return func(key string) *httptest.ResponseRecorder {
					return keyedRequest(t, handler, method, path, body, "alice", key)
				}
			}
			removeUpload := func(first *httptest.ResponseRecorder, _ string) {
				document := decodeBody[uploadedArtifact](t, first).Artifact.ID
				awaitSettled(t, database, document)
				requireTaken(t, "remove the uploaded document", removeDocument(t, handler, document), http.StatusNoContent)
			}
			uploads := "/api/v1/issues/" + issue + "/artifacts"
			for _, write := range []struct {
				name   string
				send   func(key string) *httptest.ResponseRecorder
				remove func(first *httptest.ResponseRecorder, key string)
				check  func(t *testing.T, first, again *httptest.ResponseRecorder)
			}{
				{
					name: "an upload", send: send(http.MethodPost, uploads, map[string]any{"name": "Uploaded notes"}), remove: removeUpload,
					check: func(t *testing.T, first, again *httptest.ResponseRecorder) {
						keyedReplaySameAnswer(t, first, again, []string{"write_recipients"})
					},
				},
				{
					name: "an upload whose answer was lost", send: send(http.MethodPost, uploads, map[string]any{"name": "Lost notes"}),
					remove: func(first *httptest.ResponseRecorder, key string) {
						loseAnswer(t, database, key)
						removeUpload(first, key)
					},
					check: func(t *testing.T, _, again *httptest.ResponseRecorder) {
						if again.Code != http.StatusNotFound || !replayed(again) {
							t.Errorf("the repeat answers %s replayed=%t, want 404 from its recovery", readingOf(again), replayed(again))
						}
					},
				},
				{
					name: "a removal of a document", send: send(http.MethodDelete, "/api/v2/artifacts/"+untouched("Removed notes"), nil),
					check: func(t *testing.T, first, again *httptest.ResponseRecorder) {
						if first.Code != http.StatusNoContent || again.Code != first.Code || again.Body.Len() != 0 || !replayed(again) {
							t.Errorf("the removal answers %s and its repeat %s replayed=%t, want 204 twice", readingOf(first), readingOf(again), replayed(again))
						}
					},
				},
				{
					name: "a removal that names its document by a prefix",
					send: send(http.MethodDelete, "/api/v2/artifacts/"+untouched("Prefixed notes")[:8], nil),
					check: func(t *testing.T, first, again *httptest.ResponseRecorder) {
						if first.Code != http.StatusNoContent || again.Code != http.StatusNotFound || replayed(again) {
							t.Errorf("the removal answers %s and its repeat %s replayed=%t, want 204 and then 404: the prefix names no document any more",
								readingOf(first), readingOf(again), replayed(again))
						}
					},
				},
				{
					name: "a comment", send: send(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment to withdraw."}),
					remove: func(first *httptest.ResponseRecorder, _ string) {
						deleteThreadComment(t, handler, decodeBody[model.Comment](t, first).ID, "alice")
					},
					check: func(t *testing.T, first, again *httptest.ResponseRecorder) {
						if again.Code != http.StatusCreated || !replayed(again) {
							t.Fatalf("the repeat answers %s replayed=%t, want the comment's 201", readingOf(again), replayed(again))
						}
						written, now := decodeBody[model.Comment](t, first), decodeBody[model.Comment](t, again)
						if now.ID != written.ID || now.DeletedAt == nil || now.Body == written.Body {
							t.Errorf("the repeat answers %+v, want the deleted comment %s as it stands now", now, written.ID)
						}
					},
				},
			} {
				t.Run(write.name, func(t *testing.T) {
					key := "gone-" + uuid.NewString()
					first := write.send(key)
					if first.Code >= http.StatusBadRequest || replayed(first) {
						t.Fatalf("the first write answers %s", readingOf(first))
					}
					if state.emptyKeys {
						seedExec(t, database, "leave the key row as the build before stored it",
							`update request_keys set source_relation = null, source_id = null where idempotency_key = $1`, key)
					}
					if write.remove != nil {
						write.remove(first, key)
					}
					since := statements.mark()
					again := write.send(key)
					for _, statement := range statements.containing(since, `select exists (select 1 from "`, "from request_keys k",
						"from artifact_versions where artifact_id::text = $1") {
						t.Errorf("the repeat by a reader who sees every row also sent: %s", statement)
					}
					write.check(t, first, again)
				})
			}
		})
	}
}
