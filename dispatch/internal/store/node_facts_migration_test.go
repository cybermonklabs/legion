package store

import (
	"context"
	"reflect"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest/facts"
)

func writtenVersion(t *testing.T, store *Store, table, id string) *int {
	t.Helper()
	var version *int
	if err := store.Pool.QueryRow(context.Background(),
		`select written_version from `+table+` where id = $1`, id).Scan(&version); err != nil {
		t.Fatalf("read %s(%s).written_version: %v", table, id, err)
	}
	return version
}

func assertWrittenVersion(t *testing.T, store *Store, what, table, id string, want *int) {
	t.Helper()
	got := writtenVersion(t, store, table, id)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: written_version = %s, want %s", what, versionText(got), versionText(want))
	}
}

func versionText(version *int) string {
	if version == nil {
		return "null"
	}
	return strconv.Itoa(*version)
}

func seedNodeFactsDocuments(t *testing.T, store *Store) (spec, doc string) {
	t.Helper()
	seedBlockIndexIssue(t, store)
	spec = insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`)
	doc = insertReturningID(t, store, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('CORE', 'plan-md', 'plan.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`)
	return spec, doc
}

func TestTheWrittenVersionTriggerRecordsWhatAnyBuildInserts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	facts.LoadHandWrittenRows(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	spec, doc := seedNodeFactsDocuments(t, store)
	if _, err := store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown) values
			($1, 1, '# Plan'), ($1, 2, '# Plan v2'), ($2, 1, '# Spec'), ($2, 2, '# Spec v2')
	`, doc, spec); err != nil {
		t.Fatalf("seed versions: %v", err)
	}

	comment := insertReturningID(t, store, `
		insert into comments (artifact_id, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Looks right.')
		returning id::text`, doc)
	ask := insertReturningID(t, store, `
		insert into asks (artifact_id, author, question) values ($1, '{"kind":"session","id":"s1"}', 'Ship it?')
		returning id::text`, doc)
	approval := insertReturningID(t, store, `
		insert into asks (issue_key, author, question, kind, approval)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Approve spec.md?', 'approval',
			jsonb_build_object('artifact_id', $1::text, 'name', 'spec.md', 'version', 2))
		returning id::text`, spec)
	anchoredComment := insertReturningID(t, store, `
		insert into comments (artifact_id, author, body, anchor)
		values ($1::text::uuid, '{"kind":"user","id":"alice"}', 'This line.', jsonb_build_object('artifact_id', $1::text, 'version', 1, 'quote', 'Plan'))
		returning id::text`, doc)
	anchoredAsk := insertReturningID(t, store, `
		insert into asks (artifact_id, author, question, anchor)
		values ($1::text::uuid, '{"kind":"session","id":"s1"}', 'This line?', jsonb_build_object('artifact_id', $1::text, 'version', 1, 'quote', 'Plan'))
		returning id::text`, doc)
	blockAsk := insertReturningID(t, store, `
		insert into asks (artifact_id, author, question, block_artifact_id, block_id)
		values ($1, '{"kind":"session","id":"s1"}', 'Decide?', $1, 'decide')
		returning id::text`, doc)
	issueComment := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'On the issue.')
		returning id::text`)
	issueAsk := insertReturningID(t, store, `
		insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"session","id":"s1"}', 'On the issue?')
		returning id::text`)
	named := insertReturningID(t, store, `
		insert into comments (artifact_id, author, body, written_version) values ($1, '{"kind":"user","id":"alice"}', 'Of v1.', 1)
		returning id::text`, doc)

	assertWrittenVersion(t, store, "an unanchored comment", "comments", comment, new(2))
	assertWrittenVersion(t, store, "an unanchored ask", "asks", ask, new(2))
	assertWrittenVersion(t, store, "an approval request naming version 2", "asks", approval, new(2))
	assertWrittenVersion(t, store, "an anchored comment", "comments", anchoredComment, nil)
	assertWrittenVersion(t, store, "an anchored ask", "asks", anchoredAsk, nil)
	assertWrittenVersion(t, store, "a block ask", "asks", blockAsk, nil)
	assertWrittenVersion(t, store, "an issue's comment", "comments", issueComment, nil)
	assertWrittenVersion(t, store, "an issue's question", "asks", issueAsk, nil)
	assertWrittenVersion(t, store, "a comment naming version 1", "comments", named, new(1))

	if _, err := store.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 3, '# Plan v3')`, doc); err != nil {
		t.Fatalf("insert version 3: %v", err)
	}
	later := insertReturningID(t, store, `
		insert into comments (artifact_id, author, body) values ($1, '{"kind":"user","id":"alice"}', 'And now?')
		returning id::text`, doc)
	assertWrittenVersion(t, store, "an unanchored comment at version 3", "comments", later, new(3))
	assertWrittenVersion(t, store, "the first comment after version 3", "comments", comment, new(2))
	assertWrittenVersion(t, store, "the first ask after version 3", "asks", ask, new(2))
}
