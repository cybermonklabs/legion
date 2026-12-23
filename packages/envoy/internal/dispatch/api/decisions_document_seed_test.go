package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seedDecisionsDocument writes the issue's decisions.md below the routes, through the document
// service, as the release before stored one (the routes of this release refuse a new one): the
// document, role decisions, holding markdown as its version 1 written by the agent's session and
// indexed as an upload of a new document is.
func seedDecisionsDocument(t *testing.T, database *store.Store, service *docs.Service, issueKey, markdown string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, role, created_by)
		select $1, project_key, 'decisions-md', 'decisions.md', 'doc', false, 'decisions', '{"kind":"session","id":"`+decidingSession+`"}'
		from issues where key = $1
		returning id::text
	`, issueKey).Scan(&id); err != nil {
		t.Fatalf("store the decisions document of %s: %v", issueKey, err)
	}
	session := model.Actor{Kind: "session", ID: decidingSession}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	written, err := service.SeedText(joined, id, markdown, session)
	if err != nil {
		t.Fatalf("seed the decisions document: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"session","id":"`+decidingSession+`"}]')
	`, id, written.Markdown); err != nil {
		t.Fatalf("store the decisions document's version: %v", err)
	}
	_, indexed, err := service.IndexDocumentReferences(joined, id, 1, written.Markdown)
	if err != nil {
		t.Fatalf("index the decisions document: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, indexed, graphstore.NoEvent); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the decisions document: %v", err)
	}
	return id
}
