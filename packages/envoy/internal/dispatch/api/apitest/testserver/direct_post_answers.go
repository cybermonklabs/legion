//go:build testhooks

package testserver

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (rig *DirectPostRig) DefinitionFor(t *testing.T, session string, open bool) string {
	t.Helper()
	var document string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts order by created_at limit 1`).Scan(&document); err != nil {
		t.Fatalf("read a document to define a word of: %v", err)
	}
	return rig.DefinitionAbout(t, "artifact_id", document, session, open)
}

func (rig *DirectPostRig) DefinitionAbout(t *testing.T, column, source, session string, open bool) string {
	t.Helper()
	id := uuid.NewString()
	created := "now()"
	if !open {
		created = "now() - interval '1 day'"
	}
	apitest.SeedExec(t, rig.Database, "write a definition whose side question went to "+session, `
		insert into definitions (id, person, `+column+`, words, writer, agent_question, created_at)
		values ($1, 'alice', $2, '{a word}', $3, 'What does the word mean here?', `+created+`)`, id, source, session)
	return id
}

func (rig *DirectPostRig) SendUnderKey(t *testing.T, token, method, path, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.Caller.Presenting(t, method, path, token, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	return response
}

func AnswersStored(t *testing.T, rig *DirectPostRig) string {
	t.Helper()
	var stored string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select concat_ws(' ', (select count(*) from comments where author->>'kind' = 'session'),
		                      (select count(*) from comment_deliveries where reply_id is not null or state = 'failed'))`).Scan(&stored); err != nil {
		t.Fatalf("count the answers stored: %v", err)
	}
	return stored
}
