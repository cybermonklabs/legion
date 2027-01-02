//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type countedRead struct {
	token   string
	deletes int64
}

func readWithCount(t *testing.T, handler http.Handler, document string) countedRead {
	t.Helper()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/text", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read %s's text: %d %s", document, read.Code, read.Body.String())
	}
	text := apitest.DecodeBody[documentkit.ArtifactTextForTest](t, read)
	if text.Token == "" || text.DeleteCount == nil {
		t.Fatalf("the read of %s gave token %q and count %v, want both", document, text.Token, text.DeleteCount)
	}
	return countedRead{token: text.Token, deletes: *text.DeleteCount}
}

func blockTokenOf(t *testing.T, handler http.Handler, document, block string) string {
	t.Helper()
	for _, listed := range apitest.ReadDocumentPreconditionBlocks(t, handler, document) {
		if listed.ID == block {
			return listed.Token
		}
	}
	t.Fatalf("the block read of %s lists no block %s", document, block)
	return ""
}

func sessionEdit(t *testing.T, handler http.Handler, document string, op map[string]string, precondition map[string]any, deletes int64) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{
		"actor":        apitest.SessionActor(),
		"ops":          []map[string]string{op},
		"precondition": precondition,
		"delete_count": deletes,
	})
}

func documentGuard(read countedRead) map[string]any { return map[string]any{"document": read.token} }

func blockGuard(id, token string) map[string]any {
	return map[string]any{"blocks": []map[string]string{{"id": id, "token": token}}}
}

func requireEditStored(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: %d %s, want 200", what, response.Code, response.Body.String())
	}
}

func requireRefusedUnwritten(t *testing.T, what string, database *store.Store, document string, status int, code string, send func() *httptest.ResponseRecorder) string {
	t.Helper()
	updates, versions, _ := apitest.DocumentMutationCounts(t, database, document)
	response := send()
	if after, afterVersions, _ := apitest.DocumentMutationCounts(t, database, document); after != updates || afterVersions != versions {
		t.Fatalf("%s: the refused edit moved the document from %d updates and %d versions to %d and %d, want nothing written",
			what, updates, versions, after, afterVersions)
	}
	got, words := testserver.RefusalOf(t, response)
	if response.Code != status || got != code {
		t.Errorf("%s: %d %s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	return words
}

func askBlock(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\" state=\"open\"}\n" + question + "\n:::\n"
}

func seedResolvedAsks(t *testing.T, handler http.Handler, deps core.Deps) (spec string) {
	t.Helper()
	questions := map[string]string{"a1": "Which one?", "a2": "Which other?"}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An edit after a resolved ask", "Context\n")
	requireEditStored(t, "write the decision blocks", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{"op": "insert", "after": "end",
			"markdown": askBlock("a1", questions["a1"]) + "\n" + askBlock("a2", questions["a2"]) + "\nA paragraph that stays.\n"}},
	}))
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", deps.Docs)
	}
	documents.SettleNow(issue.PrimaryArtifactID)
	for block, question := range questions {
		apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, block, question)
	}
	for _, closing := range []struct{ block, kind string }{{"a1", "retracted"}, {"a2", "resolved"}} {
		block, kind := closing.block, closing.kind
		askID := apitest.BlockAskID(t, handler, issue.Key, block)
		if closed := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", map[string]any{
			"kind": kind, "reason": "Settled in the thread.", "actor": apitest.SessionActor(),
		}); closed.Code != http.StatusOK {
			t.Fatalf("close the ask of %s as %s: %d %s", block, kind, closed.Code, closed.Body.String())
		}
		if read := testserver.ReadBlockAsk(t, handler, askID); read.State != "resolved" {
			t.Fatalf("the ask of %s reads %q after its close, want resolved", block, read.State)
		}
	}
	return issue.PrimaryArtifactID
}

// After a decision block's ask is resolved, a read of the document prints its token and its count
// of deletes: 0 for a document never deleted, 1 after a delete and a restore. A delete of the
// closed ask's block guarded by that read and naming that count is stored. Under the document
// token and under the block's own token alike, the same delete is refused and stores nothing when
// it names a count above the read's, 400 DELETE_COUNT_NOT_READ (at count 0 that is 1, the number
// of deletes in the change), or one below it, 409 DOCUMENT_DELETED_SINCE_READ.
func TestAnEditAfterAResolvedAskIsStoredAtTheCountItsReadPrinted(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, TestHooks: true, DocumentTestHooks: true})
	spec := seedResolvedAsks(t, handler, deps)

	for deletes, block := range []string{"a1", "a2"} {
		if deletes > 0 {
			markDeletedAndRestored(t, handler, database, spec, int64(deletes))
		}
		read := readWithCount(t, handler, spec)
		if read.deletes != int64(deletes) {
			t.Fatalf("after %d deletes and restores the read prints count %d, want %d", deletes, read.deletes, deletes)
		}
		remove := map[string]string{"op": "delete", "block": block}
		guards := []struct {
			name         string
			precondition map[string]any
		}{
			{"the document token", documentGuard(read)},
			{"the block's own token", blockGuard(block, blockTokenOf(t, handler, spec, block))},
		}
		for _, guard := range guards {
			for _, sent := range []int64{read.deletes - 1, read.deletes + 1} {
				if sent < 0 {
					continue
				}
				status, code := http.StatusConflict, "DOCUMENT_DELETED_SINCE_READ"
				says := func(words string) bool { return words == docs.DocumentDeletedSinceReadMessage }
				if sent > read.deletes {
					status, code = http.StatusBadRequest, "DELETE_COUNT_NOT_READ"
					says = func(words string) bool { return namesBothCounts(words, sent, read.deletes) }
				}
				what := fmt.Sprintf("a delete of %s under %s naming count %d at count %d", block, guard.name, sent, read.deletes)
				if words := requireRefusedUnwritten(t, what, database, spec, status, code, func() *httptest.ResponseRecorder {
					return sessionEdit(t, handler, spec, remove, guard.precondition, sent)
				}); !says(words) {
					t.Errorf("%s: the refusal reads %q, want the words of %s (a 400 names both counts)", what, words, code)
				}
			}
		}
		guard := guards[deletes%len(guards)]
		requireEditStored(t, fmt.Sprintf("a delete of %s under %s at the count the read printed, %d", block, guard.name, read.deletes),
			sessionEdit(t, handler, spec, remove, guard.precondition, read.deletes))
	}
	if text := apitest.AgentText(t, handler, spec); strings.Contains(text, "#a1") || strings.Contains(text, "#a2") || !strings.Contains(text, "A paragraph that stays.") {
		t.Fatalf("after both deletes the document reads:\n%s\nwant a1 and a2 gone and the paragraph kept", text)
	}
}
