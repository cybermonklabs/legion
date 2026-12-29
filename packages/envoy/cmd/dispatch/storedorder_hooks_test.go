//go:build testhooks

package main

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it installs pmdoc's process-wide block schema.
func TestStoredOrderReadsADocumentByTheStoresBlockSchema(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	built := decodeSchema(t, pmdoc.SchemaJSON())
	pmdoctest.UseBlockSchema(t, built)
	const writer = `{"kind":"system","id":"dispatch"}`
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values ('DOC-1', 'DOC', 1, 'Issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('supertag', 'claim', 'supertag', 'project', 'live',
			jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host', 'version', ` + strconv.Itoa(built.Version) + `, 'position', 99),
			now(), '` + writer + `'::jsonb, 0)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's block schema: %v", err)
	}
	tree, err := pmdoc.Parse(":::claim{#c1}\nHeld.\n:::\n")
	if err != nil {
		t.Fatalf("parse a block type that the store alone declares: %v", err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	var written error
	doc.Transact(func(txn *crdt.Transaction) { written = pmdoc.Update(txn, fragment, tree) })
	if written != nil {
		t.Fatalf("write the document: %v", written)
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		with document as (
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('DOC-1', 'DOC', 'claims', 'claims.md', 'doc', '{"kind":"user","id":"alice"}') returning id
		), stored as (
			insert into doc_updates (artifact_id, version, update, content_changed) select id, 1, $1, true from document
		), saved as (
			insert into artifact_versions (artifact_id, number, markdown, doc_update_version) select id, 1, $2, 1 from document
		)
		select id::text from document
	`, crdt.EncodeStateAsUpdateV1(doc, nil), markdown).Scan(&artifactID); err != nil {
		t.Fatalf("seed the document: %v", err)
	}

	pmdoctest.UseBlockSchema(t, built)
	var stdout, stderr bytes.Buffer
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	if code := runSubcommand(ctx, []string{"stored-order", "--artifact", artifactID}, env, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "clean=1") {
		t.Fatalf("stored-order on a document that replays by the store's schema: exit %d, want 0 and the document clean:\n%s%s", code, &stdout, &stderr)
	}
}
