package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedDocumentToRead(t *testing.T, database *store.Store) {
	t.Helper()
	tree, err := pmdoc.Parse("# Notes\n\nThe first paragraph.\n")
	if err != nil {
		t.Fatalf("parse the document: %v", err)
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
	for _, seed := range []struct {
		statement string
		args      []any
	}{
		{`insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice')`, nil},
		{`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('DOC-1', 'DOC', 1, 'Issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`, nil},
		{`with document as (
				insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
				values ('DOC-1', 'DOC', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}') returning id
			), stored as (
				insert into doc_updates (artifact_id, version, update, content_changed) select id, 1, $1, true from document
			)
			insert into artifact_versions (artifact_id, number, markdown, doc_update_version) select id, 1, $2, 1 from document`,
			[]any{crdt.EncodeStateAsUpdateV1(doc, nil), markdown}},
		{`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('artifact', 'DOC-1/notes', 'moved_to', 'lens', 'a-lens', now(), '{"kind":"user","id":"alice"}', 0, true)`, nil},
		{`with placed as (
				insert into events (issue_key, seq, type, actor, payload, notify)
				values ('DOC-1', 1, 'test.version', '{"kind":"user","id":"alice"}', '{}', false) returning id, actor
			), block as (
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				select 'block', 'DOC-1/notes#first', 'paragraph', 'project', 'live', '{}', now(), actor, id, 'DOC' from placed
			)
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', 'DOC-1/notes#first', 'part_of', 'artifact', 'DOC-1/notes', now(), actor, id, true from placed`, nil},
	} {
		if _, err := database.Pool.Exec(context.Background(), seed.statement, seed.args...); err != nil {
			t.Fatalf("seed %q: %v", seed.statement, err)
		}
	}
}

func TestTheReadLoginRunsEachCommandThatOnlyReads(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	database := storetest.OpenWithReadRole(t)
	seedDocumentToRead(t, database)
	login := repackReaderURL(t, database, map[string]string{"default_transaction_read_only": "on"})
	for _, statement := range []string{
		"grant dispatch_reader to " + login.User.Username(),
		"alter role " + login.User.Username() + " connection limit -1",
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	risks := filepath.Join(t.TempDir(), "risks.tsv")
	if err := os.WriteFile(risks, []byte("0\tnone\tNo check covers it.\n"), 0o600); err != nil {
		t.Fatalf("write the map of risks: %v", err)
	}
	for _, command := range []struct{ line, ownerReads string }{
		{"stored-order", ""},
		{"census --store", ""},
		{"census --issue-lists", ""},
		{"issue-records", ""},
		{"delivery-audit comments --from 2026-10-01T00:00:00Z --to 2026-10-02T00:00:00Z", ""},
		{"graph-copies", ""},
		{"premortem-convert --issue DOC-1 --artifact notes --prevented-by " + risks + " --dry-run", "is already converted into the pre-mortem lens"},
	} {
		arguments := strings.Fields(command.line)
		want, ofOwner := runDispatchCommand(t, binary, database.Pool.Config().ConnString(), arguments...)
		got, ofReader := runDispatchCommand(t, binary, login.String(), arguments...)
		if want == 2 && command.ownerReads == "" {
			t.Errorf("%s did not run for the owner, so it shows nothing about a login that only reads:\n%s", command.line, ofOwner)
		}
		if !strings.Contains(ofOwner, command.ownerReads) {
			t.Errorf("%s told the owner, who was to read %q:\n%s", command.line, command.ownerReads, ofOwner)
		}
		if got != want || strings.Contains(ofReader, "permission denied") {
			t.Errorf("%s exits %d for a login that holds dispatch_reader alone and %d for the owner; it told the login:\n%s\nand the owner:\n%s",
				command.line, got, want, ofReader, ofOwner)
		}
	}
}
