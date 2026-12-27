package main

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestStoredOrderSubcommandExitCodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := func(env map[string]string, args ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, append([]string{"stored-order"}, args...), envGetter(env), &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	for _, args := range [][]string{{"--since", "yesterday"}, {"--artifact", "not-a-document"}, {"--everything"}, {"extra"}} {
		if code, out := run(nil, args...); code != 2 {
			t.Errorf("stored-order %v: exit %d, want 2:\n%s", args, code, out)
		}
	}

	database := storetest.Open(t)
	env := map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()}
	if code, out := run(env); code != 1 || !strings.Contains(out, "documents=0") {
		t.Fatalf("stored-order on an empty database: exit %d, want 1, since it checked nothing:\n%s", code, out)
	}
	var artifactID string
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values ('DOC-1', 'DOC', 1, 'Issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('DOC-1', 'DOC', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	tree, err := pmdoc.Parse("Before.\n")
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	base := crdt.New()
	fragment := base.GetXmlFragment("prosemirror")
	var written error
	base.Transact(func(txn *crdt.Transaction) { written = pmdoc.Update(txn, fragment, tree) })
	if written != nil {
		t.Fatalf("write the document: %v", written)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, $2, true)
	`, artifactID, crdt.EncodeStateAsUpdateV1(base, nil)); err != nil {
		t.Fatalf("seed the document's update: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, doc_update_version) values ($1, 1, 'Before.', 0)
	`, artifactID); err != nil {
		t.Fatalf("seed the document's first version: %v", err)
	}
	if code, out := run(env, "--artifact", artifactID); code != 1 || !strings.Contains(out, "updates_checked=0") || !strings.Contains(out, "unchecked=1") {
		t.Fatalf("stored-order on a named document it compared nothing of: exit %d, want 1 and the document unchecked:\n%s", code, out)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, doc_update_version) values ($1, 2, $2, 1)
	`, artifactID, markdown); err != nil {
		t.Fatalf("seed a version the fold renders: %v", err)
	}
	if code, out := run(env, "--artifact", artifactID); code != 0 || !strings.Contains(out, "versions_checked=1") || !strings.Contains(out, "clean=1") {
		t.Fatalf("stored-order on a document that replays: exit %d, want 0:\n%s", code, out)
	}
	const text = "Words the document never held."
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, doc_update_version) values ($1, 3, $2, 1)
	`, artifactID, text); err != nil {
		t.Fatalf("seed a version the fold does not render: %v", err)
	}
	code, out := run(env, "--since", "2000-01-01T00:00:00Z")
	if code != 1 || !strings.Contains(out, "version number=3 doc_update_version=1") || strings.Contains(out, text) {
		t.Fatalf("stored-order on a document that does not replay: exit %d, want 1 naming version 3 without its text:\n%s", code, out)
	}

	var compactedID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('DOC-1', 'DOC', 'compacted', 'compacted.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text
	`).Scan(&compactedID); err != nil {
		t.Fatalf("seed the compacted document: %v", err)
	}
	folded := crdt.New()
	foldedFragment := folded.GetXmlFragment("prosemirror")
	folded.Transact(func(txn *crdt.Transaction) { written = pmdoc.Update(txn, foldedFragment, tree) })
	if written != nil {
		t.Fatalf("write the compacted document: %v", written)
	}
	foldedBase := crdt.EncodeStateAsUpdateV1(folded, nil)
	after, err := pmdoc.Parse("Before, edited.\n")
	if err != nil {
		t.Fatalf("parse the compacted document's edit: %v", err)
	}
	var edit []byte
	unsubscribe := folded.OnUpdate(func(update []byte, _ any) { edit = append([]byte(nil), update...) })
	folded.Transact(func(txn *crdt.Transaction) { written = pmdoc.Update(txn, foldedFragment, after) })
	unsubscribe()
	if written != nil || edit == nil {
		t.Fatalf("edit the compacted document: %v", written)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 2, $2, true), ($1, 3, $3, true)
	`, compactedID, foldedBase, edit); err != nil {
		t.Fatalf("seed the compacted document's updates: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, doc_update_version) values ($1, 1, 'Before.', 1)
	`, compactedID); err != nil {
		t.Fatalf("seed the compacted document's version: %v", err)
	}
	if code, out := run(env, "--artifact", compactedID); code != 1 || !strings.Contains(out, "versions_compacted=1") || !strings.Contains(out, "unchecked=1") {
		t.Fatalf("stored-order on a document whose only version is below its compaction base: exit %d, want 1 and the document unchecked:\n%s", code, out)
	}

	for _, statement := range []struct{ query, id string }{
		{`update doc_updates set content_changed = false where artifact_id = $1 and version = 3`, compactedID},
		{`delete from artifact_versions where artifact_id = $1 and number = 3`, artifactID},
	} {
		if _, err := database.Pool.Exec(ctx, statement.query, statement.id); err != nil {
			t.Fatalf("%s: %v", statement.query, err)
		}
	}
	if code, out := run(env); code != 1 || !strings.Contains(out, "clean=1 mismatched=1") {
		t.Fatalf("stored-order on a clean document and one with a mismatched update and no version to compare: exit %d, want 1 and one of each:\n%s", code, out)
	}
	if _, err := database.Pool.Exec(ctx, `delete from doc_updates where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("remove the clean document's update: %v", err)
	}
	if code, out := run(env); code != 1 || !strings.Contains(out, "clean=0 mismatched=1") {
		t.Fatalf("stored-order with no clean document beside the one with a mismatched update: exit %d, want 1 and the document mismatched:\n%s", code, out)
	}
}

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
