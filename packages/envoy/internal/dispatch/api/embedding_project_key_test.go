package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

var embeddingProjectKinds = []string{"comment_block", "document_block", "message_block", "ask_part", "issue"}

func TestEveryWrittenEmbeddingRowCarriesItsProject(t *testing.T) {
	t.Parallel()
	const project = "LABL"
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, project, "A labelled issue", "Body text.")
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "A remark to window."}, "alice")
	createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message to window."}, "alice")
	createIssueAsk(t, handler, issue.Key, "A question to window?")
	uploadSearchDocument(t, handler, issue.Key, "notes.md", "A document to window.\n")
	loose := createProjectDocument(t, handler, project, "Design notes", "# Design notes\n\nA passage to window.\n")
	onDocument := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+loose.ID+"/comments", map[string]any{
		"body":   "A remark on the document, standing on no issue.",
		"anchor": map[string]string{"artifact": loose.Slug, "quote": "passage"},
		"actor":  sessionActor(),
	})
	if onDocument.Code != http.StatusCreated {
		t.Fatalf("comment on the project document: status=%d body=%s", onDocument.Code, onDocument.Body.String())
	}
	documentComment := decodeBody[model.Comment](t, onDocument)
	windowOwedOwners(t, deps)

	ctx := context.Background()
	for _, kind := range embeddingProjectKinds {
		var rows, labelled int
		if err := database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where project_key = $2) from embeddings where kind = $1
		`, kind, project).Scan(&rows, &labelled); err != nil {
			t.Fatalf("read the %s rows: %v", kind, err)
		}
		if rows == 0 {
			t.Fatalf("no %s row was written, so this test proves nothing about that kind", kind)
		}
		if labelled != rows {
			t.Errorf("%d of the %d %s rows carry project_key %q; the rest carry another project or none",
				labelled, rows, kind, project)
		}
	}
	for _, owner := range []struct{ kind, key string }{
		{"document_block", loose.ID},
		{"comment_block", "comment/" + documentComment.ID},
	} {
		var windows, labelled int
		if err := database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where project_key = $3) from embeddings
			where kind = $1 and split_part(id, '#', 1) = $2
		`, owner.kind, owner.key, project).Scan(&windows, &labelled); err != nil {
			t.Fatalf("read the %s windows of %s: %v", owner.kind, owner.key, err)
		}
		if windows == 0 || labelled != windows {
			t.Errorf("%s %s holds %d windows, %d of them labelled %q; it stands on no issue, so its project is the document's",
				owner.kind, owner.key, windows, labelled, project)
		}
	}
}

func withoutEmbeddingsStamp(t *testing.T, database *store.Store, what string, write func(tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	keylesstest.DropConstraints(t, database.Pool)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`alter table public.embeddings disable trigger zz_row_security_stamp`,
			`alter table public.embeddings disable trigger zz_row_security_stamp_unfilled`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		if err := write(tx); err != nil {
			return err
		}
		for _, statement := range []string{
			`alter table public.embeddings enable trigger zz_row_security_stamp`,
			`alter table public.embeddings enable trigger zz_row_security_stamp_unfilled`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func unlabelEmbeddings(t *testing.T, database *store.Store, where string, args ...any) {
	t.Helper()
	statement := "update embeddings set project_key = null"
	if where != "" {
		statement += " where " + where
	}
	withoutEmbeddingsStamp(t, database, "unlabel the stored rows", func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), statement, args...)
		return err
	})
}
