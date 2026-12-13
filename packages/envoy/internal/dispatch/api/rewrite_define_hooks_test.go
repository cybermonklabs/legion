//go:build testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A person's Rewrite of a decision block whose document a newer build wrote an element into fails
// with the document's own refusal (409 DOC_NEWER_CONTENT), in the words the edit route answers it
// with, and the block keeps its question: the person is told to try again rather than that
// Dispatch could not write the rewrite. Writing that element is docs.InjectUnknownElementForTest,
// which only the testhooks build declares.
func TestARewriteOfADocumentANewerBuildWroteFailsWithTheDocumentsWords(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.uploadBlock(rewriteDocument("Wait."))
	original := rig.question(id)
	var document string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select block_artifact_id::text from asks where id = $1::uuid`, id).Scan(&document); err != nil {
		t.Fatalf("read the decision block's document: %v", err)
	}
	if err := rig.served.deps.Docs.(*docs.Service).InjectUnknownElementForTest(context.Background(), document); err != nil {
		t.Fatalf("write an element this build does not know: %v", err)
	}
	rig.rewrite(id)
	reason := rig.waitRewrite(id, model.RewriteFailed)
	if !strings.Contains(reason, "Try again in one minute. Do not replace or rebuild the document") || !strings.Contains(reason, docs.UnknownElementForTest) {
		t.Fatalf("the failed rewrite's reason is %q, want the document's own DOC_NEWER_CONTENT words naming the element", reason)
	}
	if got := rig.question(id); got != original {
		t.Fatalf("the block asks %q after a rewrite that was not applied", got)
	}
}

// A conflict after Define called its model leaves the handler's failure under the key, not
// WRITE_CONFLICT: neither another attempt nor a repeat may call the model again.
func TestAKeyedDefineWhoseInsertConflictsKeepsItsFailureWithoutAnotherModelCall(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v1/definitions", "/api/v2/definitions"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rig := newRewriteRigWith(t, nil, rewriteRigOptions{testHooks: true})
			askID := rig.ask(rewriteQuestion + " The store holds it.")
			fault := armTestConflict(t, rig.handler, http.MethodPost, path, pgerrcode.SerializationFailure, 1,
				store.BeforeStatement, 1, "insert into definitions")
			send := func() *httptest.ResponseRecorder {
				t.Helper()
				return keyedRequest(t, rig.handler, http.MethodPost, path,
					map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice", "define-conflict")
			}
			first := send()
			if calls := rig.defineCalls(); calls != 1 {
				t.Fatalf("the conflicted Define called the model %d times; a second model call must not run", calls)
			}
			if first.Code != http.StatusInternalServerError || replayed(first) || strings.Contains(first.Body.String(), "WRITE_CONFLICT") {
				t.Fatalf("Define after its insert conflicted: %d %s (replayed %v), want the handler's 500",
					first.Code, first.Body.String(), replayed(first))
			}
			trace := readTestAttempts(t, rig.handler, http.MethodPost, path)
			if len(trace) != 1 || trace[0].CaseID != fault || !sqlstate.SQLStateOf(trace[0].SQLState).Is(pgerrcode.SerializationFailure) ||
				len(trace[0].DurableReasons) == 0 || len(trace[0].Launches) != 0 {
				t.Fatalf("Define's attempts = %+v, want one conflict after durable work, without a detached launch", trace)
			}
			var status int
			var response []byte
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select status, response from request_keys
				where login = 'alice' and idempotency_key = 'define-conflict'`).Scan(&status, &response); err != nil {
				t.Fatal(err)
			}
			if status != first.Code || string(response) != first.Body.String() {
				t.Fatalf("the key kept %d %s, want %d %s", status, response, first.Code, first.Body.String())
			}
			if again := send(); again.Code != first.Code || !replayed(again) || again.Body.String() != first.Body.String() {
				t.Fatalf("Define's repeat: %d %s (replayed %v), want its kept failure %s",
					again.Code, again.Body.String(), replayed(again), first.Body.String())
			}
			if calls := rig.defineCalls(); calls != 1 {
				t.Fatalf("the conflicted Define and its repeat made %d model calls, want 1", calls)
			}
			if definitions := countRows(t, rig.database, `select count(*) from definitions`); definitions != 0 {
				t.Fatalf("the conflicted Define committed %d definitions, want none", definitions)
			}
		})
	}
}
