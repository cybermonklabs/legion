//go:build testhooks

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest/facts"
)

// TestARowOfAMissingSourceIsClosedUntilItIsStampedBesideTheSource writes rows that name a source that nobody stores, and stored
// rows that come to name one. Each save is taken. The row holds the mark that no reader has among their projects, and it
// counts as complete. Then the source is stored in the same transaction, and the next stamp of the row gives it the source's
// project and no mark. The insert of an issue, a document, a comment or a message stamps no such row, so the row is written
// once more there. The insert of any other source stamps it at once.
func TestARowOfAMissingSourceIsClosedUntilItIsStampedBesideTheSource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	const document = "b1000000-0000-4000-8000-000000000001"
	const otherDocument = "b1000000-0000-4000-8000-000000000002"
	const comment = "b2000000-0000-4000-8000-000000000001"
	const otherComment = "b2000000-0000-4000-8000-000000000002"
	const message = "b3000000-0000-4000-8000-000000000001"
	const otherMessage = "b3000000-0000-4000-8000-000000000002"
	const missingUUID = "b9000000-0000-4000-8000-000000000009"
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
		($1, 'KEYCASE-1', 'SEEDA', 'required-parent-a', 'Required parent A', 'doc', '{"kind":"user","id":"carol"}'),
		($2, 'KEYCASE-2', 'SEEDB', 'required-parent-b', 'Required parent B', 'doc', '{"kind":"user","id":"carol"}')`, document, otherDocument)
	contentExec(t, database, `insert into comments (id, issue_key, author, body) values
		($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'required comment source A'),
		($2, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'required comment source B')`, comment, otherComment)
	contentExec(t, database, `insert into messages (id, issue_key, author, body) values
		($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'required message source A'),
		($2, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'required message source B')`, message, otherMessage)
	var event int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('KEYCASE-1', 1, 'issue.updated', '{"kind":"user","id":"carol"}', '{}', false) returning id`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	type source struct {
		column, present, replacement, missing, table string
	}
	issueSource := source{"issue_key", "KEYCASE-1", "KEYCASE-2", "SEEDB-900", "issues"}
	documentSource := source{"artifact_id", document, otherDocument, missingUUID, "artifacts"}
	checkDocumentSource := source{"check_artifact_id", document, otherDocument, missingUUID, "artifacts"}
	messageSource := source{"message_id", message, otherMessage, missingUUID, "messages"}
	for _, test := range []struct {
		table, insert, project string
		sources                []source
	}{
		{
			table: "check_states", project: "SEEDA",
			insert: `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
				values ($1, 'example/repo', repeat('a', 40), 'required-check', $2, 1, 'yes', 1)`,
			sources: []source{issueSource, checkDocumentSource},
		},
		{
			table: "check_state_sets", project: "SEEDA",
			insert: `insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, event_seq)
				values ($1, 'example/repo', repeat('a', 40), $2, 1)`,
			sources: []source{issueSource, checkDocumentSource},
		},
		{
			table: "comment_fallback_copies", project: "SEEDA",
			insert: `insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
				values ($1, 'required-parent-copy', ` + fmt.Sprint(event) + `, 'required-parent-session')`,
			sources: []source{{"comment_id", comment, otherComment, missingUUID, "comments"}},
		},
		{
			table: "document_search", project: "SEEDA",
			insert: `insert into document_search (artifact_id, number, created_at, search)
				values ($1, 1, now(), to_tsvector('simple', 'required parent'))`,
			sources: []source{documentSource},
		},
		{
			table: "embedding_issue_sources", project: "SEEDA",
			insert:  `insert into embedding_issue_sources (key, source) values ($1, 'required parent source')`,
			sources: []source{{"key", "KEYCASE-1", "KEYCASE-2", "SEEDB-900", "issues"}},
		},
		{
			table: "event_write_ids", project: "SEEDA",
			insert: `insert into event_write_ids (write_id, event_id, issue_key)
				values ('b4000000-0000-4000-8000-000000000001', ` + fmt.Sprint(event) + `, $1)`,
			sources: []source{issueSource},
		},
		{
			table: "issue_facts", project: "ALPHA",
			insert:  `insert into issue_facts (project_key, issue_key) values ('ALPHA', $1)`,
			sources: []source{issueSource},
		},
		{
			table: "issue_filings", project: "ALPHA",
			insert: `insert into issue_filings (project_key, issue_key, filed_at, filer_role, class)
				values ('ALPHA', $1, now(), 'implementer', 'in_tree_at_design')`,
			sources: []source{issueSource},
		},
		{
			table: "message_send_request_keys", project: "SEEDA",
			insert:  `insert into message_send_request_keys (message_id, send_request_key) values ($1, 'required-parent-key')`,
			sources: []source{messageSource},
		},
		{
			table: "reference_excerpt_freshness", project: "SEEDA",
			insert:  `insert into reference_excerpt_freshness (artifact_id, version) values ($1, 1)`,
			sources: []source{documentSource},
		},
		{
			table: "reference_excerpt_owed", project: "SEEDA",
			insert:  `insert into reference_excerpt_owed (artifact_id, version) values ($1, 1)`,
			sources: []source{documentSource},
		},
		{
			table: "user_agent_thread_dismissed", project: "SEEDA",
			insert:  `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('carol', $1, now())`,
			sources: []source{messageSource},
		},
	} {
		t.Run(test.table, func(t *testing.T) {
			args := make([]any, len(test.sources))
			for index, parent := range test.sources {
				args[index] = parent.present
			}
			contentExec(t, database, test.insert, args...)
			relation := pgx.Identifier{"public", test.table}.Sanitize()
			contentWant(t, database, "select project_key from "+relation, test.project)
			contentRequiredParentVisible(t, database, test.table, "ALPHA,SEEDA", 1)
			for index, parent := range test.sources {
				t.Run(parent.column, func(t *testing.T) {
					column := pgx.Identifier{parent.column}.Sanitize()
					update := "update " + relation + " set " + column + " = $1"
					for _, write := range []string{"insert", "update"} {
						statement, values := update, []any{parent.missing}
						if write == "insert" {
							values = slices.Clone(args)
							values[index] = parent.missing
							statement = test.insert
						}
						if foreignKeyHolds(t, database, test.table, parent.column) {
							contentRequiredParentRefused(t, database, statement, values...)
							continue
						}
						missingSourceClosesRow(t, database, test.table, storeMissingSource[parent.table], parent.missing, write == "insert", statement, values...)
					}
					contentWant(t, database, "select "+column+"::text from "+relation, parent.present)
					contentExec(t, database, update, parent.replacement)
					contentWant(t, database, "select "+column+"::text from "+relation, parent.replacement)
					contentExec(t, database, update, parent.present)
				})
			}
			contentWant(t, database, "select count(*)::text from "+relation, "1")
			contentWant(t, database, "select project_key from "+relation, test.project)
			contentRequiredParentVisible(t, database, test.table, "ALPHA,SEEDA", 1)
		})
	}
}

func TestRetainedSpecMarksRequireExactIssueHistory(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into search_text_versions
		(kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search) values
		('issue', 'RETAINED-1', 'RETAINED-1', 'SEEDA', 100, 7, now(), 'retained issue source', 'row', to_tsvector('simple', 'retained issue source')),
		('issue', 'RETAINED-1', 'RETAINED-1', 'SEEDB', 101, 8, now(), 'later retained source', 'row', to_tsvector('simple', 'later retained source')),
		('issue', 'RETAINED-2', 'RETAINED-2', 'SEEDA', 102, 8, now(), 'other retained source', 'row', to_tsvector('simple', 'other retained source')),
		('comment', 'COMMENT-HISTORY', null, 'SEEDA', 103, 7, now(), 'comment source', 'row', to_tsvector('simple', 'comment source'))`)
	contentWant(t, database, `select count(*)::text from issues where key in ('RETAINED-1', 'RETAINED-2')`, "0")
	const insert = `insert into search_text_versions_spec (id, event_seq, spec_vector, fill_token)
		values ($1, $2, 'row', 'b5000000-0000-4000-8000-000000000001')`
	contentExec(t, database, insert, "RETAINED-1", 7)
	contentWant(t, database, `select project_key from search_text_versions_spec`, "SEEDA")
	contentRequiredParentVisible(t, database, "search_text_versions_spec", "SEEDA", 1)
	for _, missing := range []struct {
		id       string
		sequence int
	}{
		{"MISSING-HISTORY", 7},
		{"KEYCASE-2", 7},
		{"RETAINED-1", 9},
		{"RETAINED-2", 7},
		{"COMMENT-HISTORY", 7},
	} {
		t.Run(fmt.Sprintf("%s/%d", missing.id, missing.sequence), func(t *testing.T) {
			source := fmt.Sprintf(`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
				values ('issue', $1, $1, 'SEEDB', 900, %d, now(), 'stored later', 'row', to_tsvector('simple', 'stored later'))`, missing.sequence)
			missingSourceClosesRow(t, database, "search_text_versions_spec", source, missing.id, true, insert, missing.id, missing.sequence)
			missingSourceClosesRow(t, database, "search_text_versions_spec", source, missing.id, false,
				`update search_text_versions_spec set id = $1, event_seq = $2`, missing.id, missing.sequence)
		})
	}
	contentWant(t, database, `select id || ':' || event_seq::text || ':' || project_key from search_text_versions_spec`, "RETAINED-1:7:SEEDA")
	contentExec(t, database, `update search_text_versions_spec set event_seq = 8`)
	contentWant(t, database, `select project_key from search_text_versions_spec`, "SEEDB")
	contentRequiredParentVisible(t, database, "search_text_versions_spec", "SEEDB", 1)
	contentExec(t, database, `update search_text_versions_spec set id = 'RETAINED-2'`)
	contentWant(t, database, `select project_key from search_text_versions_spec`, "SEEDA")
	contentRequiredParentVisible(t, database, "search_text_versions_spec", "SEEDA", 1)
}

func missingSourceClosesRow(t *testing.T, database *Store, table, source, id string, fresh bool, statement string, values ...any) {
	t.Helper()
	relation := pgx.Identifier{"public", table}.Sanitize()
	class, metadata := RowSecurityClasses[table], rowSecurityMetadataOf(t, table)
	key := pgx.Identifier{class.KeyColumn()}.Sanitize()
	marked, held := "t."+key+" = '"+NobodyTarget+"'", "t."+key+" = '"+missingSourceProject+"'"
	if class.HasTargets() {
		marked = class.holdsMarker("t."+class.TargetColumn(), []string{NobodyTarget})
		held += " or '" + missingSourceProject + "' = any(t." + class.TargetColumn() + ")"
		if !class.EachTarget {
			held = "t." + key + " = '" + missingSourceProject + "' or t." + class.TargetColumn() + " = '" + missingSourceProject + "'"
		}
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	run := func(statement string, values ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), statement, values...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	want := func(when string, wantMark, wantProject bool) {
		t.Helper()
		var complete, mark, project bool
		if err := tx.QueryRow(t.Context(), "select ("+metadata.Complete+") is true, ("+marked+") is true, ("+held+") is true from "+relation+" t").
			Scan(&complete, &mark, &project); err != nil {
			t.Fatal(err)
		}
		if !complete || mark != wantMark || project != wantProject {
			t.Errorf("the row of %s %s: complete=%t, marked=%t, in the source's project=%t, want true, %t, %t", table, when, complete, mark, project, wantMark, wantProject)
		}
	}
	if fresh {
		run("delete from " + relation)
	}
	run(statement, values...)
	want("without its source", true, false)
	run(source, id)
	run("update " + relation + " set " + key + " = " + key + " where '" + id + "' in (select key from issues" +
		" union all select id::text from artifacts union all select id::text from comments union all select id::text from messages)")
	want("beside its source", false, true)
}

const missingSourceProject = "SEEDB"

var storeMissingSource = map[string]string{
	"artifacts": `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'SEEDB', 'stored-later', 'Stored later', 'doc', '{"kind":"user","id":"carol"}')`,
	"comments": `insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'stored later')`,
	"issues": `insert into issues (key, project_key, number, title, rank, created_by)
		values ($1, 'SEEDB', 900, 'Stored later', 'V', '{"kind":"user","id":"carol"}')`,
	"messages": `insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'stored later')`,
}

func TestContentOptionalIssueParentsMayBeAbsent(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into issue_facts (project_key, issue_key, root_key)
		values ('ALPHA', 'KEYCASE-1', 'MISSING-ROOT')`)
	contentExec(t, database, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, class, filer_issue, root_key)
		values ('ALPHA', 'KEYCASE-1', now(), 'implementer', 'out_of_tree', 'MISSING-FILER', 'MISSING-ROOT')`)
	for _, table := range []string{"issue_facts", "issue_filings"} {
		relation := pgx.Identifier{"public", table}.Sanitize()
		contentWant(t, database, "select target_project_keys::text from "+relation, "{!,SEEDA}")
		contentRequiredParentVisible(t, database, table, "ALPHA,SEEDA", 0)
		if table == "issue_filings" {
			contentExec(t, database, `update issue_filings set filer_issue = ''`)
			contentWant(t, database, `select target_project_keys::text from issue_filings`, "{!,SEEDA}")
		}
		contentExec(t, database, "update "+relation+" set root_key = 'KEYCASE-2'")
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA,SEEDB}")
		contentExec(t, database, "update "+relation+" set root_key = 'MISSING-OTHER-ROOT'")
		contentWant(t, database, "select target_project_keys::text from "+relation, "{!,SEEDA}")
		contentExec(t, database, "update "+relation+" set root_key = ''")
		contentWant(t, database, "select target_project_keys::text from "+relation, "{SEEDA}")
		contentRequiredParentVisible(t, database, table, "ALPHA,SEEDA", 1)
	}
	contentExec(t, database, `update issue_filings set filer_issue = 'KEYCASE-2'`)
	contentWant(t, database, `select target_project_keys::text from issue_filings`, "{SEEDA,SEEDB}")
	contentExec(t, database, `update issue_filings set filer_issue = 'MISSING-OTHER-FILER'`)
	contentWant(t, database, `select target_project_keys::text from issue_filings`, "{!,SEEDA}")
	contentRequiredParentVisible(t, database, "issue_filings", "ALPHA,SEEDA", 0)
	contentExec(t, database, `update issue_filings set filer_issue = ''`)
	contentWant(t, database, `select target_project_keys::text from issue_filings`, "{SEEDA}")

	contentExec(t, database, `update issue_facts set root_key = 'SEEDB-9001'`)
	contentExec(t, database, `update issue_filings set root_key = 'SEEDB-9001', filer_issue = 'SEEDB-9001'`)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
		values ('SEEDB-9001', 'SEEDB', 9001, 'The issue named before it existed', '9001', '{"kind":"user","id":"carol"}')`)
	for table, write := range map[string]string{
		"issue_facts": `insert into issue_facts as held (project_key, issue_key, root_key, as_of) select project_key, issue_key, root_key, now() from issue_facts
			on conflict (project_key, issue_key) do update set root_key = excluded.root_key, as_of = excluded.as_of where held.as_of is distinct from excluded.as_of`,
		"issue_filings": `insert into issue_filings as held (issue_key, project_key, filed_at, filer_role, class, filer_issue, root_key)
			select issue_key, project_key, filed_at + interval '1 second', filer_role, class, filer_issue, root_key from issue_filings
			on conflict (issue_key) do update set filed_at = excluded.filed_at, filer_issue = excluded.filer_issue, root_key = excluded.root_key`,
	} {
		contentWant(t, database, "select target_project_keys::text from "+table, "{!,SEEDA}")
		contentExec(t, database, write)
		contentWant(t, database, "select target_project_keys::text from "+table, "{SEEDA,SEEDB}")
	}
}

func foreignKeyHolds(t *testing.T, database *Store, table, column string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_constraint key join pg_attribute named
		on named.attrelid = key.conrelid and key.conkey = array[named.attnum] where key.contype = 'f' and key.conrelid = $1::regclass and named.attname = $2)`,
		pgx.Identifier{"public", table}.Sanitize(), column).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func contentRequiredParentRefused(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Errorf("a write that a foreign key refuses returned %v, want SQLSTATE %s: %s", err, pgerrcode.ForeignKeyViolation, statement)
	}
}

func contentRequiredParentVisible(t *testing.T, database *Store, table, projects string, want int) {
	t.Helper()
	var count int
	err := contentIssueRequest(context.Background(), database, projects, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()).Scan(&count)
	})
	if err != nil || count != want {
		t.Errorf("authorized reader of %s sees %d rows (%v), want %d", table, count, err, want)
	}
}

func contentIssueRequest(ctx context.Context, database *Store, projects string, read func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(ctx, tx, Viewer{Person: "carol", Sees: strings.Split(projects, ",")}); err != nil {
			return err
		}
		return read(tx)
	})
}
