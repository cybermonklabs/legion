//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// StoreDocumentPastTheGraphsBound stores the row of an issue's document whose reference key is longer than any that
// the server gives a new one. No such document has a node, so a key that the graph holds is an error. An upload under
// name then writes its first version.
func StoreDocumentPastTheGraphsBound(t *testing.T, database *store.Store, issueKey, name string) {
	t.Helper()
	slug := model.ArtifactSlug(name)
	if refKey := issueKey + "/" + slug; graphstore.AddressFits(refKey) {
		t.Fatalf("the reference key is %d bytes, want it past the graph's bound %d", len(refKey), graphstore.MaxAddressBytes)
	}
	SeedExec(t, database, "store a document past the graph's bound", `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select key, project_key, $2, $3, 'doc', '{"kind":"user","id":"alice"}' from issues where key = $1
	`, issueKey, slug, name)
}

func InsertLiveBlocks(database *store.Store, documentService docs.API, artifactID, markdown string, actor model.Actor) error {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	joined, ledger := documentService.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := documentService.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, actor, nil); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

func LoadStoredDocument(t *testing.T, database *store.Store, artifactID string) *crdt.Doc {
	t.Helper()
	loaded, err := docs.NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load stored document: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode stored document: %v", err)
	}
	return doc
}

func NewestVersionMarkdown(t *testing.T, database *store.Store, document string) string {
	t.Helper()
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, document).Scan(&markdown); err != nil {
		t.Fatalf("read %s's newest version: %v", document, err)
	}
	return markdown
}
